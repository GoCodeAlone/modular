// Package jwtpolicy provides an opt-in lifetime and purpose contract for new
// first-party HS256 tokens. Existing auth services do not opt in automatically.
package jwtpolicy

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/golang-jwt/jwt/v5"
)

// Purpose is the expected first-party token purpose, not a claim selected by
// the caller's token.
type Purpose string

const (
	Access  Purpose = "access"
	Refresh Purpose = "refresh"
)

// FirstPartyPolicy supplies the local issuer's explicit lifetime and purpose.
// Empty Issuer or Audience does not impose that claim; configured values match
// through the JWT verifier. Leeway is nonnegative and no greater than either
// five minutes or MaxLifetime. This is not an external identity or machine-token policy.
type FirstPartyPolicy struct {
	Purpose     Purpose
	MaxLifetime time.Duration
	Leeway      time.Duration
	Issuer      string
	Audience    string
}

// VerifiedFirstParty contains only successfully verified claims. The caller is
// still responsible for identity, scope, revocation and resource authorization.
type VerifiedFirstParty struct {
	Claims    jwt.MapClaims
	IssuedAt  time.Time
	ExpiresAt time.Time
	Purpose   Purpose
}

var (
	ErrInvalidPolicy = errors.New("invalid first-party token policy")
	ErrMalformed     = errors.New("malformed first-party token")
	ErrInvalidToken  = errors.New("invalid first-party token")
	ErrExpired       = errors.New("first-party token expired")
	ErrNotYetValid   = errors.New("first-party token not yet valid")
	ErrPurpose       = errors.New("unexpected first-party token purpose")
	ErrLifetime      = errors.New("invalid first-party token lifetime")
)

const (
	maxCompactBytes = 16 << 10
	maxLeeway       = 5 * time.Minute
	// Last integral UTC second in year 9999, representable for JSON/RFC3339.
	maxUnixSecond = 253402300799
)

type dates struct {
	issued, expires time.Time
	notBefore       time.Time
}

// VerifyFirstPartyHS256 verifies a signed compact token with the caller-selected
// key, expected purpose and clock. This new profile accepts positive integral
// decimal JSON NumericDates (not fractional or exponential notation), bounded
// to UTC year 9999. A bounded structural preflight refuses duplicate top-level
// claim names and unsafe numeric values before the JWT library interprets them;
// no output or authority is derived from that unverified preflight. All claims
// returned are from the signature-verified parser, then checked again against
// this profile. Existing fractional-date or untyped tokens need an explicit
// compatibility decision before a caller adopts this contract.
func VerifyFirstPartyHS256(compact string, key []byte, policy FirstPartyPolicy, now time.Time) (VerifiedFirstParty, error) {
	now = now.UTC()
	if (policy.Purpose != Access && policy.Purpose != Refresh) || policy.MaxLifetime <= 0 || policy.Leeway < 0 || policy.Leeway > policy.MaxLifetime || policy.Leeway > maxLeeway || len(key) == 0 || now.Year() < 1970 || now.Year() > 9999 || now.Unix() <= 0 || now.Unix() > maxUnixSecond {
		return VerifiedFirstParty{}, ErrInvalidPolicy
	}
	unverified, err := preflightClaims(compact)
	if err != nil {
		return VerifiedFirstParty{}, err
	}
	if _, err := claimDates(unverified); err != nil {
		return VerifiedFirstParty{}, err
	}
	opts := []jwt.ParserOption{jwt.WithValidMethods([]string{jwt.SigningMethodHS256.Alg()}), jwt.WithJSONNumber(), jwt.WithExpirationRequired(), jwt.WithIssuedAt(), jwt.WithTimeFunc(func() time.Time { return now }), jwt.WithLeeway(policy.Leeway)}
	if policy.Issuer != "" {
		opts = append(opts, jwt.WithIssuer(policy.Issuer))
	}
	if policy.Audience != "" {
		opts = append(opts, jwt.WithAudience(policy.Audience))
	}
	token, err := jwt.Parse(compact, func(t *jwt.Token) (any, error) {
		if t.Method != jwt.SigningMethodHS256 {
			return nil, ErrInvalidToken
		}
		return key, nil
	}, opts...)
	if err != nil {
		switch {
		case errors.Is(err, jwt.ErrTokenSignatureInvalid):
			return VerifiedFirstParty{}, ErrInvalidToken
		case errors.Is(err, jwt.ErrTokenExpired):
			return VerifiedFirstParty{}, ErrExpired
		case errors.Is(err, jwt.ErrTokenUsedBeforeIssued), errors.Is(err, jwt.ErrTokenNotValidYet):
			return VerifiedFirstParty{}, ErrNotYetValid
		default:
			return VerifiedFirstParty{}, ErrInvalidToken
		}
	}
	if token == nil || !token.Valid {
		return VerifiedFirstParty{}, ErrInvalidToken
	}
	signed, ok := token.Claims.(jwt.MapClaims)
	if !ok {
		return VerifiedFirstParty{}, ErrMalformed
	}
	d, err := claimDates(signed)
	if err != nil {
		return VerifiedFirstParty{}, err
	}
	purpose, ok := signed["type"].(string)
	if !ok || Purpose(purpose) != policy.Purpose {
		return VerifiedFirstParty{}, ErrPurpose
	}
	if !d.expires.After(d.issued) || d.expires.After(d.issued.Add(policy.MaxLifetime)) || (!d.notBefore.IsZero() && !d.notBefore.Before(d.expires)) {
		return VerifiedFirstParty{}, ErrLifetime
	}
	if !now.Before(d.expires.Add(policy.Leeway)) {
		return VerifiedFirstParty{}, ErrExpired
	}
	if d.issued.After(now.Add(policy.Leeway)) || (!d.notBefore.IsZero() && d.notBefore.After(now.Add(policy.Leeway))) {
		return VerifiedFirstParty{}, ErrNotYetValid
	}
	return VerifiedFirstParty{Claims: signed, IssuedAt: d.issued, ExpiresAt: d.expires, Purpose: policy.Purpose}, nil
}

func preflightClaims(compact string) (map[string]any, error) {
	if len(compact) == 0 || len(compact) > maxCompactBytes {
		return nil, ErrMalformed
	}
	parts := strings.SplitN(compact, ".", 4)
	if len(parts) != 3 || parts[0] == "" || parts[1] == "" || parts[2] == "" {
		return nil, ErrMalformed
	}
	payload, err := base64.RawURLEncoding.Strict().DecodeString(parts[1])
	if err != nil || !utf8.Valid(payload) {
		return nil, ErrMalformed
	}
	dec := json.NewDecoder(bytes.NewReader(payload))
	dec.UseNumber()
	tok, err := dec.Token()
	if err != nil || tok != json.Delim('{') {
		return nil, ErrMalformed
	}
	claims := map[string]any{}
	for dec.More() {
		nameToken, err := dec.Token()
		if err != nil {
			return nil, ErrMalformed
		}
		name, ok := nameToken.(string)
		if !ok {
			return nil, ErrMalformed
		}
		if _, exists := claims[name]; exists {
			return nil, ErrMalformed
		}
		var value any
		if err := dec.Decode(&value); err != nil {
			return nil, ErrMalformed
		}
		claims[name] = value
	}
	tok, err = dec.Token()
	if err != nil || tok != json.Delim('}') {
		return nil, ErrMalformed
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, ErrMalformed
	}
	return claims, nil
}

func claimDates(claims map[string]any) (dates, error) {
	issued, err := numericDate(claims["iat"])
	if err != nil {
		return dates{}, err
	}
	expires, err := numericDate(claims["exp"])
	if err != nil {
		return dates{}, err
	}
	d := dates{issued: issued, expires: expires}
	if value, exists := claims["nbf"]; exists {
		d.notBefore, err = numericDate(value)
		if err != nil {
			return dates{}, err
		}
	}
	return d, nil
}

func numericDate(value any) (time.Time, error) {
	n, ok := value.(json.Number)
	if !ok {
		return time.Time{}, ErrMalformed
	}
	second, err := n.Int64()
	if err != nil || second <= 0 || second > maxUnixSecond {
		return time.Time{}, ErrMalformed
	}
	return time.Unix(second, 0).UTC(), nil
}
