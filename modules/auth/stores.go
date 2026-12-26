package auth

import (
	"context"
	"errors"
	"maps"
	"sync"
	"time"
)

// MemoryUserStore implements UserStore interface using in-memory storage. The legacy
// constructor retains caller-owned pointers; prefer NewSnapshotMemoryUserStore
// for detached ownership. The mode is fixed at construction.
type MemoryUserStore struct {
	users     map[string]*User
	mutex     sync.RWMutex
	snapshots bool
}

// NewMemoryUserStore creates the legacy in-memory user store. Its pointer
// aliasing and update semantics are retained for v1 compatibility.
func NewMemoryUserStore() *MemoryUserStore {
	return &MemoryUserStore{
		users: make(map[string]*User),
	}
}

// NewSnapshotMemoryUserStore opts into detached user records and atomic
// exact-email uniqueness. Unsupported metadata returns ErrInvalidUserMetadata
// before any store/caller timestamp mutation. Callers must not mutate input
// concurrently with CreateUser or UpdateUser, and must explicitly UpdateUser
// to persist changes to a returned snapshot. This is not a lost-update CAS or
// an already-issued token revocation mechanism.
func NewSnapshotMemoryUserStore() *MemoryUserStore {
	return &MemoryUserStore{users: make(map[string]*User), snapshots: true}
}

// GetUser retrieves a user by ID
func (s *MemoryUserStore) GetUser(ctx context.Context, userID string) (*User, error) {
	s.mutex.RLock()
	defer s.mutex.RUnlock()

	user, exists := s.users[userID]
	if !exists {
		return nil, ErrUserNotFound
	}

	if s.snapshots {
		return cloneMemoryUser(user)
	}
	return user, nil
}

// GetUserByEmail retrieves a user by email
func (s *MemoryUserStore) GetUserByEmail(ctx context.Context, email string) (*User, error) {
	s.mutex.RLock()
	defer s.mutex.RUnlock()

	for _, user := range s.users {
		if user.Email == email {
			if s.snapshots {
				return cloneMemoryUser(user)
			}
			return user, nil
		}
	}

	return nil, ErrUserNotFound
}

// CreateUser creates a new user
func (s *MemoryUserStore) CreateUser(ctx context.Context, user *User) error {
	s.mutex.Lock()
	defer s.mutex.Unlock()

	// Check if user already exists
	if _, exists := s.users[user.ID]; exists {
		return ErrUserAlreadyExists
	}

	// Check if email already exists
	for _, existingUser := range s.users {
		if existingUser.Email == user.Email {
			return ErrUserAlreadyExists
		}
	}

	if s.snapshots {
		snapshot, err := cloneMemoryUser(user)
		if err != nil {
			return err
		}
		snapshot.CreatedAt = time.Now()
		snapshot.UpdatedAt = time.Now()
		user.CreatedAt, user.UpdatedAt = snapshot.CreatedAt, snapshot.UpdatedAt
		s.users[snapshot.ID] = snapshot
		return nil
	}
	user.CreatedAt = time.Now()
	user.UpdatedAt = time.Now()
	s.users[user.ID] = user

	return nil
}

// UpdateUser updates an existing user
func (s *MemoryUserStore) UpdateUser(ctx context.Context, user *User) error {
	s.mutex.Lock()
	defer s.mutex.Unlock()

	if _, exists := s.users[user.ID]; !exists {
		return ErrUserNotFound
	}

	if s.snapshots {
		for id, existing := range s.users {
			if id != user.ID && existing.Email == user.Email {
				return ErrUserAlreadyExists
			}
		}
		snapshot, err := cloneMemoryUser(user)
		if err != nil {
			return err
		}
		snapshot.UpdatedAt = time.Now()
		user.UpdatedAt = snapshot.UpdatedAt
		s.users[snapshot.ID] = snapshot
		return nil
	}
	user.UpdatedAt = time.Now()
	s.users[user.ID] = user

	return nil
}

// DeleteUser deletes a user
func (s *MemoryUserStore) DeleteUser(ctx context.Context, userID string) error {
	s.mutex.Lock()
	defer s.mutex.Unlock()

	if _, exists := s.users[userID]; !exists {
		return ErrUserNotFound
	}

	delete(s.users, userID)
	return nil
}

// MemorySessionStore implements SessionStore interface using in-memory storage
type MemorySessionStore struct {
	sessions map[string]*Session
	mutex    sync.RWMutex
}

// NewMemorySessionStore creates a new in-memory session store
func NewMemorySessionStore() *MemorySessionStore {
	return &MemorySessionStore{
		sessions: make(map[string]*Session),
	}
}

// Store stores a session
func (s *MemorySessionStore) Store(ctx context.Context, session *Session) error {
	s.mutex.Lock()
	defer s.mutex.Unlock()

	s.sessions[session.ID] = cloneSession(session)
	return nil
}

// Get retrieves a session by ID
func (s *MemorySessionStore) Get(ctx context.Context, sessionID string) (*Session, error) {
	s.mutex.RLock()
	defer s.mutex.RUnlock()

	session, exists := s.sessions[sessionID]
	if !exists {
		return nil, ErrSessionNotFound
	}

	return cloneSession(session), nil
}

// Delete removes a session
func (s *MemorySessionStore) Delete(ctx context.Context, sessionID string) error {
	s.mutex.Lock()
	defer s.mutex.Unlock()

	delete(s.sessions, sessionID)
	return nil
}

// Cleanup removes expired sessions
func (s *MemorySessionStore) Cleanup(ctx context.Context) error {
	s.mutex.Lock()
	defer s.mutex.Unlock()

	now := time.Now()
	for id, session := range s.sessions {
		if !session.ExpiresAt.After(now) || !session.Active {
			delete(s.sessions, id)
		}
	}

	return nil
}

func cloneSession(session *Session) *Session {
	if session == nil {
		return nil
	}
	copy := *session
	copy.Metadata = maps.Clone(session.Metadata)
	return &copy
}

// sessionStateError is shared by access and refresh, including exact expiry.
func sessionStateError(session *Session, now time.Time) error {
	if session == nil {
		return ErrSessionNotFound
	}
	if !session.ExpiresAt.After(now) {
		return ErrSessionExpired
	}
	if !session.Active {
		return ErrSessionNotFound
	}
	return nil
}

// AccessActiveSession checks and removes expired records under the store lock.
func (s *MemorySessionStore) AccessActiveSession(_ context.Context, id string) (*Session, error) {
	s.mutex.Lock()
	defer s.mutex.Unlock()
	session := s.sessions[id]
	if err := sessionStateError(session, time.Now()); err != nil {
		if errors.Is(err, ErrSessionExpired) {
			delete(s.sessions, id)
		}
		return cloneSession(session), err
	}
	return cloneSession(session), nil
}

// RefreshActiveSession validates and updates under the same store lock, so
// concurrent delete or expiry cleanup cannot be undone by a stale write.
func (s *MemorySessionStore) RefreshActiveSession(_ context.Context, id string, maxAge time.Duration) (*Session, error) {
	s.mutex.Lock()
	defer s.mutex.Unlock()
	session := s.sessions[id]
	now := time.Now()
	if err := sessionStateError(session, now); err != nil {
		if errors.Is(err, ErrSessionExpired) {
			delete(s.sessions, id)
		}
		return nil, err
	}
	next := cloneSession(session)
	next.ExpiresAt = now.Add(maxAge)
	s.sessions[id] = next
	return cloneSession(next), nil
}
