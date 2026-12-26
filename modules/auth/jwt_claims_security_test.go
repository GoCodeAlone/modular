package auth

import (
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/require"
)

func TestValidateTokenRejectsInvalidTimestampClaims(t *testing.T) {
	const secret = "synthetic-claim-contract-signing-key"
	now := time.Now().Truncate(time.Second)
	for _, tc := range []struct {
		name  string
		key   string
		value any
		omit  bool
		want  error
	}{
		{"missing_issued_at", "iat", nil, true, ErrTokenMalformed},
		{"null_issued_at", "iat", nil, false, ErrTokenMalformed},
		{"string_issued_at", "iat", "invalid", false, ErrTokenMalformed},
		{"object_issued_at", "iat", map[string]any{"seconds": 1}, false, ErrTokenMalformed},
		{"bool_issued_at", "iat", true, false, ErrTokenMalformed},
		{"out_of_range_issued_at", "iat", float64(1 << 63), false, ErrTokenMalformed},
		{"missing_expiration", "exp", nil, true, ErrTokenMalformed},
		{"null_expiration", "exp", nil, false, ErrTokenInvalid},
		{"string_expiration", "exp", "invalid", false, ErrTokenInvalid},
		{"object_expiration", "exp", map[string]any{"seconds": 1}, false, ErrTokenInvalid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			service := NewService(&Config{JWT: JWTConfig{Secret: secret}}, NewMemoryUserStore(), NewMemorySessionStore())
			emitter := &securityCaptureEmitter{}
			service.SetEventEmitter(emitter)
			claims := jwt.MapClaims{"type": "access", "user_id": "synthetic-user", "iat": now.Unix(), "exp": now.Add(time.Hour).Unix()}
			if tc.omit {
				delete(claims, tc.key)
			} else {
				claims[tc.key] = tc.value
			}
			signed, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString([]byte(secret))
			require.NoError(t, err)
			var actual *Claims
			var validateErr error
			require.NotPanics(t, func() { actual, validateErr = service.ValidateToken(signed) })
			require.Nil(t, actual)
			require.ErrorIs(t, validateErr, tc.want)
			require.Empty(t, emitter.events)
		})
	}
}

func TestValidateTokenTimestampCompatibility(t *testing.T) {
	const secret = "synthetic-claim-contract-signing-key"
	now := time.Now().Truncate(time.Second)
	for _, method := range []*jwt.SigningMethodHMAC{jwt.SigningMethodHS256, jwt.SigningMethodHS384, jwt.SigningMethodHS512} {
		t.Run(method.Alg(), func(t *testing.T) {
			service := NewService(&Config{JWT: JWTConfig{Secret: secret}}, NewMemoryUserStore(), NewMemorySessionStore())
			emitter := &securityCaptureEmitter{}
			service.SetEventEmitter(emitter)
			claims := jwt.MapClaims{"type": "access", "user_id": "synthetic-user", "iat": float64(now.Unix()) + 0.5, "exp": float64(now.Add(time.Hour).Unix()) + 0.5, "custom": "value"}
			signed, err := jwt.NewWithClaims(method, claims).SignedString([]byte(secret))
			require.NoError(t, err)
			actual, err := service.ValidateToken(signed)
			require.NoError(t, err)
			require.Equal(t, now, actual.IssuedAt)
			require.Equal(t, now.Add(time.Hour), actual.ExpiresAt)
			require.Equal(t, "synthetic-user", actual.UserID)
			require.Equal(t, "value", actual.Custom["custom"])
			require.Len(t, emitter.events, 1)
			require.Equal(t, EventTypeTokenValidated, emitter.events[0].Type())
		})
	}
}
