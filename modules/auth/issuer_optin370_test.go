package auth

import (
	"context"
	"encoding/json"
	"strconv"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/GoCodeAlone/modular"
	"github.com/GoCodeAlone/modular/modules/auth/jwtpolicy"
	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/require"
)

// Fixture settings only. No global issuer, TTL ceiling or migration choice.
// The trusted caller provides both policies independently of the issued pair.
const (
	subject370 = "fixture-user-370"
	issuer370  = "fixture-issuer-370"
	access370  = "fixture-resource-370"
	refresh370 = "fixture-renewal-370"
)

func policies370() [2]jwtpolicy.FirstPartyPolicy {
	return [2]jwtpolicy.FirstPartyPolicy{
		{Purpose: jwtpolicy.Access, Issuer: issuer370, Audience: access370, MaxLifetime: 3 * time.Minute},
		{Purpose: jwtpolicy.Refresh, Issuer: issuer370, Audience: refresh370, MaxLifetime: 12 * time.Minute},
	}
}

func dedicatedKey370() []byte { return []byte("fixture-only-opt-in-profile-370-material") }

func claims370(t *testing.T, got jwtpolicy.VerifiedFirstParty, p jwtpolicy.FirstPartyPolicy, now time.Time) {
	t.Helper()
	exp := now.Add(p.MaxLifetime)
	require.Equal(t, p.Purpose, got.Purpose)
	require.Equal(t, string(p.Purpose), got.Claims["type"])
	require.Equal(t, p.Issuer, got.Claims["iss"])
	require.Equal(t, subject370, got.Claims["sub"])
	require.Equal(t, subject370, got.Claims["user_id"])
	require.True(t, now.Equal(got.IssuedAt))
	require.True(t, exp.Equal(got.ExpiresAt))
	require.Equal(t, json.Number(strconv.FormatInt(now.Unix(), 10)), got.Claims["iat"])
	require.Equal(t, json.Number(strconv.FormatInt(exp.Unix(), 10)), got.Claims["exp"])
	if p.Audience == "" {
		_, present := got.Claims["aud"]
		require.False(t, present)
	} else {
		audiences, err := got.Claims.GetAudience()
		require.NoError(t, err)
		require.Equal(t, []string{p.Audience}, []string(audiences))
	}
}

// Exercise the actual library on the same signed bytes at every instant.
// The trusted expectation changes one dimension at a time. Do not infer
// wrapper behavior from this control or derive a policy from decoded claims.
func checkPolicy370(t *testing.T, compact string, p, other jwtpolicy.FirstPartyPolicy, issued time.Time) {
	t.Helper()
	check := func(policy jwtpolicy.FirstPartyPolicy, at time.Time, want error) {
		t.Helper()
		got, err := jwtpolicy.VerifyFirstPartyHS256(compact, dedicatedKey370(), policy, at)
		if want != nil {
			require.ErrorIs(t, err, want)
			require.True(t, got.Claims == nil && got.IssuedAt.IsZero() && got.ExpiresAt.IsZero() && got.Purpose == "")
			return
		}
		require.NoError(t, err)
		claims370(t, got, p, issued)
	}
	exp := issued.Add(p.MaxLifetime)
	require.Zero(t, p.Leeway)
	check(p, issued, nil)
	check(p, issued.Add(-time.Second), jwtpolicy.ErrNotYetValid)
	check(p, exp.Add(-time.Nanosecond), nil)
	check(p, exp, jwtpolicy.ErrExpired)
	changed := p
	changed.Audience = other.Audience
	check(changed, issued, jwtpolicy.ErrInvalidToken)
	changed = p
	changed.Issuer = "other-fixture-issuer"
	check(changed, issued, jwtpolicy.ErrInvalidToken)
	changed = p
	changed.Purpose = other.Purpose
	check(changed, issued, jwtpolicy.ErrPurpose)
	changed = p
	changed.Leeway = 2 * time.Second
	check(changed, issued.Add(-changed.Leeway), nil)
	check(changed, issued.Add(-changed.Leeway-time.Second), jwtpolicy.ErrNotYetValid)
	check(changed, exp.Add(changed.Leeway-time.Nanosecond), nil)
	check(changed, exp.Add(changed.Leeway), jwtpolicy.ErrExpired)
	changed.MaxLifetime -= time.Second
	check(changed, issued, jwtpolicy.ErrLifetime)
}

// Known synthetic library inputs only. No production service is invoked here.
func TestIssuerOptIn370PolicyControls(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	policies := policies370()
	for i, p := range policies {
		t.Run(string(p.Purpose), func(t *testing.T) {
			fixture := jwt.MapClaims{
				"iss": p.Issuer, "aud": p.Audience, "type": string(p.Purpose),
				"sub": subject370, "user_id": subject370,
				"iat": now.Unix(), "exp": now.Add(p.MaxLifetime).Unix(),
			}
			compact, err := jwt.NewWithClaims(jwt.SigningMethodHS256, fixture).SignedString(dedicatedKey370())
			require.NoError(t, err)
			checkPolicy370(t, compact, p, policies[1-i], now)
		})
	}
}

func app370(t *testing.T, entry string, users UserStore) (*Config, modular.Application, *testObserver) {
	t.Helper()
	cfg := &Config{
		JWT:      JWTConfig{Secret: "synthetic-legacy-370-material", Issuer: "legacy-370", Expiration: time.Hour, RefreshExpiration: 24 * time.Hour, Algorithm: "HS256"},
		Password: PasswordConfig{MinLength: 1, BcryptCost: 4},
	}
	if entry == "direct" {
		return cfg, nil, nil
	}
	cp := modular.NewStdConfigProvider(struct{}{})
	var app modular.Application
	var events *testObserver
	if entry == "observable" {
		observable := modular.NewObservableApplication(cp, &testLogger{})
		events = &testObserver{id: "issuer-opt-in-370"}
		require.NoError(t, observable.RegisterObserver(events, EventTypeTokenGenerated))
		app = observable
	} else {
		app = modular.NewStdApplication(cp, &testLogger{})
	}
	app.(interface{ SetConfigFeeders([]modular.Feeder) }).SetConfigFeeders([]modular.Feeder{})
	app.RegisterConfigSection("auth", modular.NewStdConfigProvider(cfg))
	require.NoError(t, app.RegisterService("user_store", users))
	app.RegisterModule(NewModule())
	return cfg, app, events
}

// Retrieve only after Init. Never substitute the interim Constructor service
// or replace the final emitter to manufacture evidence of observer delivery.
func final370(t *testing.T, app modular.Application, users UserStore) *Service {
	t.Helper()
	var legacy AuthService
	var actual *Service
	require.NoError(t, app.GetService(ServiceName, &legacy))
	require.NoError(t, app.GetService(ServiceName, &actual))
	require.True(t, actual != nil && legacy == actual && actual.userStore == users)
	return actual
}

func TestIssuerOptIn370LegacyCompatibility(t *testing.T) {
	for _, entry := range []string{"direct", "registered", "observable"} {
		t.Run(entry, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				users := NewSnapshotMemoryUserStore()
				cfg, app, events := app370(t, entry, users)
				var s *Service
				if app == nil {
					s = NewService(cfg, users, nil)
				} else {
					require.NoError(t, app.Init())
					defer func() { require.NoError(t, app.Stop()) }()
					s = final370(t, app, users)
				}
				if events == nil {
					require.True(t, s.eventEmitter == nil)
				} else {
					synctest.Wait()
					require.Zero(t, len(events.snapshot()))
				}
				now := time.Now().UTC().Truncate(time.Second)
				before := s.tokenCounter
				pair, err := s.GenerateTokenWithProtectedClaims(subject370, nil)
				require.NoError(t, err)
				require.True(t, pair != nil && pair.TokenType == "Bearer" && pair.ExpiresIn == 3600)
				require.Equal(t, before+2, s.tokenCounter)
				require.Equal(t, now.Add(time.Hour).Unix(), pair.ExpiresAt.Unix())
				if events != nil {
					synctest.Wait()
					require.Equal(t, 1, len(events.snapshot()))
				}
				for i, compact := range []string{pair.AccessToken, pair.RefreshToken} {
					p := policies370()[i]
					p.Issuer = "legacy-370"
					p.MaxLifetime = []time.Duration{time.Hour, 24 * time.Hour}[i]
					key := []byte("synthetic-legacy-370-material")
					rejected, err := jwtpolicy.VerifyFirstPartyHS256(compact, key, p, now)
					require.ErrorIs(t, err, jwtpolicy.ErrInvalidToken)
					require.True(t, rejected.Claims == nil)
					p.Audience = ""
					got, err := jwtpolicy.VerifyFirstPartyHS256(compact, key, p, now)
					require.NoError(t, err)
					claims370(t, got, p, now)
				}
				refused, err := s.GenerateTokenWithProtectedClaims(subject370, map[string]any{"aud": access370})
				require.ErrorIs(t, err, jwtpolicy.ErrReservedClaim)
				require.True(t, refused == nil)
				require.Equal(t, before+2, s.tokenCounter)
				if events != nil {
					synctest.Wait()
					seen := events.snapshot()
					require.Equal(t, 1, len(seen))
					require.Equal(t, EventTypeTokenGenerated, seen[0].Type())
				}
			})
		})
	}
}

// A test vocabulary for the proposed opt-in family. Error classes, the
// generated-event contract and operation shapes here are proposed choices.
// A future adapter may only translate options, register a production module
// before Init, and call actual methods on the owner chosen below. Never sign,
// rewrite or verify on behalf of the missing implementation in these adapters.
type options370 struct {
	key             []byte
	users           UserStore
	access, refresh jwtpolicy.FirstPartyPolicy
	clock           func() time.Time
}

type binding370 struct {
	direct   func(*options370) (any, error)
	register func(modular.Application, *options370) error
	name     string
	issue    func(any, string) (*TokenPair, error)
	verify   func(any, jwtpolicy.Purpose, string) (jwtpolicy.VerifiedFirstParty, error)
}

// Explicit wiring RED until there is a separately reviewed production API.
// No package-global switch and no fallback to GenerateToken.
func optIn370() binding370 { return binding370{} }

func TestIssuerOptIn370StrictContract(t *testing.T) {
	for _, entry := range []string{"direct", "registered", "observable"} {
		t.Run(entry, func(t *testing.T) {
			b := optIn370()
			if entry == "direct" && b.direct == nil {
				t.Fatal("missing production first-party profile constructor adapter")
			}
			if entry != "direct" && (b.register == nil || b.name == "" || b.name == ServiceName) {
				t.Fatal("missing separate registered first-party profile adapter")
			}
			if b.issue == nil || b.verify == nil {
				t.Fatal("missing production first-party issue and verification adapters")
			}
			for _, tc := range []struct {
				name string
				skew time.Duration
			}{
				{"zero-default", 0}, {"explicit-skew", 2 * time.Second},
			} {
				t.Run(tc.name, func(t *testing.T) {
					synctest.Test(t, func(t *testing.T) { exercise370(t, b, entry, tc.skew) })
				})
			}
			for _, axis := range []string{"issuer", "access-audience", "refresh-audience"} {
				t.Run(axis, func(t *testing.T) {
					synctest.Test(t, func(t *testing.T) { compareProfiles370(t, b, entry, axis) })
				})
			}
			if entry != "direct" {
				t.Run("two-apps", func(t *testing.T) {
					synctest.Test(t, func(t *testing.T) { independentApps370(t, b, entry) })
				})
			}
			for _, tc := range []struct {
				name   string
				change func(*options370)
			}{
				{"short-key", func(o *options370) { o.key = o.key[:31] }},
				{"blank-issuer", func(o *options370) { o.access.Issuer = " "; o.refresh.Issuer = " " }},
				{"missing-access-issuer", func(o *options370) { o.access.Issuer = "" }},
				{"missing-refresh-issuer", func(o *options370) { o.refresh.Issuer = "" }},
				{"missing-store", func(o *options370) { o.users = nil }},
				{"access-purpose", func(o *options370) { o.access.Purpose = jwtpolicy.Refresh }},
				{"refresh-purpose", func(o *options370) { o.refresh.Purpose = jwtpolicy.Access }},
				{"missing-access-audience", func(o *options370) { o.access.Audience = "" }},
				{"missing-refresh-audience", func(o *options370) { o.refresh.Audience = "" }},
				{"same-audience", func(o *options370) { o.refresh.Audience = o.access.Audience }},
				{"missing-clock", func(o *options370) { o.clock = nil }},
				{"zero-ttl", func(o *options370) { o.access.MaxLifetime = 0 }},
				{"fractional-ttl", func(o *options370) { o.refresh.MaxLifetime += time.Nanosecond }},
				{"negative-skew", func(o *options370) { o.access.Leeway = -time.Second }},
				{"skew-over-ttl", func(o *options370) { o.access.Leeway = o.access.MaxLifetime + time.Second }},
				{"skew-over-cap", func(o *options370) { o.refresh.Leeway = 5*time.Minute + time.Second }},
			} {
				t.Run(tc.name, func(t *testing.T) {
					synctest.Test(t, func(t *testing.T) { rejectOptions370(t, b, entry, tc.change) })
				})
			}
		})
	}
}

// The valid zero-default exercise and every refusal start here, including
// the active identity and trusted clock. Only the explicit option changes.
func fixture370(t *testing.T) (*options370, *atomic.Value) {
	t.Helper()
	users := NewSnapshotMemoryUserStore()
	require.NoError(t, users.CreateUser(t.Context(), &User{ID: subject370, Email: "fixture@example.invalid", Active: true}))
	var clock atomic.Value
	clock.Store(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	p := policies370()
	return &options370{key: dedicatedKey370(), users: users, access: p[0], refresh: p[1], clock: func() time.Time { return clock.Load().(time.Time) }}, &clock
}

func rejectOptions370(t *testing.T, b binding370, entry string, change func(*options370)) {
	t.Helper()
	options, _ := fixture370(t)
	// Keep the legacy named store valid even when the required explicit
	// profile binding is absent. It cannot silently become the profile store.
	_, app, events := app370(t, entry, options.users)
	change(options)
	if app == nil {
		owner, err := b.direct(options)
		require.ErrorIs(t, err, jwtpolicy.ErrInvalidPolicy)
		require.Nil(t, owner)
		return
	}
	err := b.register(app, options)
	if err == nil {
		err = app.Init()
		defer func() { require.NoError(t, app.Stop()) }()
	}
	require.ErrorIs(t, err, jwtpolicy.ErrInvalidPolicy)
	var published any
	require.ErrorIs(t, app.GetService(b.name, &published), modular.ErrServiceNotFound)
	if events != nil {
		synctest.Wait()
		require.Zero(t, len(events.snapshot()))
	}
}

type active370 struct {
	owner    any
	app      modular.Application
	legacy   *Service
	observer *testObserver
}

func (a active370) stop(t *testing.T) {
	t.Helper()
	if a.app != nil {
		require.NoError(t, a.app.Stop())
	}
}

func (a active370) checkEvents(t *testing.T, count int) {
	t.Helper()
	synctest.Wait()
	if a.legacy != nil {
		require.Zero(t, a.legacy.tokenCounter)
	}
	if a.observer != nil {
		seen := a.observer.snapshot()
		require.Len(t, seen, count)
		for _, event := range seen {
			require.Equal(t, EventTypeTokenGenerated, event.Type())
		}
	}
}

func activate370(t *testing.T, b binding370, entry string, options *options370) active370 {
	t.Helper()
	users := options.users
	_, app, observer := app370(t, entry, users)
	var owner any
	var legacy *Service
	returned := false
	if app == nil {
		var err error
		owner, err = b.direct(options)
		require.NoError(t, err)
	} else {
		require.NoError(t, b.register(app, options))
		var early any
		require.ErrorIs(t, app.GetService(b.name, &early), modular.ErrServiceNotFound)
		defer func() {
			if !returned {
				require.NoError(t, app.Stop())
			}
		}()
		require.NoError(t, app.Init())
		legacy = final370(t, app, users)
		require.NoError(t, app.GetService(b.name, &owner))
		var again any
		require.NoError(t, app.GetService(b.name, &again))
		require.True(t, owner != legacy && owner == again)
		require.Zero(t, legacy.tokenCounter)
	}
	require.NotNil(t, owner)
	returned = true
	return active370{owner: owner, app: app, legacy: legacy, observer: observer}
}

// Both legitimate profiles issue their own pairs. For comparison only,
// isolate one trusted setting with identical synthetic key material, store,
// clock and purposes. Neither verification adapter edits the issued bytes.
func compareProfiles370(t *testing.T, b binding370, entry, axis string) {
	t.Helper()
	base, _ := fixture370(t)
	issued := base.clock()
	alternate := *base
	alternate.key = dedicatedKey370()
	switch axis {
	case "issuer":
		alternate.access.Issuer, alternate.refresh.Issuer = "fixture-issuer-b", "fixture-issuer-b"
	case "access-audience":
		alternate.access.Audience = "fixture-resource-b"
	case "refresh-audience":
		alternate.refresh.Audience = "fixture-renewal-b"
	default:
		t.Fatal("unknown profile comparison")
	}
	policies := [2][2]jwtpolicy.FirstPartyPolicy{{base.access, base.refresh}, {alternate.access, alternate.refresh}}
	first := activate370(t, b, entry, base)
	defer first.stop(t)
	second := activate370(t, b, entry, &alternate)
	defer second.stop(t)
	services := [2]active370{first, second}
	first.checkEvents(t, 0)
	second.checkEvents(t, 0)
	for i, source := range services {
		pair, err := b.issue(source.owner, subject370)
		require.NoError(t, err)
		require.True(t, pair != nil && pair.AccessToken != "" && pair.RefreshToken != "")
		for j, compact := range []string{pair.AccessToken, pair.RefreshToken} {
			p := policies[i][j]
			issuedClaims, err := jwtpolicy.VerifyFirstPartyHS256(compact, dedicatedKey370(), p, issued)
			require.NoError(t, err)
			claims370(t, issuedClaims, p, issued)
			own, err := b.verify(source.owner, p.Purpose, compact)
			require.NoError(t, err)
			claims370(t, own, p, issued)
			peer, err := b.verify(services[1-i].owner, p.Purpose, compact)
			// The companion token with an unchanged audience still verifies.
			if axis == "issuer" || (axis == "access-audience" && j == 0) || (axis == "refresh-audience" && j == 1) {
				require.ErrorIs(t, err, jwtpolicy.ErrInvalidToken)
				require.True(t, peer.Claims == nil && peer.IssuedAt.IsZero() && peer.ExpiresAt.IsZero() && peer.Purpose == "")
			} else {
				require.NoError(t, err)
				claims370(t, peer, policies[1-i][j], issued)
			}
		}
		first.checkEvents(t, 1)
		second.checkEvents(t, i)
	}
}

type observedStore370 struct {
	UserStore
	reads, matches atomic.Int64
}

func (s *observedStore370) GetUser(ctx context.Context, id string) (*User, error) {
	s.reads.Add(1)
	user, err := s.UserStore.GetUser(ctx, id)
	if err == nil && id == subject370 && user != nil && user.ID == id {
		s.matches.Add(1)
	}
	return user, err
}

func (s *observedStore370) GetUserByEmail(ctx context.Context, email string) (*User, error) {
	s.reads.Add(1)
	return s.UserStore.GetUserByEmail(ctx, email)
}

// Both apps stay initialized for the entire exercise. A successful pair
// alone cannot establish which store was read since both have the same ID.
func independentApps370(t *testing.T, b binding370, entry string) {
	t.Helper()
	var stores [2]*observedStore370
	var apps [2]active370
	for i := range apps {
		o, _ := fixture370(t)
		stores[i] = &observedStore370{UserStore: o.users}
		o.users = stores[i]
		apps[i] = activate370(t, b, entry, o)
		defer apps[i].stop(t)
	}
	require.True(t, apps[0].owner != apps[1].owner && apps[0].legacy != apps[1].legacy)
	if entry == "observable" {
		require.True(t, apps[0].observer != nil && apps[1].observer != nil && apps[0].observer != apps[1].observer)
	}
	apps[0].checkEvents(t, 0)
	apps[1].checkEvents(t, 0)
	var events [2]int
	for _, i := range []int{0, 1, 0} {
		before, peer := stores[i].matches.Load(), stores[1-i].reads.Load()
		pair, err := b.issue(apps[i].owner, subject370)
		require.NoError(t, err)
		require.True(t, pair != nil && pair.AccessToken != "" && pair.RefreshToken != "")
		events[i]++
		for j, app := range apps {
			app.checkEvents(t, events[j])
			require.True(t, final370(t, app.app, stores[j]) == app.legacy)
			var actual any
			require.NoError(t, app.app.GetService(b.name, &actual))
			require.True(t, actual == app.owner)
		}
		require.Greater(t, stores[i].matches.Load(), before)
		require.Equal(t, peer, stores[1-i].reads.Load())
	}
}

func exercise370(t *testing.T, b binding370, entry string, skew time.Duration) {
	t.Helper()
	options, clock := fixture370(t)
	users := options.users
	policies := policies370()
	issued := options.clock()
	options.access.Leeway, options.refresh.Leeway = skew, skew
	active := activate370(t, b, entry, options)
	defer active.stop(t)
	// Inputs remain caller-owned after construction. Only the selected clock
	// advances. Changing the caller's original values must not change policy.
	clear(options.key)
	options.access, options.refresh = options.refresh, options.access
	options.clock = func() time.Time { return time.Time{} }
	active.checkEvents(t, 0)
	pair, err := b.issue(active.owner, subject370)
	require.NoError(t, err)
	require.True(t, pair != nil && pair.AccessToken != "" && pair.RefreshToken != "" && pair.AccessToken != pair.RefreshToken)
	require.Equal(t, int64(policies[0].MaxLifetime/time.Second), pair.ExpiresIn)
	require.True(t, issued.Add(policies[0].MaxLifetime).Equal(pair.ExpiresAt))
	active.checkEvents(t, 1)
	for i, compact := range []string{pair.AccessToken, pair.RefreshToken} {
		p, other := policies[i], policies[1-i]
		checkPolicy370(t, compact, p, other, issued)
		verify := func(at time.Time, purpose jwtpolicy.Purpose, want error) {
			t.Helper()
			clock.Store(at)
			got, err := b.verify(active.owner, purpose, compact)
			if want != nil {
				require.ErrorIs(t, err, want)
				require.True(t, got.Claims == nil && got.IssuedAt.IsZero() && got.ExpiresAt.IsZero() && got.Purpose == "")
				return
			}
			require.NoError(t, err)
			claims370(t, got, p, issued)
		}
		verify(issued, p.Purpose, nil)
		verify(issued.Add(-skew), p.Purpose, nil)
		verify(issued.Add(-skew-time.Second), p.Purpose, jwtpolicy.ErrNotYetValid)
		end := issued.Add(p.MaxLifetime + skew)
		verify(end.Add(-time.Nanosecond), p.Purpose, nil)
		verify(end, p.Purpose, jwtpolicy.ErrExpired)
		// Different audiences are checked by the library before purpose.
		verify(issued, other.Purpose, jwtpolicy.ErrInvalidToken)
	}
	if active.legacy != nil {
		require.True(t, final370(t, active.app, users) == active.legacy)
	}
	active.checkEvents(t, 1)
}
