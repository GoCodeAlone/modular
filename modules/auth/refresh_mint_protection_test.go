package auth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"reflect"
	"strconv"
	"testing"
	"time"

	"github.com/GoCodeAlone/modular/modules/auth/jwtpolicy"
	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/require"
)

// verifyRefreshOutput is the independently configured signed-output oracle
// shared by the actual Service test and the executable BDD refresh scenario.
// It does not change which legacy inputs the production refresh accepts.
func verifyRefreshOutput(s *Service, pair *TokenPair, user *User, before, after time.Time, counterBefore int64) (time.Time, error) {
	if pair == nil || user == nil || pair.AccessToken == "" || pair.RefreshToken == "" || pair.AccessToken == pair.RefreshToken {
		return time.Time{}, errors.New("missing distinct refreshed token pair")
	}
	cfg := s.config.JWT
	key := []byte(cfg.Secret)
	access, err := jwtpolicy.VerifyFirstPartyHS256(pair.AccessToken, key, jwtpolicy.FirstPartyPolicy{Purpose: jwtpolicy.Access, MaxLifetime: cfg.Expiration, Issuer: cfg.Issuer}, after)
	if err != nil {
		return time.Time{}, fmt.Errorf("verify refreshed access: %w", err)
	}
	refresh, err := jwtpolicy.VerifyFirstPartyHS256(pair.RefreshToken, key, jwtpolicy.FirstPartyPolicy{Purpose: jwtpolicy.Refresh, MaxLifetime: cfg.RefreshExpiration, Issuer: cfg.Issuer}, after)
	if err != nil {
		return time.Time{}, fmt.Errorf("verify refreshed refresh: %w", err)
	}
	for _, c := range []struct {
		verified jwtpolicy.VerifiedFirstParty
		lifetime time.Duration
		counter  int64
	}{
		{access, cfg.Expiration, counterBefore + 1},
		{refresh, cfg.RefreshExpiration, counterBefore + 2},
	} {
		if c.verified.IssuedAt.Before(before.Truncate(time.Second)) || c.verified.IssuedAt.After(after.Truncate(time.Second)) ||
			c.verified.ExpiresAt.Sub(c.verified.IssuedAt) != c.lifetime ||
			c.verified.Claims["user_id"] != user.ID || c.verified.Claims["sub"] != user.ID ||
			c.verified.Claims["iss"] != cfg.Issuer ||
			c.verified.Claims["counter"] != json.Number(strconv.FormatInt(c.counter, 10)) {
			return time.Time{}, errors.New("refreshed pair violates configured identity, lifetime or counter")
		}
	}
	if pair.TokenType != "Bearer" || pair.ExpiresIn != int64(cfg.Expiration.Seconds()) || !pair.ExpiresAt.Truncate(time.Second).Equal(access.ExpiresAt) {
		return time.Time{}, errors.New("refreshed token response disagrees with signed lifetime")
	}
	stringsAsAny := func(values []string) []any {
		result := make([]any, len(values))
		for i, v := range values {
			result[i] = v
		}
		return result
	}
	if access.Claims["email"] != user.Email || !reflect.DeepEqual(access.Claims["roles"], stringsAsAny(user.Roles)) || !reflect.DeepEqual(access.Claims["permissions"], stringsAsAny(user.Permissions)) {
		return time.Time{}, errors.New("refreshed access attributes differ from current stored user")
	}
	for _, name := range []string{"aud", "nbf", "jti", "metadata", "untrusted_extra"} {
		if _, exists := access.Claims[name]; exists {
			return time.Time{}, errors.New("unexpected incoming or metadata claim copied to refreshed access")
		}
	}
	for _, name := range []string{"email", "roles", "permissions", "aud", "nbf", "jti", "metadata", "untrusted_extra"} {
		if _, exists := refresh.Claims[name]; exists {
			return time.Time{}, errors.New("unexpected custom claim copied to refreshed refresh")
		}
	}
	return refresh.ExpiresAt, nil
}

func refreshFixtureUser() *User {
	return &User{
		ID: "refresh-protected-user", Email: "current@example.test", Roles: []string{"current-role"}, Permissions: []string{"current-permission"}, Active: true,
		Metadata: map[string]any{"sub": "metadata-override", "type": "access", "exp": 0, "user_id": "metadata-override", "aud": "metadata-aud", "nbf": 1, "jti": "metadata-jti", "untrusted_extra": "metadata-extra"},
	}
}

// signedRefreshFixture uses only an owned synthetic key. Legacy incoming
// custom attributes conflict with stored claims to exercise real reissuance.
func signedRefreshFixture(s *Service, userID string, method jwt.SigningMethod, key []byte, alter func(jwt.MapClaims)) (string, time.Time, error) {
	issued := time.Now().Add(-time.Minute).Truncate(time.Second)
	exp := issued.Add(s.config.JWT.RefreshExpiration)
	claims := jwt.MapClaims{
		"type": "refresh", "user_id": userID, "sub": "stale-subject", "iss": "stale-issuer", "iat": issued.Unix(), "exp": exp.Unix(),
		"email": "stale@example.test", "roles": []string{"stale-role"}, "permissions": []string{"stale-permission"}, "untrusted_extra": "input-extra",
	}
	if alter != nil {
		alter(claims)
	}
	signed, err := jwt.NewWithClaims(method, claims).SignedString(key)
	if err != nil {
		return "", time.Time{}, fmt.Errorf("sign refresh fixture: %w", err)
	}
	return signed, exp, nil
}

// This structural route contract guards the intentional internal defense in
// depth even when all current stored fields are non-reserved. Its RED is a
// missing call-site guard, not a claim that present runtime behavior is unsafe.
func TestRefreshMintUsesProtectedClaimEntryPoint(t *testing.T) {
	f, err := parser.ParseFile(token.NewFileSet(), "service.go", nil, 0)
	require.NoError(t, err)
	var protected, legacy int
	for _, decl := range f.Decls {
		function, ok := decl.(*ast.FuncDecl)
		if !ok || function.Name.Name != "RefreshToken" || function.Recv == nil {
			continue
		}
		ast.Inspect(function.Body, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			id, ok := sel.X.(*ast.Ident)
			if !ok || id.Name != "s" {
				return true
			}
			switch sel.Sel.Name {
			case "GenerateTokenWithProtectedClaims":
				protected++
			case "GenerateToken":
				legacy++
			}
			return true
		})
	}
	require.Equal(t, 1, protected, "internal refresh output must use the protected issuer")
	require.Zero(t, legacy, "internal refresh output must not bypass the protected issuer")
}

func TestRefreshProtectedMintSignedCompatibility(t *testing.T) {
	for _, tc := range []struct {
		name   string
		method jwt.SigningMethod
		alter  func(jwt.MapClaims)
	}{
		{"ordinary HS256", jwt.SigningMethodHS256, nil},
		{"legacy HS384", jwt.SigningMethodHS384, nil},
		{"legacy zero exp", jwt.SigningMethodHS256, func(c jwt.MapClaims) { c["exp"] = 0 }},
		{"legacy missing exp", jwt.SigningMethodHS256, func(c jwt.MapClaims) { delete(c, "exp") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, emitter := protectedMintService()
			user := refreshFixtureUser()
			require.NoError(t, s.userStore.CreateUser(context.Background(), user))
			input, oldExpiry, err := signedRefreshFixture(s, user.ID, tc.method, []byte(s.config.JWT.Secret), tc.alter)
			require.NoError(t, err)
			before := time.Now()
			pair, err := s.RefreshToken(input)
			after := time.Now()
			require.NoError(t, err)
			newExpiry, err := verifyRefreshOutput(s, pair, user, before, after, 0)
			require.NoError(t, err)
			if tc.alter == nil {
				require.True(t, newExpiry.After(oldExpiry))
			}
			require.Equal(t, int64(2), s.tokenCounter)
			require.Len(t, emitter.events, 2)
			require.Equal(t, EventTypeTokenGenerated, emitter.events[0].Type())
			require.Equal(t, EventTypeTokenRefreshed, emitter.events[1].Type())
			claims, err := s.ValidateToken(pair.AccessToken)
			require.NoError(t, err)
			require.Equal(t, user.ID, claims.UserID)
			require.Equal(t, user.Roles, claims.Roles)
			require.Equal(t, user.Permissions, claims.Permissions)
			_, err = s.ValidateToken(pair.RefreshToken)
			require.ErrorIs(t, err, ErrTokenInvalid)
		})
	}
}

func TestRefreshProtectedMintRejectsExistingInvalidInputs(t *testing.T) {
	for _, tc := range []struct {
		name                        string
		alter                       func(jwt.MapClaims)
		wrongKey, missing, inactive bool
		want                        error
		expiredEvent                bool
	}{
		{name: "wrong purpose", alter: func(c jwt.MapClaims) { c["type"] = "access" }, want: ErrTokenInvalid},
		{name: "wrong key", wrongKey: true, want: ErrTokenInvalid},
		{name: "expired", alter: func(c jwt.MapClaims) { c["exp"] = time.Now().Add(-time.Second).Unix() }, want: ErrTokenExpired, expiredEvent: true},
		{name: "missing user id", alter: func(c jwt.MapClaims) { delete(c, "user_id") }, want: ErrTokenMalformed},
		{name: "missing user", missing: true, want: ErrUserNotFound},
		{name: "inactive user", inactive: true, want: ErrInvalidCredentials},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, emitter := protectedMintService()
			user := refreshFixtureUser()
			user.Active = !tc.inactive
			if !tc.missing {
				require.NoError(t, s.userStore.CreateUser(context.Background(), user))
			}
			key := []byte(s.config.JWT.Secret)
			if tc.wrongKey {
				key = []byte("different-synthetic-signing-key")
			}
			input, _, err := signedRefreshFixture(s, user.ID, jwt.SigningMethodHS256, key, tc.alter)
			require.NoError(t, err)
			pair, err := s.RefreshToken(input)
			require.ErrorIs(t, err, tc.want)
			require.Nil(t, pair)
			require.Zero(t, s.tokenCounter)
			if tc.expiredEvent {
				require.Len(t, emitter.events, 1)
				require.Equal(t, EventTypeTokenExpired, emitter.events[0].Type())
			} else {
				require.Empty(t, emitter.events)
			}
		})
	}
}
