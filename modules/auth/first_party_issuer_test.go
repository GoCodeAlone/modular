package auth

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/GoCodeAlone/modular/modules/auth/jwtpolicy"
	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/require"
)

const directID370 = "  Ålice ☃  "

type directClock370 struct {
	at    atomic.Value
	calls atomic.Int32
}

func directOptions370(t *testing.T) (FirstPartyIssuerOptions, *directClock370) {
	t.Helper()
	users := NewSnapshotMemoryUserStore()
	require.NoError(t, users.CreateUser(t.Context(), &User{ID: directID370, Active: true, Roles: []string{"fixture"}}))
	key := make([]byte, 32)
	_, err := rand.Read(key)
	require.NoError(t, err)
	clock := new(directClock370)
	clock.at.Store(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	return FirstPartyIssuerOptions{
		Users: users, Key: key,
		Clock:   func() time.Time { clock.calls.Add(1); return clock.at.Load().(time.Time) },
		Access:  jwtpolicy.FirstPartyPolicy{Issuer: "direct", Audience: "app", Purpose: jwtpolicy.Access, MaxLifetime: time.Minute},
		Refresh: jwtpolicy.FirstPartyPolicy{Issuer: "direct", Audience: "renew", Purpose: jwtpolicy.Refresh, MaxLifetime: time.Hour},
	}, clock
}

func directOwner370(t *testing.T, options FirstPartyIssuerOptions) *FirstPartyIssuer {
	t.Helper()
	owner, err := NewFirstPartyIssuer(options)
	require.NoError(t, err)
	require.True(t, owner != nil && owner.lookup != nil)
	return owner
}

func directPair370(t *testing.T, owner *FirstPartyIssuer) *TokenPair {
	t.Helper()
	pair, err := owner.IssuePair(t.Context(), directID370)
	require.NoError(t, err)
	require.True(t, pair != nil && pair.AccessToken != "" && pair.RefreshToken != "" && pair.AccessToken != pair.RefreshToken)
	return pair
}

// Refusal diagnostics must not print a returned pair, compact or backend error.
func directRefusal370(t *testing.T, got, want error, prefix string) {
	t.Helper()
	if !errors.Is(got, want) || got.Error() != prefix+want.Error() {
		t.Fatalf("expected fixed refusal %v", want)
	}
}

func directNoPair370(t *testing.T, owner *FirstPartyIssuer, ctx context.Context, id string, want error) {
	t.Helper()
	pair, err := owner.IssuePair(ctx, id)
	require.True(t, pair == nil)
	prefix := ""
	if want == context.Canceled || want == context.DeadlineExceeded {
		prefix = "issue pair: "
	}
	directRefusal370(t, err, want, prefix)
}

func directVerify370(t *testing.T, owner *FirstPartyIssuer, purpose jwtpolicy.Purpose, compact string, want error) FirstPartyClaims {
	t.Helper()
	got, err := owner.Verify(purpose, compact)
	if want != nil {
		directRefusal370(t, err, want, "verify token: ")
		require.True(t, got == (FirstPartyClaims{}))
	} else {
		require.NoError(t, err)
		require.Equal(t, directID370, got.Subject)
		require.Equal(t, purpose, got.Purpose)
	}
	return got
}

func TestFirstPartyIssuerPair(t *testing.T) {
	for _, tc := range []struct {
		name            string
		access, refresh time.Duration
	}{
		{"zero-default", 0, 0},
		{"explicit-skew", time.Minute, 5 * time.Minute},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o, clock := directOptions370(t)
			o.Access.Leeway, o.Refresh.Leeway = tc.access, tc.refresh
			policies := []jwtpolicy.FirstPartyPolicy{o.Access, o.Refresh}
			key := append([]byte(nil), o.Key...)
			at := time.Date(2026, 1, 2, 3, 4, 5, 999999999, time.FixedZone("fixture", 5*3600))
			clock.at.Store(at)
			issued := at.UTC().Truncate(time.Second)
			owner := directOwner370(t, o)
			clear(o.Key)
			o.Access, o.Refresh = o.Refresh, o.Access
			o.Users, o.Clock = nil, nil
			var reads atomic.Int32
			lookup := owner.lookup
			owner.lookup = func(ctx context.Context, id string) (*User, error) {
				reads.Add(1)
				return lookup(ctx, id)
			}
			before := clock.calls.Load()
			pair := directPair370(t, owner)
			require.Equal(t, before+1, clock.calls.Load())
			require.Equal(t, "Bearer", pair.TokenType)
			require.Equal(t, int64(policies[0].MaxLifetime/time.Second), pair.ExpiresIn)
			require.Equal(t, issued.Add(policies[0].MaxLifetime), pair.ExpiresAt)
			for i, compact := range []string{pair.AccessToken, pair.RefreshToken} {
				p := policies[i]
				exp := issued.Add(p.MaxLifetime)
				wire, err := jwtpolicy.VerifyFirstPartyHS256(compact, key, p, at)
				require.NoError(t, err)
				require.Equal(t, jwt.MapClaims{
					"sub": directID370, "user_id": directID370, "iss": p.Issuer,
					"aud": []any{p.Audience}, "type": string(p.Purpose),
					"iat": json.Number(strconv.FormatInt(issued.Unix(), 10)),
					"exp": json.Number(strconv.FormatInt(exp.Unix(), 10)),
				}, wire.Claims)
				verify := func(now time.Time, purpose jwtpolicy.Purpose, want error) {
					t.Helper()
					clock.at.Store(now)
					before := clock.calls.Load()
					got := directVerify370(t, owner, purpose, compact, want)
					require.Equal(t, before+1, clock.calls.Load())
					if want == nil {
						require.Equal(t, FirstPartyClaims{Subject: directID370, Purpose: p.Purpose, IssuedAt: issued, ExpiresAt: exp}, got)
					}
				}
				verify(at, p.Purpose, nil)
				verify(at, policies[1-i].Purpose, jwtpolicy.ErrInvalidToken)
				verify(issued.Add(-p.Leeway), p.Purpose, nil)
				verify(issued.Add(-p.Leeway-time.Nanosecond), p.Purpose, jwtpolicy.ErrNotYetValid)
				verify(exp.Add(p.Leeway-time.Nanosecond), p.Purpose, nil)
				verify(exp.Add(p.Leeway), p.Purpose, jwtpolicy.ErrExpired)
			}
			require.Equal(t, int32(1), reads.Load())
		})
	}
}

func TestFirstPartyIssuerIndependentOwners(t *testing.T) {
	for _, field := range []string{"issuer", "access-audience", "refresh-audience"} {
		t.Run(field, func(t *testing.T) {
			a, _ := directOptions370(t)
			b := a
			switch field {
			case "issuer":
				b.Access.Issuer, b.Refresh.Issuer = "direct ", "direct "
			case "access-audience":
				b.Access.Audience += " "
			case "refresh-audience":
				b.Refresh.Audience += " "
			}
			owners := []*FirstPartyIssuer{directOwner370(t, a), directOwner370(t, b)}
			for i, owner := range owners {
				pair := directPair370(t, owner)
				for j, compact := range []string{pair.AccessToken, pair.RefreshToken} {
					purpose := []jwtpolicy.Purpose{jwtpolicy.Access, jwtpolicy.Refresh}[j]
					directVerify370(t, owner, purpose, compact, nil)
					var want error
					if field == "issuer" || field == string(purpose)+"-audience" {
						want = jwtpolicy.ErrInvalidToken
					}
					directVerify370(t, owners[1-i], purpose, compact, want)
				}
			}
		})
	}
}

func TestFirstPartyIssuerOptions(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*FirstPartyIssuerOptions)
	}{
		{"short-key", func(o *FirstPartyIssuerOptions) { o.Key = o.Key[:31] }},
		{"blank-issuer", func(o *FirstPartyIssuerOptions) { o.Access.Issuer, o.Refresh.Issuer = " ", " " }},
		{"missing-access-issuer", func(o *FirstPartyIssuerOptions) { o.Access.Issuer = "" }},
		{"missing-refresh-issuer", func(o *FirstPartyIssuerOptions) { o.Refresh.Issuer = "" }},
		{"missing-store", func(o *FirstPartyIssuerOptions) { o.Users = nil }},
		{"access-purpose", func(o *FirstPartyIssuerOptions) { o.Access.Purpose = jwtpolicy.Refresh }},
		{"refresh-purpose", func(o *FirstPartyIssuerOptions) { o.Refresh.Purpose = jwtpolicy.Access }},
		{"missing-access-audience", func(o *FirstPartyIssuerOptions) { o.Access.Audience = "" }},
		{"missing-refresh-audience", func(o *FirstPartyIssuerOptions) { o.Refresh.Audience = "" }},
		{"same-audience", func(o *FirstPartyIssuerOptions) { o.Refresh.Audience = o.Access.Audience }},
		{"missing-clock", func(o *FirstPartyIssuerOptions) { o.Clock = nil }},
		{"zero-ttl", func(o *FirstPartyIssuerOptions) { o.Access.MaxLifetime = 0 }},
		{"fractional-ttl", func(o *FirstPartyIssuerOptions) { o.Refresh.MaxLifetime += time.Nanosecond }},
		{"negative-skew", func(o *FirstPartyIssuerOptions) { o.Access.Leeway = -time.Nanosecond }},
		{"skew-over-ttl", func(o *FirstPartyIssuerOptions) { o.Access.Leeway = o.Access.MaxLifetime + time.Nanosecond }},
		{"skew-over-cap", func(o *FirstPartyIssuerOptions) { o.Refresh.Leeway = 5*time.Minute + time.Nanosecond }},
		{"different-issuer", func(o *FirstPartyIssuerOptions) { o.Refresh.Issuer += " " }},
		{"invalid-issuer", func(o *FirstPartyIssuerOptions) { o.Access.Issuer, o.Refresh.Issuer = "a\xff", "a\xff" }},
		{"invalid-access-audience", func(o *FirstPartyIssuerOptions) { o.Access.Audience = "a\xff" }},
		{"invalid-refresh-audience", func(o *FirstPartyIssuerOptions) { o.Refresh.Audience = "a\xff" }},
		{"blank-access-audience", func(o *FirstPartyIssuerOptions) { o.Access.Audience = "\t " }},
		{"blank-refresh-audience", func(o *FirstPartyIssuerOptions) { o.Refresh.Audience = "\t " }},
		{"zero-store", func(o *FirstPartyIssuerOptions) { o.Users = &MemoryUserStore{} }},
		{"legacy-store", func(o *FirstPartyIssuerOptions) { o.Users = NewMemoryUserStore() }},
		{"fractional-access", func(o *FirstPartyIssuerOptions) { o.Access.MaxLifetime -= time.Nanosecond }},
		{"zero-refresh", func(o *FirstPartyIssuerOptions) { o.Refresh.MaxLifetime = 0 }},
		{"access-over-cap", func(o *FirstPartyIssuerOptions) { o.Access.MaxLifetime = 24*time.Hour + time.Second }},
		{"refresh-over-cap", func(o *FirstPartyIssuerOptions) { o.Refresh.MaxLifetime = 7*24*time.Hour + time.Second }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o, _ := directOptions370(t)
			tc.change(&o)
			owner, err := NewFirstPartyIssuer(o)
			require.True(t, owner == nil)
			directRefusal370(t, err, jwtpolicy.ErrInvalidPolicy, "")
		})
	}
}

func TestFirstPartyIssuerUninitialized(t *testing.T) {
	for _, owner := range []*FirstPartyIssuer{nil, {}} {
		directNoPair370(t, owner, t.Context(), directID370, jwtpolicy.ErrInvalidPolicy)
		directVerify370(t, owner, jwtpolicy.Access, "", jwtpolicy.ErrInvalidPolicy)
	}
}

func TestFirstPartyIssuerClock(t *testing.T) {
	const last int64 = 253402300799
	for _, tc := range []struct {
		name            string
		now             int64
		access, refresh time.Duration
		valid           bool
	}{
		{"minimum", 1, time.Second, time.Second, true},
		{"ceilings", last - 7*86400, 24 * time.Hour, 7 * 24 * time.Hour, true},
		{"access-last", last - 2, 2 * time.Second, time.Second, true},
		{"access-overflow", last - 1, 2 * time.Second, time.Second, false},
		{"refresh-overflow", last - 7*86400 + 1, 24 * time.Hour, 7 * 24 * time.Hour, false},
		{"epoch", 0, time.Second, time.Second, false},
		{"out-of-range", last + 1, time.Second, time.Second, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o, clock := directOptions370(t)
			o.Access.MaxLifetime, o.Refresh.MaxLifetime = tc.access, tc.refresh
			owner := directOwner370(t, o)
			issued := time.Unix(tc.now, 0).UTC()
			clock.at.Store(issued.Add(999999999 * time.Nanosecond))
			if !tc.valid {
				directNoPair370(t, owner, t.Context(), directID370, jwtpolicy.ErrInvalidPolicy)
				return
			}
			pair := directPair370(t, owner)
			for i, compact := range []string{pair.AccessToken, pair.RefreshToken} {
				p := []jwtpolicy.FirstPartyPolicy{o.Access, o.Refresh}[i]
				got := directVerify370(t, owner, p.Purpose, compact, nil)
				require.Equal(t, issued, got.IssuedAt)
				require.Equal(t, issued.Add(p.MaxLifetime), got.ExpiresAt)
			}
		})
	}
}

func TestFirstPartyIssuerSubject(t *testing.T) {
	for _, tc := range []struct {
		name, id      string
		want          error
		reads, clocks int32
	}{
		{"nil-context", directID370, ErrFirstPartySubject, 0, 0},
		{"empty", "", ErrFirstPartySubject, 0, 0},
		{"blank", " \t ", ErrFirstPartySubject, 0, 0},
		{"invalid-utf8", "a\xff", ErrFirstPartySubject, 0, 0},
		{"missing", "unregistered", ErrFirstPartySubject, 1, 0},
		{"nil-result", directID370, ErrFirstPartySubject, 1, 0},
		{"alias", directID370, ErrFirstPartySubject, 1, 0},
		{"backend", directID370, ErrFirstPartySubject, 1, 0},
		{"canceled-before", directID370, context.Canceled, 0, 0},
		{"deadline-before", directID370, context.DeadlineExceeded, 0, 0},
		{"canceled-during", directID370, context.Canceled, 1, 0},
		{"canceled-after", directID370, context.Canceled, 1, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o, clock := directOptions370(t)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			switch tc.name {
			case "nil-context":
				ctx = nil
			case "canceled-before":
				cancel()
			case "deadline-before":
				var stop context.CancelFunc
				ctx, stop = context.WithDeadline(t.Context(), time.Unix(1, 0))
				defer stop()
			case "canceled-after":
				now := o.Clock
				o.Clock = func() time.Time { cancel(); return now() }
			}
			owner := directOwner370(t, o)
			lookup := owner.lookup
			var reads atomic.Int32
			owner.lookup = func(received context.Context, id string) (*User, error) {
				reads.Add(1)
				require.Equal(t, tc.id, id)
				u, err := lookup(received, id)
				switch tc.name {
				case "nil-result":
					return nil, nil
				case "backend":
					return u, errors.New("fixture-only lookup detail")
				case "alias":
					require.NoError(t, err)
					u.ID = strings.TrimSpace(id)
				case "canceled-during":
					cancel()
				}
				return u, err
			}
			before := clock.calls.Load()
			directNoPair370(t, owner, ctx, tc.id, tc.want)
			require.Equal(t, tc.reads, reads.Load())
			require.Equal(t, tc.clocks, clock.calls.Load()-before)
		})
	}
}

func TestFirstPartyIssuerConcurrentUpdate(t *testing.T) {
	o, _ := directOptions370(t)
	owner := directOwner370(t, o)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	read, release := make(chan struct{}), make(chan struct{})
	lookup := owner.lookup
	var calls atomic.Int32
	owner.lookup = func(ctx context.Context, id string) (*User, error) {
		u, err := lookup(ctx, id)
		if calls.Add(1) == 1 {
			close(read)
			select {
			case <-release:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		return u, err
	}
	type result struct {
		pair *TokenPair
		err  error
	}
	done := make(chan result, 1)
	exited := make(chan struct{})
	go func() {
		defer close(exited)
		pair, err := owner.IssuePair(ctx, directID370)
		done <- result{pair, err}
	}()
	defer func() {
		cancel()
		select {
		case <-exited:
		case <-time.After(5 * time.Second):
			t.Error("issuer did not exit")
		}
	}()
	select {
	case <-read:
	case <-ctx.Done():
		t.Fatal("snapshot lookup did not complete")
	}
	user, err := o.Users.GetUser(ctx, directID370)
	require.NoError(t, err)
	user.Active = false
	require.NoError(t, o.Users.UpdateUser(ctx, user))
	close(release)
	// Eligibility is evaluated at the detached lookup. Deactivation affects
	// subsequent issuance and does not revoke an existing compact.
	select {
	case got := <-done:
		require.NoError(t, got.err)
		require.True(t, got.pair != nil)
		directNoPair370(t, owner, ctx, directID370, ErrFirstPartySubject)
		directVerify370(t, owner, jwtpolicy.Access, got.pair.AccessToken, nil)
		directVerify370(t, owner, jwtpolicy.Refresh, got.pair.RefreshToken, nil)
		require.Equal(t, int32(2), calls.Load())
	case <-ctx.Done():
		t.Fatal("in-flight issuance did not complete")
	}
}

func directClaims370(o FirstPartyIssuerOptions, now time.Time) jwt.MapClaims {
	return jwt.MapClaims{
		"sub": directID370, "user_id": directID370, "iss": o.Access.Issuer,
		"aud": []string{o.Access.Audience}, "type": string(jwtpolicy.Access),
		"iat": now.Unix(), "exp": now.Add(o.Access.MaxLifetime).Unix(),
	}
}

func directCompact370(t *testing.T, claims jwt.MapClaims, key []byte, method jwt.SigningMethod) string {
	t.Helper()
	compact, err := jwt.NewWithClaims(method, claims).SignedString(key)
	require.NoError(t, err)
	return compact
}

func TestFirstPartyIssuerVerify(t *testing.T) {
	o, clock := directOptions370(t)
	owner := directOwner370(t, o)
	now := o.Clock()
	aud := o.Access.Audience
	for _, tc := range []struct {
		name, field string
		value       any
		want        error
	}{
		{"valid", "", nil, nil},
		{"scalar", "aud", aud, jwtpolicy.ErrInvalidToken},
		{"empty", "aud", []string{}, jwtpolicy.ErrInvalidToken},
		{"repeated", "aud", []string{aud, aud}, jwtpolicy.ErrInvalidToken},
		{"extra", "aud", []string{aud, "other"}, jwtpolicy.ErrInvalidToken},
		{"different-id", "user_id", strings.TrimSpace(directID370), jwtpolicy.ErrInvalidToken},
		{"blank-id", "user_id", " ", jwtpolicy.ErrInvalidToken},
		{"missing-id", "user_id", nil, jwtpolicy.ErrInvalidToken},
		{"missing-subject", "sub", nil, jwtpolicy.ErrInvalidToken},
		{"numeric-subject", "sub", 7, jwtpolicy.ErrInvalidToken},
		{"missing-purpose", "type", nil, jwtpolicy.ErrPurpose},
		{"other-purpose", "type", string(jwtpolicy.Refresh), jwtpolicy.ErrPurpose},
		{"other-key", "", nil, jwtpolicy.ErrInvalidToken},
		{"other-algorithm", "", nil, jwtpolicy.ErrInvalidToken},
		{"missing-iat", "iat", nil, jwtpolicy.ErrMalformed},
		{"missing-exp", "exp", nil, jwtpolicy.ErrMalformed},
		{"zero-iat", "iat", 0, jwtpolicy.ErrMalformed},
		{"zero-exp", "exp", 0, jwtpolicy.ErrMalformed},
		{"null-iat", "iat", nil, jwtpolicy.ErrMalformed},
		{"null-exp", "exp", nil, jwtpolicy.ErrMalformed},
		{"fractional-iat", "iat", float64(now.Unix()) + 0.5, jwtpolicy.ErrMalformed},
		{"range-exp", "exp", int64(253402300800), jwtpolicy.ErrMalformed},
		{"future-iat", "iat", now.Unix() + 1, jwtpolicy.ErrNotYetValid},
		{"expired", "exp", now.Unix(), jwtpolicy.ErrExpired},
		{"lifetime", "exp", now.Add(o.Access.MaxLifetime + time.Second).Unix(), jwtpolicy.ErrLifetime},
	} {
		t.Run(tc.name, func(t *testing.T) {
			claims := directClaims370(o, now)
			method, key := jwt.SigningMethodHS256, o.Key
			switch tc.name {
			case "other-key":
				other, _ := directOptions370(t)
				key = other.Key
			case "other-algorithm":
				method = jwt.SigningMethodHS384
			case "blank-id":
				claims["sub"] = tc.value
			case "expired":
				claims["iat"] = now.Unix() - 1
			}
			if strings.HasPrefix(tc.name, "missing-") {
				delete(claims, tc.field)
			} else if tc.field != "" {
				claims[tc.field] = tc.value
			}
			compact := directCompact370(t, claims, key, method)
			directVerify370(t, owner, jwtpolicy.Access, compact, tc.want)
		})
	}
	t.Run("unknown-purpose", func(t *testing.T) {
		compact := directCompact370(t, directClaims370(o, now), o.Key, jwt.SigningMethodHS256)
		before := clock.calls.Load()
		directVerify370(t, owner, jwtpolicy.Purpose("unknown"), compact, jwtpolicy.ErrInvalidPolicy)
		require.Equal(t, before, clock.calls.Load())
	})
	t.Run("not-before", func(t *testing.T) {
		o.Access.Leeway = 2 * time.Second
		owner := directOwner370(t, o)
		claims := directClaims370(o, now)
		first := now.Add(10 * time.Second)
		claims["nbf"] = first.Add(o.Access.Leeway).Unix()
		compact := directCompact370(t, claims, o.Key, jwt.SigningMethodHS256)
		clock.at.Store(first.Add(-time.Nanosecond))
		directVerify370(t, owner, jwtpolicy.Access, compact, jwtpolicy.ErrNotYetValid)
		clock.at.Store(first)
		directVerify370(t, owner, jwtpolicy.Access, compact, nil)
	})
}

func TestFirstPartyIssuerCompactLimit(t *testing.T) {
	for _, size := range []int{16 << 10, (16 << 10) + 1} {
		t.Run(strconv.Itoa(size), func(t *testing.T) {
			o, _ := directOptions370(t)
			now := o.Clock()
			// Grow only the refresh audience. This exercises the complete
			// pair requirement when the access compact still fits.
			claims := directClaims370(o, now)
			claims["aud"] = []string{o.Refresh.Audience}
			claims["type"] = string(jwtpolicy.Refresh)
			claims["exp"] = now.Add(o.Refresh.MaxLifetime).Unix()
			payload, err := json.Marshal(claims)
			require.NoError(t, err)
			control := directCompact370(t, claims, o.Key, jwt.SigningMethodHS256)
			overhead := len(control) - base64.RawURLEncoding.EncodedLen(len(payload))
			o.Refresh.Audience += strings.Repeat("x", base64.RawURLEncoding.DecodedLen(size-overhead)-len(payload))
			owner := directOwner370(t, o)
			claims["aud"] = []string{o.Refresh.Audience}
			compact := directCompact370(t, claims, o.Key, jwt.SigningMethodHS256)
			require.Equal(t, size, len(compact))
			if size > 16<<10 {
				directVerify370(t, owner, jwtpolicy.Refresh, compact, jwtpolicy.ErrMalformed)
				directNoPair370(t, owner, t.Context(), directID370, ErrFirstPartyIssue)
				return
			}
			directVerify370(t, owner, jwtpolicy.Refresh, compact, nil)
			pair := directPair370(t, owner)
			require.Equal(t, size, len(pair.RefreshToken))
			directVerify370(t, owner, jwtpolicy.Refresh, pair.RefreshToken, nil)
		})
	}
}
