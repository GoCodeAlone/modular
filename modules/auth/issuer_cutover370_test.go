package auth

import (
	"encoding/json"
	"strconv"
	"testing"
	"time"

	"github.com/GoCodeAlone/modular"
	"github.com/GoCodeAlone/modular/modules/auth/jwtpolicy"
	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/require"
)

// These are compatibility characterizations of the actual issuer, not
// authorization of caller-owned reserved attributes. The opt-in claim guard
// does not promise a new issuer/audience policy. This module registers a Go
// service, not a JWT issuance HTTP or YAML adapter.
func issuerCutoverService(t *testing.T, registered bool) (AuthService, *Service, *securityCaptureEmitter) {
	t.Helper()
	s, emitter := protectedMintService()
	if !registered {
		return s, s, emitter
	}
	// Use the same real config and key as the direct issuer fixture.
	cfg := *s.config
	cfg.Password = PasswordConfig{MinLength: 1, BcryptCost: 4}
	app := modular.NewStdApplication(modular.NewStdConfigProvider(struct{}{}), &testLogger{})
	app.RegisterConfigSection("auth", modular.NewStdConfigProvider(&cfg))
	app.RegisterModule(NewModule())
	require.NoError(t, app.Init())
	var legacy AuthService
	var actual *Service
	require.NoError(t, app.GetService(ServiceName, &legacy))
	require.NoError(t, app.GetService(ServiceName, &actual))
	require.Same(t, actual, legacy, "registered interface and concrete entrypoint must share the actual issuer owner, not a copied Service")
	actual.SetEventEmitter(emitter)
	return legacy, actual, emitter
}

func issuerCutoverSignedClaims(t *testing.T, compact string, s *Service) jwt.MapClaims {
	t.Helper()
	// Inspect signature-verified claim bytes only. JSONNumber and the
	// default JWT claims validator treat numeric zero differently from the
	// legacy parser; acceptance is exercised separately by the real service
	// and explicit strict verifier below. Never use this helper for auth.
	token, err := jwt.Parse(compact, func(_ *jwt.Token) (any, error) { return []byte(s.config.JWT.Secret), nil }, jwt.WithValidMethods([]string{"HS256"}), jwt.WithJSONNumber(), jwt.WithoutClaimsValidation())
	require.NoError(t, err)
	require.True(t, token.Valid)
	claims, ok := token.Claims.(jwt.MapClaims)
	require.True(t, ok)
	return claims
}

func issuerCutoverRefuses(t *testing.T, s *Service, e *securityCaptureEmitter, claims map[string]any) {
	t.Helper()
	beforeCounter, beforeEvents := s.tokenCounter, len(e.events)
	pair, err := s.GenerateTokenWithProtectedClaims("issuer-user", claims)
	require.Nil(t, pair)
	require.ErrorIs(t, err, jwtpolicy.ErrReservedClaim)
	require.Equal(t, beforeCounter, s.tokenCounter, "refused issuance must not allocate counters")
	require.Len(t, e.events, beforeEvents, "refused issuance must not emit events")
}

func TestIssuerCutoverLegacyEpochExpiry(t *testing.T) {
	for _, entry := range []struct {
		name       string
		registered bool
	}{{"direct-go", false}, {"registered-go", true}} {
		t.Run(entry.name, func(t *testing.T) {
			legacy, s, e := issuerCutoverService(t, entry.registered)
			counter := s.tokenCounter
			beforeEvents := len(e.events)
			// Fixed numeric dates supplied by a synthetic legacy caller. No mocked
			// signing, parser or clock, and no assumption that ExpiresAt is authority.
			supplied := map[string]any{"exp": 0, "iat": 1, "user_id": "legacy-user", "sub": "legacy-subject", "iss": "legacy-issuer", "counter": 123}
			pair, err := legacy.GenerateToken("issuer-user", supplied)
			require.NoError(t, err)
			require.Equal(t, counter+2, s.tokenCounter)
			require.Len(t, e.events, beforeEvents+1)
			require.Equal(t, EventTypeTokenGenerated, e.events[beforeEvents].Type())
			signed := issuerCutoverSignedClaims(t, pair.AccessToken, s)
			require.Equal(t, json.Number("0"), signed["exp"])
			require.Equal(t, json.Number("1"), signed["iat"])
			require.Equal(t, "legacy-user", signed["user_id"])
			require.Equal(t, "legacy-subject", signed["sub"])
			require.Equal(t, "legacy-issuer", signed["iss"])
			require.Equal(t, json.Number("123"), signed["counter"])
			require.Equal(t, int64(s.config.JWT.Expiration.Seconds()), pair.ExpiresIn)
			require.NotEqual(t, int64(0), pair.ExpiresAt.Unix(), "legacy pair metadata is configured TTL, not the overridden signed expiration")
			validated, err := legacy.ValidateToken(pair.AccessToken)
			require.NoError(t, err, "legacy JWT library treats the signed numeric epoch expiration as absent; do not silently change existing callers")
			require.Equal(t, int64(0), validated.ExpiresAt.Unix())
			require.Equal(t, "legacy-user", validated.UserID)
			require.Equal(t, "legacy-issuer", validated.Issuer)
			policy := jwtpolicy.FirstPartyPolicy{Purpose: jwtpolicy.Access, MaxLifetime: s.config.JWT.Expiration, Issuer: s.config.JWT.Issuer}
			_, err = jwtpolicy.VerifyFirstPartyHS256(pair.AccessToken, []byte(s.config.JWT.Secret), policy, time.Unix(100, 0))
			require.ErrorIs(t, err, jwtpolicy.ErrMalformed, "strict positive integral NumericDate contract refuses epoch expiration")
			// The same legacy pair's refresh token was issued by the actual issuer,
			// not overridden by access custom claims.
			refreshPolicy := jwtpolicy.FirstPartyPolicy{Purpose: jwtpolicy.Refresh, MaxLifetime: s.config.JWT.RefreshExpiration, Issuer: s.config.JWT.Issuer}
			refresh, err := jwtpolicy.VerifyFirstPartyHS256(pair.RefreshToken, []byte(s.config.JWT.Secret), refreshPolicy, time.Now())
			require.NoError(t, err)
			require.Equal(t, "issuer-user", refresh.Claims["user_id"])
			require.Equal(t, "issuer-user", refresh.Claims["sub"])
			require.Equal(t, s.config.JWT.Issuer, refresh.Claims["iss"])
			require.Equal(t, json.Number(strconv.FormatInt(counter+2, 10)), refresh.Claims["counter"])
			issuerCutoverRefuses(t, s, e, map[string]any{"exp": 0})
			issuerCutoverRefuses(t, s, e, supplied)
		})
	}
}

func TestIssuerCutoverExplicitAudienceAndPurpose(t *testing.T) {
	for _, entry := range []struct {
		name       string
		registered bool
	}{{"direct-go", false}, {"registered-go", true}} {
		t.Run(entry.name, func(t *testing.T) {
			legacy, s, e := issuerCutoverService(t, entry.registered)
			key := []byte(s.config.JWT.Secret)
			policy := jwtpolicy.FirstPartyPolicy{Purpose: jwtpolicy.Access, MaxLifetime: s.config.JWT.Expiration, Issuer: s.config.JWT.Issuer, Audience: "fixture-audience"}
			// Valid legacy audience overrides remain valid for a verifier that has
			// explicitly selected that issuer, key, purpose and audience.
			supplied := map[string]any{"aud": "fixture-audience", "tenant": "fixture"}
			pair, err := legacy.GenerateToken("issuer-user", supplied)
			require.NoError(t, err)
			now := time.Now()
			access, err := jwtpolicy.VerifyFirstPartyHS256(pair.AccessToken, key, policy, now)
			require.NoError(t, err)
			require.Equal(t, "fixture-audience", access.Claims["aud"])
			require.Equal(t, "fixture", access.Claims["tenant"])
			require.Equal(t, "issuer-user", access.Claims["user_id"])
			require.Equal(t, s.config.JWT.Issuer, access.Claims["iss"])
			wrongAudience := policy
			wrongAudience.Audience = "different-audience"
			_, err = jwtpolicy.VerifyFirstPartyHS256(pair.AccessToken, key, wrongAudience, now)
			require.ErrorIs(t, err, jwtpolicy.ErrInvalidToken)
			wrongIssuer := policy
			wrongIssuer.Issuer = "different-issuer"
			_, err = jwtpolicy.VerifyFirstPartyHS256(pair.AccessToken, key, wrongIssuer, now)
			require.ErrorIs(t, err, jwtpolicy.ErrInvalidToken)
			_, err = jwtpolicy.VerifyFirstPartyHS256(pair.AccessToken, []byte("synthetic-different-key"), policy, now)
			require.ErrorIs(t, err, jwtpolicy.ErrInvalidToken)
			wrongPurpose := policy
			wrongPurpose.Purpose = jwtpolicy.Refresh
			_, err = jwtpolicy.VerifyFirstPartyHS256(pair.AccessToken, key, wrongPurpose, now)
			require.ErrorIs(t, err, jwtpolicy.ErrPurpose)
			// Guarded mint refuses the caller's audience override. The existing
			// issuer config has no first-party audience field; do not manufacture
			// one in a test, silently rewrite the token, or activate the verifier.
			issuerCutoverRefuses(t, s, e, supplied)
			beforeCounter, beforeEvents := s.tokenCounter, len(e.events)
			protected, err := s.GenerateTokenWithProtectedClaims("issuer-user", map[string]any{"tenant": "fixture"})
			require.NoError(t, err)
			require.Equal(t, beforeCounter+2, s.tokenCounter)
			require.Len(t, e.events, beforeEvents+1)
			now = time.Now()
			withoutAudience := policy
			withoutAudience.Audience = ""
			checked, err := jwtpolicy.VerifyFirstPartyHS256(protected.AccessToken, key, withoutAudience, now)
			require.NoError(t, err)
			require.NotContains(t, checked.Claims, "aud")
			_, err = jwtpolicy.VerifyFirstPartyHS256(protected.AccessToken, key, policy, now)
			require.ErrorIs(t, err, jwtpolicy.ErrInvalidToken, "requiring audience needs an explicit issuer-side contract before cutover")
			refreshPolicy := jwtpolicy.FirstPartyPolicy{Purpose: jwtpolicy.Refresh, MaxLifetime: s.config.JWT.RefreshExpiration, Issuer: s.config.JWT.Issuer}
			checkedRefresh, err := jwtpolicy.VerifyFirstPartyHS256(protected.RefreshToken, key, refreshPolicy, now)
			require.NoError(t, err)
			require.NotContains(t, checkedRefresh.Claims, "aud")
			refreshPolicy.Audience = policy.Audience
			_, err = jwtpolicy.VerifyFirstPartyHS256(protected.RefreshToken, key, refreshPolicy, now)
			require.ErrorIs(t, err, jwtpolicy.ErrInvalidToken)
		})
	}
}
