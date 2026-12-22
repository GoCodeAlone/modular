package auth

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestRefreshSessionRejectsExpiredInactiveAndBoundary(t *testing.T) {
	for _, tt := range []struct {
		name   string
		expiry time.Duration
		active bool
	}{
		{"expired", -time.Second, true}, {"boundary", 0, true}, {"inactive", time.Hour, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			store := NewMemorySessionStore()
			svc := NewService(&Config{Session: SessionConfig{MaxAge: time.Hour}}, NewMemoryUserStore(), store)
			input := &Session{ID: "synthetic", UserID: "user", Active: tt.active, ExpiresAt: time.Now().Add(tt.expiry)}
			require.NoError(t, store.Store(context.Background(), input))
			refreshed, err := svc.RefreshSession(input.ID)
			require.Error(t, err)
			require.Nil(t, refreshed)
			_, err = svc.GetSession(input.ID)
			require.Error(t, err)
			persisted, err := store.Get(context.Background(), input.ID)
			if tt.active {
				require.ErrorIs(t, err, ErrSessionNotFound)
			} else if err == nil {
				require.False(t, persisted.Active)
			}
		})
	}
}

func TestSessionRefreshCannotResurrectConcurrentDelete(t *testing.T) {
	for range 20 {
		store := NewMemorySessionStore()
		svc := NewService(&Config{Session: SessionConfig{MaxAge: time.Hour}}, NewMemoryUserStore(), store)
		input := &Session{ID: "synthetic", UserID: "user", Active: true, ExpiresAt: time.Now().Add(time.Hour)}
		require.NoError(t, store.Store(context.Background(), input))
		start := make(chan struct{})
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			_, err := svc.RefreshSession(input.ID)
			if err != nil && !errors.Is(err, ErrSessionNotFound) {
				t.Errorf("refresh: %v", err)
			}
		}()
		go func() { defer wg.Done(); <-start; _ = svc.DeleteSession(input.ID) }()
		close(start)
		wg.Wait()
		_, err := store.Get(context.Background(), input.ID)
		require.ErrorIs(t, err, ErrSessionNotFound)
	}
}

type legacySessionStore struct {
	SessionStore
	writes int
}

func (s *legacySessionStore) Store(ctx context.Context, session *Session) error {
	s.writes++
	return s.SessionStore.Store(ctx, session)
}
func TestLegacySharedSessionStoreRefreshFailsClosed(t *testing.T) {
	store := &legacySessionStore{SessionStore: NewMemorySessionStore()}
	cfg := &Config{Session: SessionConfig{MaxAge: time.Hour}}
	a, b := NewService(cfg, NewMemoryUserStore(), store), NewService(cfg, NewMemoryUserStore(), store)
	session, err := a.CreateSession("user", nil)
	require.NoError(t, err)
	_, err = b.GetSession(session.ID)
	require.NoError(t, err)
	writes := store.writes
	refreshed, err := b.RefreshSession(session.ID)
	require.ErrorIs(t, err, ErrSessionRefreshRequiresAtomicStore)
	require.Nil(t, refreshed)
	require.Equal(t, writes, store.writes)
	require.NoError(t, a.DeleteSession(session.ID))
	refreshed, err = b.RefreshSession(session.ID)
	require.ErrorIs(t, err, ErrSessionRefreshRequiresAtomicStore)
	require.Nil(t, refreshed)
	require.Equal(t, writes, store.writes)
	_, err = store.Get(context.Background(), session.ID)
	require.ErrorIs(t, err, ErrSessionNotFound)
}
func TestAtomicStoreConcurrentRefreshWithOtherServiceDeleteAndCleanup(t *testing.T) {
	cfg := &Config{Session: SessionConfig{MaxAge: time.Hour}}
	for range 20 {
		store := NewMemorySessionStore()
		a, b := NewService(cfg, NewMemoryUserStore(), store), NewService(cfg, NewMemoryUserStore(), store)
		session, err := a.CreateSession("user", nil)
		require.NoError(t, err)
		var wg sync.WaitGroup
		wg.Add(3)
		start := make(chan struct{})
		go func() { defer wg.Done(); <-start; _, _ = a.RefreshSession(session.ID) }()
		go func() { defer wg.Done(); <-start; _ = b.DeleteSession(session.ID) }()
		go func() { defer wg.Done(); <-start; _ = store.Cleanup(context.Background()) }()
		close(start)
		wg.Wait()
		_, err = store.Get(context.Background(), session.ID)
		require.ErrorIs(t, err, ErrSessionNotFound)
	}
}
