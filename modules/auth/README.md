# Authentication Module

[![Go Reference](https://pkg.go.dev/badge/github.com/GoCodeAlone/modular/modules/auth.svg)](https://pkg.go.dev/github.com/GoCodeAlone/modular/modules/auth)

The Authentication module provides comprehensive authentication capabilities for the Modular framework, including JWT tokens, session management, password hashing, and OAuth2/OIDC integration.

## Features

- **JWT Token Management**: Generate, validate, and refresh JWT tokens with custom claims
- **Password Security**: Secure password hashing using bcrypt with configurable strength requirements
- **Session Management**: Create, manage, and track user sessions with configurable storage backends
- **OAuth2/OIDC Support**: Integration with OAuth2 providers like Google, GitHub, etc.
- **Flexible Storage**: Pluggable user and session storage interfaces with in-memory implementations included
- **Security**: Built-in protection against common authentication vulnerabilities

## Installation

```bash
go get github.com/GoCodeAlone/modular/modules/auth
```

## Configuration

### Basic Configuration

```yaml
auth:
  jwt:
    secret: "your-jwt-secret-key"
    expiration: "24h"
    refresh_expiration: "168h"
    issuer: "your-app-name"
  
  password:
    min_length: 8
    require_upper: true
    require_lower: true
    require_digit: true
    require_special: false
    bcrypt_cost: 12
  
  session:
    store: "memory"
    cookie_name: "session_id"
    max_age: "24h"
    secure: true
    http_only: true
```

### OAuth2 Configuration

```yaml
auth:
  oauth2:
    providers:
      google:
        client_id: "your-google-client-id"
        client_secret: "your-google-client-secret"
        redirect_url: "http://localhost:8080/auth/google/callback"
        scopes: ["openid", "email", "profile"]
        auth_url: "https://accounts.google.com/o/oauth2/auth"
        token_url: "https://oauth2.googleapis.com/token"
        user_info_url: "https://www.googleapis.com/oauth2/v2/userinfo"
```

## Usage

### Basic Setup

```go
package main

import (
    "github.com/GoCodeAlone/modular"
    "github.com/GoCodeAlone/modular/modules/auth"
)

func main() {
    app := modular.NewApplication()
    
    // Register the auth module
    app.RegisterModule(auth.NewModule())
    
    // Start the application
    app.Start()
}
```

### Using the Auth Service

```go
// Get the auth service from the application
var authService auth.AuthService
err := app.GetService(auth.ServiceName, &authService)
if err != nil {
    log.Fatal(err)
}

// Hash a password
hashedPassword, err := authService.HashPassword("userpassword123")
if err != nil {
    log.Fatal(err)
}

// Verify a password
err = authService.VerifyPassword(hashedPassword, "userpassword123")
if err != nil {
    log.Println("Invalid password")
}

// Generate JWT tokens
customClaims := map[string]interface{}{
    "email": "user@example.com",
    "roles": []string{"user", "admin"},
    "permissions": []string{"read", "write"},
}

tokenPair, err := authService.GenerateToken("user-123", customClaims)
if err != nil {
    log.Fatal(err)
}

// Validate a token
claims, err := authService.ValidateToken(tokenPair.AccessToken)
if err != nil {
    log.Println("Invalid token:", err)
    return
}

log.Printf("User ID: %s, Email: %s", claims.UserID, claims.Email)
```

### Session Management

```go
// Create a session
metadata := map[string]interface{}{
    "ip_address": "127.0.0.1",
    "user_agent": "Mozilla/5.0...",
}

session, err := authService.CreateSession("user-123", metadata)
if err != nil {
    log.Fatal(err)
}

// Get a session
retrievedSession, err := authService.GetSession(session.ID)
if err != nil {
    log.Println("Session not found:", err)
    return
}

// Refresh a session (extend expiration)
refreshedSession, err := authService.RefreshSession(session.ID)
if err != nil {
    log.Fatal(err)
}

// Delete a session
err = authService.DeleteSession(session.ID)
if err != nil {
    log.Fatal(err)
}
```

### OAuth2 Integration

```go
// Get OAuth2 authorization URL
state := "random-state-string"
authURL, err := authService.GetOAuth2AuthURL("google", state)
if err != nil {
    log.Fatal("OAuth2 authorization URL creation failed")
}

// Redirect user to authURL...

// Exchange authorization code for user info
code := "authorization-code-from-callback"
result, err := authService.ExchangeOAuth2Code("google", code, state)
if err != nil {
    log.Fatal("OAuth2 code exchange failed")
}

// Use result only in the authorized request/session context; never log
// returned tokens, provider payloads, or raw provider error bodies.
_ = result
log.Print("OAuth2 code exchange succeeded")
```

### Custom User and Session Stores

You can implement custom storage backends by implementing the `UserStore` and `SessionStore` interfaces:

```go
type DatabaseUserStore struct {
    db *sql.DB
}

func (s *DatabaseUserStore) GetUser(ctx context.Context, userID string) (*auth.User, error) {
    // Implement database query
}

func (s *DatabaseUserStore) CreateUser(ctx context.Context, user *auth.User) error {
    // Implement database insert
}

// Implement other UserStore methods...

// Register custom stores
app.RegisterService("user_store", &DatabaseUserStore{db: db})
app.RegisterService("session_store", &RedisSessionStore{client: redisClient})
```

### Opt in to owned in-memory user snapshots

For new applications that use the in-memory store, prefer the explicit
snapshot-ownership constructor. Pass the store to the explicit module factory
before app initialization, or pass it directly to `NewService`:

```go
store := auth.NewSnapshotMemoryUserStore()
authModule, err := auth.NewModuleWithSnapshotUserStore(store)
if err != nil {
    return err
}
app.RegisterModule(authModule)
```

`Constructor` checks that each supplied `user_store` and `session_store` is
non-nil and implements its respective interface. `Init` retains those same
instances. With `NewModule`, each omitted store gets its legacy in-memory
default. `NewModuleWithSnapshotUserStore` returns `ErrSnapshotUserStoreRequired`
for a nil or legacy store. It binds the snapshot store without requiring a
named registration. If you also register `user_store`, it must be that same
instance or `Constructor` returns `ErrSnapshotUserStoreConflict`.

The opt-in store detaches records on create, update, and both retrieval
methods, including role/permission slices, last-login time, and supported
nested metadata. Updating a returned record or the original input does not
write to the store; call `UpdateUser` explicitly. A successful create/update
still writes the usual timestamps back to the caller. Concurrent updates
cannot commit the same exact email to different stored IDs. Email comparison
remains exact (case and empty-string semantics unchanged). Rejected metadata
or duplicate-email updates leave the caller timestamps and stored records
unchanged.

Metadata supports bounded, conventional typed Go value trees (scalars,
`time.Time`, interfaces, value-only map keys, slices including named byte
slices, arrays, pointers, exported-field structs). Typed nil and empty values
are preserved. Cycles, funcs/chans/unsafe pointers, reference map keys,
noncopyable private-field structures and over-budget values return the
redacted `ErrInvalidUserMetadata`. Convert opaque metadata into owned
serializable values before opting in; copy identity, slice capacity and
shared descendant identity are not preserved. Do not mutate input while a
create or update call is executing. The limits constrain traversal and
estimated typed storage, not exact process heap size.

**Migration:** `NewMemoryUserStore`, `NewModule` defaults, zero values and
existing YAML configuration retain their v1 behavior; there is no silent
switch to snapshot ownership. The legacy store exposes caller-owned records
and historically permitted duplicate-email updates. Inventory any reliance
on these behaviors, migrate metadata explicitly, and use a fresh opted-in
store populated via normal create/update calls with unique emails. There is
no in-place upgrade or automatic migration. Ordinary concurrent updates may
still linearize from an earlier snapshot; this is not optimistic locking,
transactional compare-and-swap, or revocation of already issued tokens. A
future default switch would require a separately reviewed versioned migration.

### Issue first-party pairs directly

For a new local issuer, bind a dedicated, randomly generated HS256 key
(at least 32 bytes), a populated `NewSnapshotMemoryUserStore` and a trusted,
concurrency-safe clock. Keep this key separate from legacy and external keys.
Authenticate the exact subject before calling `IssuePair`.

```go
issuer, err := auth.NewFirstPartyIssuer(auth.FirstPartyIssuerOptions{
    Key: key, Users: users, Clock: time.Now,
    Access: jwtpolicy.FirstPartyPolicy{
        Purpose: jwtpolicy.Access, Issuer: "accounts", Audience: "api", MaxLifetime: 15*time.Minute,
    },
    Refresh: jwtpolicy.FirstPartyPolicy{
        Purpose: jwtpolicy.Refresh, Issuer: "accounts", Audience: "renewal", MaxLifetime: 24*time.Hour,
    },
})
if err != nil { return err }
pair, err := issuer.IssuePair(ctx, authenticatedID)
if err != nil { return err }
claims, err := issuer.Verify(jwtpolicy.Access, pair.AccessToken)
if err != nil { return err }
// Application code checks current identity, revocation and authorization.
return authorizeCurrentSubject(ctx, claims.Subject)
```

Use distinct audiences and positive whole-second lifetimes up to 24 hours
for access and seven days for refresh. Leeway defaults to zero and cannot
exceed five minutes or the corresponding lifetime. Both tokens share one
issue second. `ExpiresIn` is the nominal access lifetime in seconds.
Eligibility reflects the active user at lookup. Later deactivation blocks
new issuance but does not revoke a signed pair. Verification never reads
the store. Select purpose and issuer independently of token contents.

This direct API leaves service registration, events, legacy refresh and
YAML unchanged. Before adoption, inventory clients, establish a finite
reissue or reauthentication deadline and plan key rotation and revocation.
Keep legacy traffic on its own route. Never retry a strict refusal there.
See the [signed token policy](jwtpolicy/README.md) for wire limits.

## API Reference

### AuthService Interface

The main authentication service interface provides the following methods:

#### JWT Operations
- `GenerateToken(userID string, claims map[string]interface{}) (*TokenPair, error)`

For new first-party token-pair issuance, the concrete `*auth.Service` also
offers `GenerateTokenWithProtectedClaims(userID, claims)`. This opt-in method
rejects names owned by the issuer (including registered JWT claim names and
their case-folded aliases) before signing; it does not add a required method
to the existing `AuthService` interface. Legacy direct `GenerateToken` remains
unchanged. `RefreshToken` uses the guard for its fixed, current stored-user
output attributes; legacy refresh-token verification, return shape and public
contract remain unchanged. Ordinary email, role and
permission values still require a trusted caller. See the
[jwtpolicy contract](jwtpolicy/README.md) for the exact reserved names, error,
scope, and separate verification migration.
- `ValidateToken(token string) (*Claims, error)`
- `RefreshToken(refreshToken string) (*TokenPair, error)`

#### Password Operations
- `HashPassword(password string) (string, error)`
- `VerifyPassword(hashedPassword, password string) error`
- `ValidatePasswordStrength(password string) error`

#### Session Operations
- `CreateSession(userID string, metadata map[string]interface{}) (*Session, error)`
- `GetSession(sessionID string) (*Session, error)`
- `DeleteSession(sessionID string) error`
- `RefreshSession(sessionID string) (*Session, error)`

#### OAuth2 Operations
- `GetOAuth2AuthURL(provider, state string) (string, error)`
- `ExchangeOAuth2Code(provider, code, state string) (*OAuth2Result, error)`

### Data Structures

#### User
```go
type User struct {
    ID           string                 `json:"id"`
    Email        string                 `json:"email"`
    PasswordHash string                 `json:"-"`
    Roles        []string               `json:"roles"`
    Permissions  []string               `json:"permissions"`
    Active       bool                   `json:"active"`
    CreatedAt    time.Time              `json:"created_at"`
    UpdatedAt    time.Time              `json:"updated_at"`
    LastLoginAt  *time.Time             `json:"last_login_at,omitempty"`
    Metadata     map[string]interface{} `json:"metadata,omitempty"`
}
```

#### Session
```go
type Session struct {
    ID        string                 `json:"id"`
    UserID    string                 `json:"user_id"`
    CreatedAt time.Time              `json:"created_at"`
    ExpiresAt time.Time              `json:"expires_at"`
    IPAddress string                 `json:"ip_address"`
    UserAgent string                 `json:"user_agent"`
    Active    bool                   `json:"active"`
    Metadata  map[string]interface{} `json:"metadata,omitempty"`
}
```

#### TokenPair
```go
type TokenPair struct {
    AccessToken  string    `json:"access_token"`
    RefreshToken string    `json:"refresh_token"`
    TokenType    string    `json:"token_type"`
    ExpiresIn    int64     `json:"expires_in"`
    ExpiresAt    time.Time `json:"expires_at"`
}
```

## Testing

The module includes comprehensive tests covering all functionality:

```bash
cd modules/auth
go test -v
```

### Test Coverage

- Configuration validation
- JWT token generation and validation
- Password hashing and verification
- Session management
- OAuth2 integration
- Memory store implementations
- Module lifecycle and dependency injection

## Security Considerations

1. **JWT Secret**: Use a strong, randomly generated secret for JWT signing
2. **Password Hashing**: bcrypt cost should be at least 12 for production
3. **Session Security**: Enable secure and httpOnly flags for session cookies
4. **OAuth2**: Validate state parameters to prevent CSRF attacks
5. **Token Expiration**: Set appropriate expiration times for access and refresh tokens

## Examples

See the `examples/` directory for complete usage examples including:

- Basic authentication setup
- OAuth2 integration
- Custom middleware implementation
- Database integration patterns

## Dependencies

- `github.com/golang-jwt/jwt/v5` - JWT token handling
- `golang.org/x/crypto` - Password hashing
- `golang.org/x/oauth2` - OAuth2 client implementation

## License

This module is part of the Modular framework and is licensed under the same terms.

### Custom session stores and refresh

The built-in memory store validates and refreshes sessions atomically. Custom
session stores (including externally shared Redis or database implementations)
must implement the optional `AtomicSessionStore` interface to support
`RefreshSession`. Existing `SessionStore` implementations retain create,
read and delete support; refresh now returns
`ErrSessionRefreshRequiresAtomicStore` instead of risking revival of a
concurrently revoked or expired session. Implement both atomic methods using
a store transaction or equivalent conditional update, and perform expiration
cleanup atomically. Access still rejects expired/inactive legacy records; use
the store's cleanup mechanism to remove stale records safely.

### Authentication event payloads

Auth event types remain unchanged, but subscribers must migrate away from
credential-bearing payload fields. All event types below have the prefix
`com.modular.auth.`. This table describes the changed fields and the safe data
that remains:

| Event type (suffix) | Removed data fields | Retained or replacement data |
| --- | --- | --- |
| `session.created` | `sessionID`, `metadata` | `userID`, `expiresAt` |
| `session.accessed`, `session.destroyed`, `session.expired` | `sessionID` | `userID` (when known) |
| `token.expired` (access) | `tokenString` | `tokenType: "access"` |
| `token.expired` (refresh) | `token` | `tokenType: "refresh"` |
| `oauth2.auth_url` | `state` | `provider` |
| `oauth2.exchange` | `userInfo` | `provider`; expiration metadata remains |

Stop reading the removed fields in event handlers. Use the CloudEvent `id`
for per-event tracing and deduplication only: it is generated independently
for each emitted event and is not a session identifier or a correlation key
across a session's lifecycle. For cross-event correlation, an application
must maintain its own non-secret operational identifier in an authorized
context rather than repurposing bearer session IDs or JWTs. There is no safe
automatic substitution for the removed secrets. Obtain session metadata,
OAuth state, and OAuth results only through the authorized request/service
response or session context, not the observer event stream. Existing logs
from earlier releases may contain credentials; restrict their access and
expire affected sessions using the application's normal revocation procedures.
