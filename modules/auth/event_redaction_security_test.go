package auth

import (
	"context"
	"encoding/json"
	cloudevents "github.com/cloudevents/sdk-go/v2"
	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/require"
	"testing"
	"time"
)

type securityCaptureEmitter struct{ events []cloudevents.Event }

func (e *securityCaptureEmitter) EmitEvent(_ context.Context, event cloudevents.Event) error {
	e.events = append(e.events, event)
	return nil
}

func TestAuthEventsExcludeSessionBearersAndMetadata(t *testing.T) {
	const secret = "synthetic-metadata-bearer"
	store := NewMemorySessionStore()
	service := NewService(&Config{Session: SessionConfig{MaxAge: time.Hour}}, NewMemoryUserStore(), store)
	emitter := &securityCaptureEmitter{}
	service.SetEventEmitter(emitter)
	session, err := service.CreateSession("user", map[string]interface{}{"credential": secret})
	require.NoError(t, err)
	require.Equal(t, secret, session.Metadata["credential"])
	_, err = service.GetSession(session.ID)
	require.NoError(t, err)
	require.NoError(t, service.DeleteSession(session.ID))
	expired := &Session{ID: "synthetic-expired-bearer", UserID: "user", Active: true, ExpiresAt: time.Now().Add(-time.Second)}
	require.NoError(t, store.Store(context.Background(), expired))
	_, err = service.GetSession(expired.ID)
	require.ErrorIs(t, err, ErrSessionExpired)
	require.Len(t, emitter.events, 4)
	want := []string{EventTypeSessionCreated, EventTypeSessionAccessed, EventTypeSessionDestroyed, EventTypeSessionExpired}
	for i, event := range emitter.events {
		require.Equal(t, want[i], event.Type())
		require.NotEmpty(t, event.ID())
		raw, err := json.Marshal(event)
		require.NoError(t, err)
		require.NotContains(t, string(raw), session.ID)
		require.NotContains(t, string(raw), expired.ID)
		require.NotContains(t, string(raw), secret)
		require.Contains(t, string(raw), "userID")
	}
}

func TestAuthExpiredTokenEventsDoNotExposeTokenPrefixes(t *testing.T) {
	cfg := &Config{JWT: JWTConfig{Secret: "synthetic-signing-key"}}
	service := NewService(cfg, NewMemoryUserStore(), NewMemorySessionStore())
	emitter := &securityCaptureEmitter{}
	service.SetEventEmitter(emitter)
	for _, kind := range []string{"access", "refresh"} {
		token := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{"type": kind, "exp": time.Now().Add(-time.Hour).Unix()})
		signed, err := token.SignedString([]byte(cfg.JWT.Secret))
		require.NoError(t, err)
		if kind == "access" {
			_, err = service.ValidateToken(signed)
		} else {
			_, err = service.RefreshToken(signed)
		}
		require.ErrorIs(t, err, ErrTokenExpired)
		raw, err := json.Marshal(emitter.events[len(emitter.events)-1])
		require.NoError(t, err)
		require.NotContains(t, string(raw), signed[:10])
	}
}

func TestAuthOAuthEventsOmitStateAndProviderPayload(t *testing.T) {
	const state = "synthetic-oauth-state"
	const credential = "synthetic-provider-payload"
	server := NewMockOAuth2Server()
	defer server.Close()
	server.SetUserInfo(map[string]interface{}{"id": "synthetic-user", "credential": credential})
	cfg := &Config{OAuth2: OAuth2Config{Providers: map[string]OAuth2Provider{"local": server.OAuth2Config("http://localhost:8080/callback")}}}
	service := NewService(cfg, NewMemoryUserStore(), NewMemorySessionStore())
	emitter := &securityCaptureEmitter{}
	service.SetEventEmitter(emitter)
	url, err := service.GetOAuth2AuthURL("local", state)
	require.NoError(t, err)
	require.Contains(t, url, state)
	result, err := service.ExchangeOAuth2Code("local", server.GetValidCode(), state)
	require.NoError(t, err)
	require.Equal(t, credential, result.UserInfo["credential"])
	require.Equal(t, server.GetValidToken(), result.AccessToken)
	require.Len(t, emitter.events, 2)
	for _, event := range emitter.events {
		raw, err := json.Marshal(event)
		require.NoError(t, err)
		require.NotContains(t, string(raw), state)
		require.NotContains(t, string(raw), credential)
		require.NotContains(t, string(raw), server.GetValidToken())
		require.Contains(t, string(raw), "\"provider\":\"local\"")
	}
}
