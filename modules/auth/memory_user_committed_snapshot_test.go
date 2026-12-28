package auth

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// Retain a reader's view across two committed updates. The existing refresh
// barrier covers mutation of a caller-owned input, not committed replacements.
func TestMemoryUserCommittedSnapshots357(t *testing.T) {
	c := &AuthBDDTestContext{snapshotUserStore: true}
	require.NoError(t, c.iHaveAModularApplicationWithAuthModuleConfigured())
	store := c.service.userStore
	ctx := t.Context()
	const id, email = "fixture-reader", "reader@example.test"
	require.NoError(t, store.CreateUser(ctx, ownershipUser(id, email)))

	read := func(byEmail bool) *User {
		t.Helper()
		var u *User
		var err error
		if byEmail {
			u, err = store.GetUserByEmail(ctx, email)
		} else {
			u, err = store.GetUser(ctx, id)
		}
		require.NoError(t, err)
		require.NotNil(t, u)
		return u
	}
	check := func(u *User, active bool, role, permission, label string) {
		t.Helper()
		require.Equal(t, id, u.ID)
		require.Equal(t, email, u.Email)
		require.Equal(t, active, u.Active)
		require.Equal(t, []string{role}, u.Roles)
		require.Equal(t, []string{permission}, u.Permissions)
		require.Equal(t, []string{label}, u.Metadata["nested"].([]map[string]any)[0]["labels"])
	}
	original := read(false)
	writer := read(true)
	writer.Roles[0], writer.Permissions[0] = "editor", "edit"
	writer.Metadata["nested"].([]map[string]any)[0]["labels"].([]string)[0] = "revised"
	check(read(false), true, "reader", "view", "original")
	require.NoError(t, store.UpdateUser(ctx, writer))
	revised := read(true)
	check(revised, true, "editor", "edit", "revised")

	// The writer's edit becomes visible only at the second commit.
	disabled := read(false)
	disabled.Active = false
	check(read(true), true, "editor", "edit", "revised")
	require.NoError(t, store.UpdateUser(ctx, disabled))
	check(read(false), false, "editor", "edit", "revised")
	check(original, true, "reader", "view", "original")
	check(revised, true, "editor", "edit", "revised")
	mutateOwnershipUser(original)
	mutateOwnershipUser(revised)
	mutateOwnershipUser(disabled)
	check(read(false), false, "editor", "edit", "revised")
	check(read(true), false, "editor", "edit", "revised")
}

// Same read-only caller and nested input on both constructors. The legacy
// baseline intentionally has different ownership semantics.
func BenchmarkMemoryUserRead357(b *testing.B) {
	for _, tc := range []struct {
		name     string
		newStore func() *MemoryUserStore
	}{{"legacy", NewMemoryUserStore}, {"snapshot", NewSnapshotMemoryUserStore}} {
		b.Run(tc.name, func(b *testing.B) {
			ctx := b.Context()
			store := tc.newStore()
			u := ownershipUser("bench-reader", "bench@example.test")
			if err := store.CreateUser(ctx, u); err != nil {
				b.Fatal(err)
			}
			b.ReportAllocs()
			for b.Loop() {
				got, err := store.GetUser(ctx, u.ID)
				if err != nil || got == nil || got.ID != u.ID {
					b.Fatalf("unexpected read result, err=%v", err)
				}
			}
		})
	}
}
