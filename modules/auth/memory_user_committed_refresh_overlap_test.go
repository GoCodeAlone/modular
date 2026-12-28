package auth

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/require"
)

// This wrapper delays only the first real read after the selected snapshot
// store returns. It neither replaces the authoritative store nor simulates a
// committed update. The registered service is instrumented before any call.
type committedRefreshBarrier357 struct {
	*MemoryUserStore
	reads atomic.Int32
	read  chan struct{}
	goOn  chan struct{}
}

func (b *committedRefreshBarrier357) GetUser(ctx context.Context, id string) (*User, error) {
	u, err := b.MemoryUserStore.GetUser(ctx, id)
	if b.reads.Add(1) == 1 {
		close(b.read)
		<-b.goOn
	}
	return u, err
}

// A refresh that already read an active detached snapshot may linearize
// before a concurrent committed change. A new refresh after that commit must
// consult the current principal. This is not access-token revocation, a
// lost-update CAS, durable-store proof, or a distributed authorization fence.
func TestMemoryUserCommittedRefreshOverlap357(t *testing.T) {
	for _, disable := range []bool{false, true} {
		name := "committed_role_permission_replacement"
		if disable {
			name = "committed_disable"
		}
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			c := &AuthBDDTestContext{snapshotUserStore: true}
			require.NoError(t, c.iHaveAModularApplicationWithAuthModuleConfigured())
			svc := c.service
			store, ok := svc.userStore.(*MemoryUserStore)
			require.True(t, ok)
			require.True(t, store.snapshots)
			const id, email = "committed-refresh-reader", "reader@example.test"
			require.NoError(t, store.CreateUser(ctx, ownershipUser(id, email)))

			checkCurrent := func(active bool, role, permission string) {
				t.Helper()
				a, err := store.GetUser(ctx, id)
				require.NoError(t, err)
				b, err := store.GetUserByEmail(ctx, email)
				require.NoError(t, err)
				require.Equal(t, a, b)
				require.Equal(t, id, a.ID)
				require.Equal(t, email, a.Email)
				require.Equal(t, active, a.Active)
				require.Equal(t, []string{role}, a.Roles)
				require.Equal(t, []string{permission}, a.Permissions)
			}
			checkCurrent(true, "reader", "view")

			// Existing synthetic signer deliberately supplies stale incoming
			// claims; the independent output oracle checks both signed tokens.
			signed, _, err := signedRefreshFixture(svc, id, jwt.SigningMethodHS256, []byte(svc.config.JWT.Secret), nil)
			require.NoError(t, err)
			barrier := &committedRefreshBarrier357{MemoryUserStore: store, read: make(chan struct{}), goOn: make(chan struct{})}
			svc.userStore = barrier
			var once sync.Once
			resume := func() { once.Do(func() { close(barrier.goOn) }) }
			type refreshResult struct {
				pair *TokenPair
				err  error
				end  time.Time
			}
			result := make(chan refreshResult, 1)
			done := make(chan struct{})
			t.Cleanup(func() {
				resume()
				select {
				case <-done:
				case <-time.After(5 * time.Second):
					t.Error("refresh did not exit after barrier release")
				}
			})
			counter := atomic.LoadInt64(&svc.tokenCounter)
			start := time.Now()
			go func() {
				defer close(done)
				pair, err := svc.RefreshToken(signed)
				result <- refreshResult{pair: pair, err: err, end: time.Now()}
			}()
			select {
			case <-barrier.read:
			case <-done:
				t.Fatal("refresh returned before reading the selected store")
			case <-time.After(5 * time.Second):
				t.Fatal("refresh did not reach actual selected-store read")
			}
			require.Equal(t, int32(1), barrier.reads.Load())
			require.Equal(t, counter, atomic.LoadInt64(&svc.tokenCounter))

			// Commit through the retained store, not through a mutation of
			// the read result or a fabricated refresh implementation.
			writer, err := store.GetUserByEmail(ctx, email)
			require.NoError(t, err)
			if disable {
				writer.Active = false
			} else {
				writer.Roles = []string{"editor"}
				writer.Permissions = []string{"edit"}
			}
			require.NoError(t, store.UpdateUser(ctx, writer))
			if disable {
				checkCurrent(false, "reader", "view")
			} else {
				checkCurrent(true, "editor", "edit")
			}
			resume()
			var old refreshResult
			select {
			case old = <-result:
			case <-time.After(5 * time.Second):
				t.Fatal("overlapping refresh did not finish")
			}
			// Coherent old claims remain allowed because the real read was
			// ordered before the commit; no immediate revocation is asserted.
			require.NoError(t, old.err)
			_, err = verifyRefreshOutput(svc, old.pair, &User{ID: id, Email: email, Roles: []string{"reader"}, Permissions: []string{"view"}}, start, old.end, counter)
			require.NoError(t, err)
			require.Equal(t, int32(1), barrier.reads.Load())
			require.Equal(t, counter+2, atomic.LoadInt64(&svc.tokenCounter))

			// A wholly new call after the committed write must read again.
			start = time.Now()
			fresh, err := svc.RefreshToken(signed)
			end := time.Now()
			require.Equal(t, int32(2), barrier.reads.Load())
			if disable {
				require.ErrorIs(t, err, ErrInvalidCredentials)
				require.Nil(t, fresh)
				require.Equal(t, counter+2, atomic.LoadInt64(&svc.tokenCounter))
				checkCurrent(false, "reader", "view")
			} else {
				require.NoError(t, err)
				_, err = verifyRefreshOutput(svc, fresh, &User{ID: id, Email: email, Roles: []string{"editor"}, Permissions: []string{"edit"}}, start, end, counter+2)
				require.NoError(t, err)
				require.Equal(t, counter+4, atomic.LoadInt64(&svc.tokenCounter))
				checkCurrent(true, "editor", "edit")
			}
		})
	}
}
