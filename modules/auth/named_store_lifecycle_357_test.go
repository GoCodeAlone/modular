package auth

import (
	"context"
	"testing"
	"time"

	"github.com/GoCodeAlone/modular"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The actual application injects named services before Module.Init. The
// public, registered service must keep those same stores, including when
// only one of the two optional services was supplied.
func TestNamedAuthStoreApplicationLifecycle357(t *testing.T) {
	apps := []struct {
		name   string
		newApp func(modular.ConfigProvider, modular.Logger) modular.Application
	}{
		{"standard", modular.NewStdApplication},
		{"observable", func(cp modular.ConfigProvider, logger modular.Logger) modular.Application {
			return modular.NewObservableApplication(cp, logger)
		}},
	}
	for _, factory := range apps {
		t.Run(factory.name, func(t *testing.T) {
			newApp := func() modular.Application {
				app := factory.newApp(modular.NewStdConfigProvider(struct{}{}), &testLogger{})
				cfg := &Config{
					JWT:      JWTConfig{Secret: "synthetic-named-store-fixture", Expiration: time.Hour, RefreshExpiration: 2 * time.Hour},
					Session:  SessionConfig{MaxAge: time.Hour},
					Password: PasswordConfig{MinLength: 1, BcryptCost: 4},
				}
				app.RegisterConfigSection("auth", modular.NewStdConfigProvider(cfg))
				return app
			}
			getService := func(t *testing.T, app modular.Application, module modular.Module) *Service {
				t.Helper()
				app.RegisterModule(module)
				require.NoError(t, app.Init())
				var svc *Service
				require.NoError(t, app.GetService(ServiceName, &svc))
				require.NotNil(t, svc)
				require.Same(t, module.(*Module).service, svc)
				return svc
			}
			for _, tc := range []struct {
				name          string
				user, session bool
			}{
				{"legacy_default", false, false},
				{"named_user_only", true, false},
				{"named_session_only", false, true},
				{"named_both", true, true},
			} {
				t.Run(tc.name, func(t *testing.T) {
					app := newApp()
					userStore := NewMemoryUserStore()
					sessionStore := NewMemorySessionStore()
					ctx := context.Background()
					user := &User{ID: "named-user", Email: "named-user@example.invalid", Active: true, Roles: []string{"reader"}}
					if tc.user {
						require.NoError(t, userStore.CreateUser(ctx, user))
						require.NoError(t, app.RegisterService("user_store", userStore))
					}
					if tc.session {
						require.NoError(t, app.RegisterService("session_store", sessionStore))
					}
					svc := getService(t, app, NewModule())
					if tc.user {
						var registered *MemoryUserStore
						require.NoError(t, app.GetService("user_store", &registered))
						require.Same(t, userStore, registered)
						assert.Same(t, userStore, svc.userStore, "registered auth service discarded named user store")
						original, err := svc.GenerateToken(user.ID, nil)
						require.NoError(t, err)
						refreshed, err := svc.RefreshToken(original.RefreshToken)
						if assert.NoError(t, err, "refresh must read the injected user's current record") {
							claims, err := svc.ValidateToken(refreshed.AccessToken)
							require.NoError(t, err)
							assert.Equal(t, user.Email, claims.Email)
							assert.Equal(t, user.Roles, claims.Roles)
						}
					} else {
						selected, ok := svc.userStore.(*MemoryUserStore)
						require.True(t, ok)
						assert.False(t, selected.snapshots, "legacy default must not opt in to snapshots")
						assert.NotSame(t, userStore, selected)
					}
					if tc.session {
						var registered *MemorySessionStore
						require.NoError(t, app.GetService("session_store", &registered))
						require.Same(t, sessionStore, registered)
						assert.Same(t, sessionStore, svc.sessionStore, "registered auth service discarded named session store")
						created, err := svc.CreateSession(user.ID, nil)
						require.NoError(t, err)
						stored, err := sessionStore.Get(ctx, created.ID)
						if assert.NoError(t, err, "public session creation must write to the injected store") {
							assert.Equal(t, created.ID, stored.ID)
							assert.Equal(t, user.ID, stored.UserID)
						}
					} else {
						selected, ok := svc.sessionStore.(*MemorySessionStore)
						require.True(t, ok)
						assert.NotSame(t, sessionStore, selected)
					}
				})
			}
			t.Run("explicit_snapshot_same_named", func(t *testing.T) {
				app := newApp()
				strict := NewSnapshotMemoryUserStore()
				require.NoError(t, app.RegisterService("user_store", strict))
				module, err := NewModuleWithSnapshotUserStore(strict)
				require.NoError(t, err)
				svc := getService(t, app, module)
				assert.Same(t, strict, svc.userStore)
			})
			t.Run("explicit_snapshot_conflicting_named", func(t *testing.T) {
				app := newApp()
				strict := NewSnapshotMemoryUserStore()
				require.NoError(t, app.RegisterService("user_store", NewMemoryUserStore()))
				module, err := NewModuleWithSnapshotUserStore(strict)
				require.NoError(t, err)
				app.RegisterModule(module)
				require.ErrorIs(t, app.Init(), ErrSnapshotUserStoreConflict)
				assert.NotContains(t, app.SvcRegistry(), ServiceName)
			})
		})
	}
}
