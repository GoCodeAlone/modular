package auth

import (
	"context"
	"github.com/GoCodeAlone/modular"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"testing"
)

// Test the actual historical default, not an alternate reimplementation. A
// v1 minor cannot deny previously accepted opaque metadata, change lookup
// ownership or reject the historically accepted duplicate update.
func TestMemoryUserLegacyCompatibility357(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name    string
		factory func(*testing.T) *MemoryUserStore
	}{
		{"constructor", func(t *testing.T) *MemoryUserStore { return NewMemoryUserStore() }},
		{"module_default", func(t *testing.T) *MemoryUserStore {
			c := &AuthBDDTestContext{}
			require.NoError(t, c.iHaveAModularApplicationWithAuthModuleConfigured())
			s, ok := c.service.userStore.(*MemoryUserStore)
			require.True(t, ok)
			return s
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := tc.factory(t)
			one, two := ownershipUser("legacy-one", "one@example.test"), ownershipUser("legacy-two", "two@example.test")
			cycle := map[string]any{}
			cycle["self"] = cycle
			one.Metadata["cycle"] = cycle
			one.Metadata["opaque"] = func() string { return "synthetic" }
			require.NoError(t, store.CreateUser(ctx, one))
			require.NoError(t, store.CreateUser(ctx, two))
			require.False(t, one.CreatedAt.IsZero())
			require.False(t, one.UpdatedAt.IsZero())
			got, err := store.GetUser(ctx, one.ID)
			require.NoError(t, err)
			assert.Same(t, one, got)
			byEmail, err := store.GetUserByEmail(ctx, one.Email)
			require.NoError(t, err)
			assert.Same(t, one, byEmail)
			got.Metadata["cycle"].(map[string]any)["marker"] = "legacy-visible"
			assert.Equal(t, "legacy-visible", cycle["marker"])
			assert.Equal(t, "synthetic", got.Metadata["opaque"].(func() string)())
			one.Roles[0] = "legacy-mutated"
			assert.Equal(t, "legacy-mutated", byEmail.Roles[0])
			update := ownershipUser(one.ID, two.Email)
			update.CreatedAt = one.CreatedAt
			update.Metadata = one.Metadata
			require.NoError(t, store.UpdateUser(ctx, update))
			require.False(t, update.UpdatedAt.IsZero())
			got, err = store.GetUser(ctx, one.ID)
			require.NoError(t, err)
			assert.Same(t, update, got)
			other, err := store.GetUser(ctx, two.ID)
			require.NoError(t, err)
			assert.Same(t, two, other)
			assert.Equal(t, two.Email, got.Email) // do not assert ambiguous email map traversal order
		})
	}
}

func TestMemoryUserSnapshotModuleInjection357(t *testing.T) {
	ctx := context.Background()
	c := &AuthBDDTestContext{snapshotUserStore: true}
	require.NoError(t, c.iHaveAModularApplicationWithAuthModuleConfigured())
	store, ok := c.service.userStore.(*MemoryUserStore)
	require.True(t, ok)
	user := ownershipUser("module-opt-in", "module@example.test")
	require.NoError(t, store.CreateUser(ctx, user))
	got, err := store.GetUser(ctx, user.ID)
	require.NoError(t, err)
	assert.NotSame(t, user, got)
	mutateOwnershipUser(user)
	after, err := store.GetUser(ctx, got.ID)
	require.NoError(t, err)
	assert.Equal(t, got, after)
}

// The explicit factory must survive both framework lifecycle phases, reject
// nil/legacy stores and a conflicting named dependency, without changing
// NewModule or the existing framework's ordering.
func TestMemoryUserExplicitModuleFactory357(t *testing.T) {
	for _, store := range []*MemoryUserStore{nil, NewMemoryUserStore()} {
		_, err := NewModuleWithSnapshotUserStore(store)
		require.Error(t, err)
	}
	strict := NewSnapshotMemoryUserStore()
	module, err := NewModuleWithSnapshotUserStore(strict)
	require.NoError(t, err)
	selected := module.(*Module)
	// Same explicit pointer is not a contradiction, a different or legacy
	// store must never replace it or be silently ignored.
	result, err := selected.Constructor()(NewMockApplication(), map[string]any{"user_store": strict})
	require.NoError(t, err)
	assert.Same(t, strict, result.(*Module).service.userStore)
	for _, other := range []any{NewMemoryUserStore(), NewSnapshotMemoryUserStore(), "invalid"} {
		_, err := selected.Constructor()(NewMockApplication(), map[string]any{"user_store": other})
		require.Error(t, err)
	}
	logger := &testLogger{}
	newApp := func() modular.Application {
		app := modular.NewStdApplication(modular.NewStdConfigProvider(struct{}{}), logger)
		cfg := &Config{JWT: JWTConfig{Secret: "synthetic", Expiration: 1, RefreshExpiration: 1}, Password: PasswordConfig{MinLength: 1, BcryptCost: 4}}
		app.RegisterConfigSection("auth", modular.NewStdConfigProvider(cfg))
		return app
	}
	// Exercise actual application lifecycle Init/Constructor and service registry.
	app := newApp()
	app.RegisterModule(module)
	require.NoError(t, app.Init())
	var service Service
	require.NoError(t, app.GetService("auth", &service))
	assert.Same(t, strict, service.userStore)
	conflicting, err := NewModuleWithSnapshotUserStore(strict)
	require.NoError(t, err)
	bad := newApp()
	require.NoError(t, bad.RegisterService("user_store", NewMemoryUserStore()))
	bad.RegisterModule(conflicting)
	require.Error(t, bad.Init())
}
