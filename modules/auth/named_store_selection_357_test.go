package auth

import (
	"testing"
	"time"

	"github.com/GoCodeAlone/modular"
	"github.com/stretchr/testify/require"
)

func namedStoreSelectionConfig357() *Config {
	return &Config{
		JWT:      JWTConfig{Secret: "synthetic-named-store-selection-fixture", Expiration: time.Hour, RefreshExpiration: 2 * time.Hour},
		Session:  SessionConfig{MaxAge: time.Hour},
		Password: PasswordConfig{MinLength: 1, BcryptCost: 4},
	}
}

func TestNamedAuthStoreTypedNilRefusal357(t *testing.T) {
	var nilUser *MemoryUserStore
	var nilSession *MemorySessionStore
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
		for _, tc := range []struct {
			name, dependency string
			store            any
			want             error
		}{
			{"user", "user_store", nilUser, ErrUserStoreNotInterface},
			{"session", "session_store", nilSession, ErrSessionStoreNotInterface},
		} {
			t.Run(factory.name+"/"+tc.name, func(t *testing.T) {
				app := factory.newApp(modular.NewStdConfigProvider(struct{}{}), &testLogger{})
				app.RegisterConfigSection("auth", modular.NewStdConfigProvider(namedStoreSelectionConfig357()))
				require.NoError(t, app.RegisterService(tc.dependency, tc.store))
				app.RegisterModule(NewModule())
				require.ErrorIs(t, app.Init(), tc.want)
				require.NotContains(t, app.SvcRegistry(), ServiceName)
			})
		}
	}
}

func TestNamedAuthStoreConstructorSelection357(t *testing.T) {
	newApp := func() *MockApplication {
		app := NewMockApplication()
		app.RegisterConfigSection("auth", modular.NewStdConfigProvider(namedStoreSelectionConfig357()))
		return app
	}
	t.Run("invalid_second_dependency_preserves_prior_and_successful_clear", func(t *testing.T) {
		app := newApp()
		m := NewModule().(*Module)
		user, session := NewMemoryUserStore(), NewMemorySessionStore()
		_, err := m.Constructor()(app, map[string]any{"user_store": user, "session_store": session})
		require.NoError(t, err)
		first := m.service
		var nilSession *MemorySessionStore
		_, err = m.Constructor()(app, map[string]any{"user_store": NewMemoryUserStore(), "session_store": nilSession})
		require.ErrorIs(t, err, ErrSessionStoreNotInterface)
		require.Same(t, first, m.service)
		require.NoError(t, m.Init(app))
		require.Same(t, user, m.service.userStore)
		require.Same(t, session, m.service.sessionStore)
		_, err = m.Constructor()(app, map[string]any{})
		require.NoError(t, err)
		require.NoError(t, m.Init(app))
		selected, ok := m.service.userStore.(*MemoryUserStore)
		require.True(t, ok)
		require.False(t, selected.snapshots)
		require.NotSame(t, user, selected)
		require.IsType(t, &MemorySessionStore{}, m.service.sessionStore)
		require.NotSame(t, session, m.service.sessionStore)
	})
	t.Run("strict_conflict_preserves_prior_named_session", func(t *testing.T) {
		app := newApp()
		strict, session := NewSnapshotMemoryUserStore(), NewMemorySessionStore()
		module, err := NewModuleWithSnapshotUserStore(strict)
		require.NoError(t, err)
		m := module.(*Module)
		_, err = m.Constructor()(app, map[string]any{"user_store": strict, "session_store": session})
		require.NoError(t, err)
		first := m.service
		_, err = m.Constructor()(app, map[string]any{"user_store": NewSnapshotMemoryUserStore(), "session_store": NewMemorySessionStore()})
		require.ErrorIs(t, err, ErrSnapshotUserStoreConflict)
		require.Same(t, first, m.service)
		require.NoError(t, m.Init(app))
		require.Same(t, strict, m.service.userStore)
		require.Same(t, session, m.service.sessionStore)
		_, err = m.Constructor()(app, map[string]any{})
		require.NoError(t, err)
		require.NoError(t, m.Init(app))
		require.Same(t, strict, m.service.userStore)
		require.NotSame(t, session, m.service.sessionStore)
	})
}
