package auth

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func ownershipUser(id, email string) *User {
	login := time.Unix(17, 0).UTC()
	return &User{ID: id, Email: email, PasswordHash: "synthetic-hash", Active: true,
		Roles: []string{"reader"}, Permissions: []string{"view"}, LastLoginAt: &login,
		Metadata: map[string]any{"nested": []map[string]any{{"labels": []string{"original"}}}, "raw": json.RawMessage(`{"synthetic":1}`)}}
}
func mutateOwnershipUser(user *User) {
	user.Active = false
	user.Email = "mutated@example.test"
	user.PasswordHash = "mutated-hash"
	user.Roles[0] = "admin"
	user.Permissions[0] = "write"
	*user.LastLoginAt = time.Unix(99, 0).UTC()
	user.Metadata["nested"].([]map[string]any)[0]["labels"].([]string)[0] = "mutated"
	user.Metadata["raw"].(json.RawMessage)[0] = '['
	user.Metadata["extra"] = true
}
func TestMemoryUserOwnership357(t *testing.T) {
	ctx := context.Background()
	for _, name := range []string{"create_input", "update_input", "get_id", "get_email"} {
		t.Run(name, func(t *testing.T) {
			store := NewSnapshotMemoryUserStore()
			input := ownershipUser("u1", "known@example.test")
			require.NoError(t, store.CreateUser(ctx, input))
			require.False(t, input.CreatedAt.IsZero())
			require.False(t, input.UpdatedAt.IsZero())
			candidate := input
			switch name {
			case "update_input":
				candidate = ownershipUser("u1", "known@example.test")
				candidate.CreatedAt = input.CreatedAt
				require.NoError(t, store.UpdateUser(ctx, candidate))
				require.False(t, candidate.UpdatedAt.IsZero())
			case "get_id":
				var err error
				candidate, err = store.GetUser(ctx, "u1")
				require.NoError(t, err)
			case "get_email":
				var err error
				candidate, err = store.GetUserByEmail(ctx, "known@example.test")
				require.NoError(t, err)
			}
			want := ownershipUser("u1", "known@example.test")
			want.CreatedAt, want.UpdatedAt = candidate.CreatedAt, candidate.UpdatedAt
			mutateOwnershipUser(candidate)
			got, err := store.GetUser(ctx, "u1")
			require.NoError(t, err)
			assert.Equal(t, want, got, "authoritative user must not change without explicit store update")
			byEmail, err := store.GetUserByEmail(ctx, "known@example.test")
			assert.NoError(t, err)
			assert.Equal(t, want, byEmail)
			_, err = store.GetUserByEmail(ctx, "mutated@example.test")
			assert.ErrorIs(t, err, ErrUserNotFound)
		})
	}
}

func TestMemoryUserDuplicateUpdate357(t *testing.T) {
	ctx := context.Background()
	store := NewSnapshotMemoryUserStore()
	a, b := ownershipUser("a", "a@example.test"), ownershipUser("b", "b@example.test")
	require.NoError(t, store.CreateUser(ctx, a))
	require.NoError(t, store.CreateUser(ctx, b))
	candidate := ownershipUser("a", "b@example.test")
	candidate.CreatedAt, candidate.UpdatedAt = a.CreatedAt, a.UpdatedAt
	assert.ErrorIs(t, store.UpdateUser(ctx, candidate), ErrUserAlreadyExists)
	assert.Equal(t, a.UpdatedAt, candidate.UpdatedAt, "refused update must not mutate caller timestamp")
	gotA, err := store.GetUser(ctx, "a")
	require.NoError(t, err)
	gotB, err := store.GetUser(ctx, "b")
	require.NoError(t, err)
	assert.Equal(t, "a@example.test", gotA.Email)
	assert.Equal(t, a.UpdatedAt, gotA.UpdatedAt)
	assert.Equal(t, b, gotB)
	// Non-conflicting same-owner update remains valid, including existing timestamp writeback.
	same := ownershipUser("b", "b@example.test")
	same.CreatedAt = b.CreatedAt
	same.Roles = []string{"editor"}
	require.NoError(t, store.UpdateUser(ctx, same))
	require.False(t, same.UpdatedAt.IsZero())
	gotB, err = store.GetUser(ctx, "b")
	require.NoError(t, err)
	assert.Equal(t, []string{"editor"}, gotB.Roles)
}

func TestMemoryUserCompetingEmailUpdate357(t *testing.T) {
	ctx := context.Background()
	store := NewSnapshotMemoryUserStore()
	for _, id := range []string{"a", "b"} {
		require.NoError(t, store.CreateUser(ctx, ownershipUser(id, id+"@example.test")))
	}
	start := make(chan struct{})
	results := make(chan error, 2)
	var wg sync.WaitGroup
	for _, id := range []string{"a", "b"} {
		wg.Add(1)
		go func(id string) {
			defer wg.Done()
			candidate := ownershipUser(id, "shared@example.test")
			<-start
			results <- store.UpdateUser(ctx, candidate)
		}(id)
	}
	close(start)
	wg.Wait()
	close(results)
	accepted, conflicted := 0, 0
	for err := range results {
		if err == nil {
			accepted++
		} else {
			assert.ErrorIs(t, err, ErrUserAlreadyExists)
			conflicted++
		}
	}
	assert.Equal(t, 1, accepted)
	assert.Equal(t, 1, conflicted)
	found, err := store.GetUserByEmail(ctx, "shared@example.test")
	require.NoError(t, err)
	other := "a"
	if found.ID == "a" {
		other = "b"
	}
	original, err := store.GetUser(ctx, other)
	require.NoError(t, err)
	assert.Equal(t, other+"@example.test", original.Email)
}

// Barrier around the actual memory store's GetUser, not a simulated state
// owner. The refresh starts while the stored user is active. An external
// input mutation while its read is held must not alter the signed snapshot.
type ownershipRefreshBarrier357 struct {
	*MemoryUserStore
	read   chan struct{}
	resume chan struct{}
}

func (s *ownershipRefreshBarrier357) GetUser(ctx context.Context, id string) (*User, error) {
	user, err := s.MemoryUserStore.GetUser(ctx, id)
	close(s.read)
	<-s.resume
	return user, err
}
func TestMemoryUserRefreshSnapshot357(t *testing.T) {
	ctx := context.Background()
	service, _ := protectedMintService()
	mem := NewSnapshotMemoryUserStore()
	input := ownershipUser("u-refresh", "known@example.test")
	require.NoError(t, mem.CreateUser(ctx, input))
	barrier := &ownershipRefreshBarrier357{MemoryUserStore: mem, read: make(chan struct{}), resume: make(chan struct{})}
	service.userStore = barrier
	signed, _, err := signedRefreshFixture(service, input.ID, jwt.SigningMethodHS256, []byte(service.config.JWT.Secret), nil)
	require.NoError(t, err)
	type result struct {
		pair *TokenPair
		err  error
	}
	resultCh := make(chan result, 1)
	go func() { pair, err := service.RefreshToken(signed); resultCh <- result{pair, err} }()
	select {
	case <-barrier.read:
	case <-time.After(time.Second):
		close(barrier.resume)
		t.Fatal("refresh did not reach actual user-store read")
	}
	// Synchronization orders mutation before signing, so a failure proves
	// aliasing rather than relying on an intentionally racy test.
	input.Roles[0] = "admin"
	input.Permissions[0] = "write"
	input.Email = "mutated@example.test"
	close(barrier.resume)
	var got result
	select {
	case got = <-resultCh:
	case <-time.After(time.Second):
		t.Fatal("refresh did not finish")
	}
	require.NoError(t, got.err)
	require.NotNil(t, got.pair)
	claims, err := service.ValidateToken(got.pair.AccessToken)
	require.NoError(t, err)
	assert.Equal(t, "known@example.test", claims.Email)
	assert.Equal(t, []string{"reader"}, claims.Roles)
	assert.Equal(t, []string{"view"}, claims.Permissions)
	// Explicit committed disable is a separate ordinary path; newly begun
	// refresh must refuse, while an overlapping earlier read may linearize old.
	stored, err := mem.GetUser(ctx, input.ID)
	require.NoError(t, err)
	stored.Active = false
	require.NoError(t, mem.UpdateUser(ctx, stored))
	service.userStore = mem
	_, err = service.RefreshToken(signed)
	assert.ErrorIs(t, err, ErrInvalidCredentials)
}
