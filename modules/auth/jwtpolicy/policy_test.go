package jwtpolicy_test

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/GoCodeAlone/modular/modules/auth/jwtpolicy"
	"github.com/golang-jwt/jwt/v5"
)

var fixtureKey = []byte("synthetic-first-party-jwt-policy-key")
var fixtureNow = time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)

func policy() jwtpolicy.FirstPartyPolicy {
	return jwtpolicy.FirstPartyPolicy{Purpose: jwtpolicy.Access, MaxLifetime: time.Hour, Issuer: "test-issuer", Audience: "test-audience"}
}
func claims() jwt.MapClaims {
	return jwt.MapClaims{"type": "access", "iat": fixtureNow.Add(-time.Minute).Unix(), "exp": fixtureNow.Add(time.Minute).Unix(), "iss": "test-issuer", "aud": "test-audience"}
}
func sign(t *testing.T, method jwt.SigningMethod, c jwt.MapClaims, key []byte) string {
	t.Helper()
	tok, err := jwt.NewWithClaims(method, c).SignedString(key)
	if err != nil {
		t.Fatal(err)
	}
	return tok
}
func ownRaw(t *testing.T, payload string) string {
	t.Helper()
	h := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"HS256","typ":"JWT"}`))
	p := base64.RawURLEncoding.EncodeToString([]byte(payload))
	data := h + "." + p
	sig, err := jwt.SigningMethodHS256.Sign(data, fixtureKey)
	if err != nil {
		t.Fatal(err)
	}
	return data + "." + base64.RawURLEncoding.EncodeToString(sig)
}

func TestVerifyFirstPartyProfile(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(jwt.MapClaims)
		alter  func(*jwtpolicy.FirstPartyPolicy)
		method jwt.SigningMethod
		key    []byte
		want   error
	}{
		{name: "valid"},
		{name: "refresh-valid", change: func(c jwt.MapClaims) { c["type"] = "refresh" }, alter: func(p *jwtpolicy.FirstPartyPolicy) { p.Purpose = jwtpolicy.Refresh }},
		{name: "bad-key", key: []byte("another-synthetic-key"), want: jwtpolicy.ErrInvalidToken},
		{name: "wrong-algorithm", method: jwt.SigningMethodHS384, want: jwtpolicy.ErrInvalidToken},
		{name: "wrong-purpose", change: func(c jwt.MapClaims) { c["type"] = "refresh" }, want: jwtpolicy.ErrPurpose},
		{name: "missing-purpose", change: func(c jwt.MapClaims) { delete(c, "type") }, want: jwtpolicy.ErrPurpose},
		{name: "wrong-issuer", change: func(c jwt.MapClaims) { c["iss"] = "other" }, want: jwtpolicy.ErrInvalidToken},
		{name: "wrong-audience", change: func(c jwt.MapClaims) { c["aud"] = "other" }, want: jwtpolicy.ErrInvalidToken},
		{name: "optional-issuer-audience", change: func(c jwt.MapClaims) { delete(c, "aud"); delete(c, "iss") }, alter: func(p *jwtpolicy.FirstPartyPolicy) { p.Issuer = ""; p.Audience = "" }},
		{name: "missing-exp", change: func(c jwt.MapClaims) { delete(c, "exp") }, want: jwtpolicy.ErrMalformed},
		{name: "zero-exp", change: func(c jwt.MapClaims) { c["exp"] = 0 }, want: jwtpolicy.ErrMalformed},
		{name: "null-exp", change: func(c jwt.MapClaims) { c["exp"] = nil }, want: jwtpolicy.ErrMalformed},
		{name: "string-exp", change: func(c jwt.MapClaims) { c["exp"] = "1798200000" }, want: jwtpolicy.ErrMalformed},
		{name: "missing-iat", change: func(c jwt.MapClaims) { delete(c, "iat") }, want: jwtpolicy.ErrMalformed},
		{name: "zero-iat", change: func(c jwt.MapClaims) { c["iat"] = 0 }, want: jwtpolicy.ErrMalformed},
		{name: "object-iat", change: func(c jwt.MapClaims) { c["iat"] = map[string]any{"value": 1} }, want: jwtpolicy.ErrMalformed},
		{name: "bool-iat", change: func(c jwt.MapClaims) { c["iat"] = true }, want: jwtpolicy.ErrMalformed},
		{name: "fractional-iat", change: func(c jwt.MapClaims) { c["iat"] = json.Number("1798200000.5") }, want: jwtpolicy.ErrMalformed},
		{name: "exponent-iat", change: func(c jwt.MapClaims) { c["iat"] = json.Number("1798200000e0") }, want: jwtpolicy.ErrMalformed},
		{name: "large-negative-iat", change: func(c jwt.MapClaims) { c["iat"] = json.Number("-9223372036854775809") }, want: jwtpolicy.ErrMalformed},
		{name: "large-positive-iat", change: func(c jwt.MapClaims) { c["iat"] = json.Number("9223372036854775808") }, want: jwtpolicy.ErrMalformed},
		{name: "beyond-civil-range-exp", change: func(c jwt.MapClaims) { c["exp"] = json.Number("253402300800") }, want: jwtpolicy.ErrMalformed},
		{name: "negative-iat", change: func(c jwt.MapClaims) { c["iat"] = -1 }, want: jwtpolicy.ErrMalformed},
		{name: "expired", change: func(c jwt.MapClaims) { c["iat"] = fixtureNow.Add(-time.Minute).Unix(); c["exp"] = fixtureNow.Unix() }, want: jwtpolicy.ErrExpired},
		{name: "future-iat", change: func(c jwt.MapClaims) { c["iat"] = fixtureNow.Add(time.Second).Unix() }, want: jwtpolicy.ErrNotYetValid},
		{name: "future-nbf", change: func(c jwt.MapClaims) { c["nbf"] = fixtureNow.Add(time.Second).Unix() }, want: jwtpolicy.ErrNotYetValid},
		{name: "null-nbf", change: func(c jwt.MapClaims) { c["nbf"] = nil }, want: jwtpolicy.ErrMalformed},
		{name: "too-long", change: func(c jwt.MapClaims) { c["exp"] = fixtureNow.Add(time.Hour).Unix() }, want: jwtpolicy.ErrLifetime},
		{name: "nonpositive-lifetime", change: func(c jwt.MapClaims) { c["iat"] = fixtureNow.Unix(); c["exp"] = fixtureNow.Unix() }, alter: func(p *jwtpolicy.FirstPartyPolicy) { p.Leeway = time.Second }, want: jwtpolicy.ErrLifetime},
		{name: "nbf-at-expiry", change: func(c jwt.MapClaims) { c["nbf"] = c["exp"] }, alter: func(p *jwtpolicy.FirstPartyPolicy) { p.Leeway = 2 * time.Minute }, want: jwtpolicy.ErrLifetime},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := claims()
			p := policy()
			if tc.change != nil {
				tc.change(c)
			}
			if tc.alter != nil {
				tc.alter(&p)
			}
			method := tc.method
			if method == nil {
				method = jwt.SigningMethodHS256
			}
			key := tc.key
			if key == nil {
				key = fixtureKey
			}
			v, err := jwtpolicy.VerifyFirstPartyHS256(sign(t, method, c, key), fixtureKey, p, fixtureNow)
			if !errors.Is(err, tc.want) {
				t.Fatalf("got %v want %v", err, tc.want)
			}
			if err != nil {
				if v.Claims != nil {
					t.Fatal("refusal exposes claims")
				}
				return
			}
			if v.Purpose != p.Purpose || v.Claims == nil {
				t.Fatal("missing verified purpose or claims")
			}
			if _, ok := v.Claims["iat"].(json.Number); !ok {
				t.Fatal("original numeric type lost")
			}
			if !v.ExpiresAt.After(v.IssuedAt) {
				t.Fatal("invalid lifetime")
			}
		})
	}
}

func TestMalformedAndDuplicateRawClaims(t *testing.T) {
	raw := fmt.Sprintf(`"type":"access","iat":%d,"exp":%d,"iss":"test-issuer","aud":"test-audience"`, fixtureNow.Add(-time.Minute).Unix(), fixtureNow.Add(time.Minute).Unix())
	for _, payload := range []string{`{` + raw + `,"type":"access"}`, `{` + raw + `,"exp":0}`, `{` + raw + `,"\u0065xp":1}`, `{` + raw + `,"type":"refresh"}`, `{` + raw + `,"iat":NaN}`, `{` + raw + `,"x":1,"x":2}`, `{` + raw + `,"x":"` + string([]byte{0xff}) + `"}`, `{` + raw + `,"nbf":1e999999}`, `{` + raw + `} {}`, `[]`, `{` + raw + `,"x":"` + strings.Repeat("x", 17000) + `"}`} {
		tok := ownRaw(t, payload)
		v, err := jwtpolicy.VerifyFirstPartyHS256(tok, fixtureKey, policy(), fixtureNow)
		if !errors.Is(err, jwtpolicy.ErrMalformed) || v.Claims != nil {
			t.Fatalf("malformed raw claims accepted or exposed: %v", err)
		}
	}
}

func TestLifetimeBoundaryGrid(t *testing.T) {
	for skew := 0; skew <= 2; skew++ {
		for i := -3; i <= 3; i++ {
			for e := -3; e <= 5; e++ {
				p := policy()
				p.Leeway = time.Duration(skew) * time.Second
				p.MaxLifetime = 4 * time.Second
				c := claims()
				c["iat"] = fixtureNow.Add(time.Duration(i) * time.Second).Unix()
				c["exp"] = fixtureNow.Add(time.Duration(e) * time.Second).Unix()
				v, err := jwtpolicy.VerifyFirstPartyHS256(sign(t, jwt.SigningMethodHS256, c, fixtureKey), fixtureKey, p, fixtureNow)
				want := e+skew > 0 && i <= skew && e > i && e-i <= 4
				if (err == nil) != want || (!want && v.Claims != nil) {
					t.Fatalf("skew=%d iat=%d exp=%d want=%t err=%v", skew, i, e, want, err)
				}
			}
		}
	}
}

func TestPolicyInvalidAndCivilBoundary(t *testing.T) {
	for _, p := range []jwtpolicy.FirstPartyPolicy{{}, {Purpose: "unknown", MaxLifetime: time.Hour}, {Purpose: jwtpolicy.Access, MaxLifetime: time.Hour, Leeway: -1}, {Purpose: jwtpolicy.Access, MaxLifetime: time.Second, Leeway: 2 * time.Second}} {
		if _, err := jwtpolicy.VerifyFirstPartyHS256("", fixtureKey, p, fixtureNow); !errors.Is(err, jwtpolicy.ErrInvalidPolicy) {
			t.Fatalf("bad policy: %v", err)
		}
	}
	if _, err := jwtpolicy.VerifyFirstPartyHS256("", nil, policy(), fixtureNow); !errors.Is(err, jwtpolicy.ErrInvalidPolicy) {
		t.Fatalf("empty key: %v", err)
	}
	if _, err := jwtpolicy.VerifyFirstPartyHS256("", fixtureKey, policy(), time.Time{}); !errors.Is(err, jwtpolicy.ErrInvalidPolicy) {
		t.Fatalf("invalid clock: %v", err)
	}
	now := time.Unix(253402300750, 0).UTC()
	c := claims()
	c["iat"] = now.Add(-time.Second).Unix()
	c["exp"] = int64(253402300799)
	v, err := jwtpolicy.VerifyFirstPartyHS256(sign(t, jwt.SigningMethodHS256, c, fixtureKey), fixtureKey, policy(), now)
	if err != nil || v.ExpiresAt.Unix() != 253402300799 {
		t.Fatalf("valid civil max: %v", err)
	}
}

func TestFirstPartyAbsoluteSkewBound(t *testing.T) {
	p := policy()
	p.Leeway = 5*time.Minute + time.Nanosecond
	if _, err := jwtpolicy.VerifyFirstPartyHS256(sign(t, jwt.SigningMethodHS256, claims(), fixtureKey), fixtureKey, p, fixtureNow); !errors.Is(err, jwtpolicy.ErrInvalidPolicy) {
		t.Fatalf("beyond absolute skew bound: %v", err)
	}
}

func TestFirstPartyMaximumSkewBoundaries(t *testing.T) {
	p := policy()
	p.Leeway = 5 * time.Minute
	for _, tc := range []struct {
		name                      string
		issueOffset, expiryOffset time.Duration
		want                      error
	}{
		{"expiry-exact-bound", -6 * time.Minute, -5 * time.Minute, jwtpolicy.ErrExpired},
		{"expiry-inside-bound", -6 * time.Minute, -5*time.Minute + time.Second, nil},
		{"expiry-beyond-bound", -6 * time.Minute, -5*time.Minute - time.Second, jwtpolicy.ErrExpired},
		{"issued-exact-bound", 5 * time.Minute, 6 * time.Minute, nil},
		{"issued-inside-bound", 5*time.Minute - time.Second, 6 * time.Minute, nil},
		{"issued-beyond-bound", 5*time.Minute + time.Second, 6 * time.Minute, jwtpolicy.ErrNotYetValid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := claims()
			c["iat"] = fixtureNow.Add(tc.issueOffset).Unix()
			c["exp"] = fixtureNow.Add(tc.expiryOffset).Unix()
			v, err := jwtpolicy.VerifyFirstPartyHS256(sign(t, jwt.SigningMethodHS256, c, fixtureKey), fixtureKey, p, fixtureNow)
			if !errors.Is(err, tc.want) || ((tc.want != nil) && (v.Claims != nil)) {
				t.Fatalf("maximum skew boundary: got %v want %v", err, tc.want)
			}
		})
	}
}
