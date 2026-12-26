package auth

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/GoCodeAlone/modular/modules/auth/jwtpolicy"
	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/require"
)

func protectedMintService() (*Service, *securityCaptureEmitter) {
	cfg := &Config{JWT: JWTConfig{
		Secret:            "synthetic-protected-claim-key",
		Issuer:            "test-issuer",
		Expiration:        time.Hour,
		RefreshExpiration: 24 * time.Hour,
	}}
	service := NewService(cfg, NewMemoryUserStore(), NewMemorySessionStore())
	emitter := &securityCaptureEmitter{}
	service.SetEventEmitter(emitter)
	return service, emitter
}

func TestGenerateTokenWithProtectedClaimsRefusesBeforeEffects(t *testing.T) {
	s, emitter := protectedMintService()
	for _, name := range []string{"iss", "sub", "aud", "exp", "nbf", "iat", "jti", "type", "user_id", "counter", "IſS", "UſER_ID"} {
		for _, alias := range []string{name, strings.ToUpper(name)} {
			t.Run(alias, func(t *testing.T) {
				for _, value := range []any{nil, "synthetic-sensitive-value", 0} {
					before := s.tokenCounter
					pair, err := s.GenerateTokenWithProtectedClaims("user", map[string]any{"ordinary": true, alias: value})
					require.Nil(t, pair)
					require.ErrorIs(t, err, jwtpolicy.ErrReservedClaim)
					require.Equal(t, "protect custom JWT claims: "+jwtpolicy.ErrReservedClaim.Error(), err.Error())
					require.Equal(t, before, s.tokenCounter)
					require.Empty(t, emitter.events)
				}
			})
		}
	}
}

func TestGenerateTokenWithProtectedClaimsSignedAndPurpose(t *testing.T) {
	s, emitter := protectedMintService()
	custom := map[string]any{"email": "fixture@example.test", "roles": []string{"reader"}, "permissions": []string{"read"}, "tenant": "fixture", "nested": map[string]any{"exp": 0}}
	pair, err := s.GenerateTokenWithProtectedClaims("user", custom)
	require.NoError(t, err)
	require.NotNil(t, pair)
	require.Equal(t, int64(2), s.tokenCounter)
	require.Len(t, emitter.events, 1)
	require.Equal(t, EventTypeTokenGenerated, emitter.events[0].Type())
	now := time.Now()
	accessPolicy := jwtpolicy.FirstPartyPolicy{Purpose: jwtpolicy.Access, MaxLifetime: time.Hour, Issuer: "test-issuer"}
	refreshPolicy := jwtpolicy.FirstPartyPolicy{Purpose: jwtpolicy.Refresh, MaxLifetime: 24 * time.Hour, Issuer: "test-issuer"}
	access, err := jwtpolicy.VerifyFirstPartyHS256(pair.AccessToken, []byte(s.config.JWT.Secret), accessPolicy, now)
	require.NoError(t, err)
	refresh, err := jwtpolicy.VerifyFirstPartyHS256(pair.RefreshToken, []byte(s.config.JWT.Secret), refreshPolicy, now)
	require.NoError(t, err)
	for _, got := range []jwtpolicy.VerifiedFirstParty{access, refresh} {
		require.Equal(t, "user", got.Claims["user_id"])
		require.Equal(t, "user", got.Claims["sub"])
		require.Equal(t, "test-issuer", got.Claims["iss"])
	}
	require.Equal(t, json.Number("1"), access.Claims["counter"])
	require.Equal(t, json.Number("2"), refresh.Claims["counter"])
	require.Equal(t, "fixture", access.Claims["tenant"])
	require.Equal(t, "fixture@example.test", access.Claims["email"])
	require.Equal(t, []any{"reader"}, access.Claims["roles"])
	require.Equal(t, []any{"read"}, access.Claims["permissions"])
	require.Equal(t, map[string]any{"exp": json.Number("0")}, access.Claims["nested"])
	require.NotContains(t, refresh.Claims, "tenant")
	_, err = jwtpolicy.VerifyFirstPartyHS256(pair.RefreshToken, []byte(s.config.JWT.Secret), accessPolicy, now)
	require.ErrorIs(t, err, jwtpolicy.ErrPurpose)
	_, err = jwtpolicy.VerifyFirstPartyHS256(pair.AccessToken, []byte(s.config.JWT.Secret), refreshPolicy, now)
	require.ErrorIs(t, err, jwtpolicy.ErrPurpose)
	claims, err := s.ValidateToken(pair.AccessToken)
	require.NoError(t, err)
	require.Equal(t, "user", claims.UserID)
	require.Equal(t, []string{"reader"}, claims.Roles)
	_, err = s.ValidateToken(pair.RefreshToken)
	require.ErrorIs(t, err, ErrTokenInvalid)
	_, err = s.GenerateTokenWithProtectedClaims("user", nil)
	require.NoError(t, err)
}

func TestGenerateTokenLegacyClaimOverrideCompatibility(t *testing.T) {
	s, _ := protectedMintService()
	// This is an intentional compatibility control, not a recommended way to
	// mint tokens. Existing consumers are not silently migrated to the new API.
	pair, err := s.GenerateToken("original", map[string]any{"user_id": "legacy", "sub": "legacy-subject", "iss": "legacy-issuer", "counter": 123})
	require.NoError(t, err)
	token, err := jwt.Parse(pair.AccessToken, func(_ *jwt.Token) (any, error) { return []byte(s.config.JWT.Secret), nil }, jwt.WithValidMethods([]string{"HS256"}))
	require.NoError(t, err)
	require.True(t, token.Valid)
	claims := token.Claims.(jwt.MapClaims)
	require.Equal(t, "legacy", claims["user_id"])
	require.Equal(t, "legacy-subject", claims["sub"])
	require.Equal(t, "legacy-issuer", claims["iss"])
	require.Equal(t, float64(123), claims["counter"])
}
