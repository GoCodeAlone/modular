package auth

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/GoCodeAlone/modular/modules/auth/jwtpolicy"
	"github.com/golang-jwt/jwt/v5"
)

// ErrFirstPartySubject deliberately hides lookup and eligibility details.
var ErrFirstPartySubject = errors.New("first-party subject unavailable")

// ErrFirstPartyIssue indicates that a complete, verifiable pair could not be issued.
var ErrFirstPartyIssue = errors.New("first-party token issuance failed")

// FirstPartyIssuerOptions binds a dedicated high-entropy HS256 key, explicit
// policies, a snapshot store and a trusted concurrency-safe clock. MaxLifetime
// sets both the issued duration and the verification ceiling for each purpose.
type FirstPartyIssuerOptions struct {
	Key             []byte
	Access, Refresh jwtpolicy.FirstPartyPolicy
	Users           *MemoryUserStore
	Clock           func() time.Time
}

// FirstPartyIssuer issues and verifies a single local issuer's token pairs.
// It is independent of Service and has no legacy fallback.
type FirstPartyIssuer struct {
	key             []byte
	access, refresh jwtpolicy.FirstPartyPolicy
	lookup          func(context.Context, string) (*User, error)
	clock           func() time.Time
}

// FirstPartyClaims contains verified values only. The caller remains
// responsible for current identity, revocation, scope and authorization.
type FirstPartyClaims struct {
	Subject             string
	Purpose             jwtpolicy.Purpose
	IssuedAt, ExpiresAt time.Time
}

func validFirstPartyName(s string) bool {
	return utf8.ValidString(s) && strings.TrimSpace(s) != ""
}

func validFirstPartyPolicy(p jwtpolicy.FirstPartyPolicy, purpose jwtpolicy.Purpose, limit time.Duration) bool {
	return p.Purpose == purpose && validFirstPartyName(p.Audience) &&
		p.MaxLifetime > 0 && p.MaxLifetime <= limit && p.MaxLifetime%time.Second == 0 &&
		p.Leeway >= 0 && p.Leeway <= min(5*time.Minute, p.MaxLifetime)
}

// NewFirstPartyIssuer copies the key and policies. Do not mutate the inputs
// during construction. The caller must ensure key separation and entropy.
func NewFirstPartyIssuer(o FirstPartyIssuerOptions) (*FirstPartyIssuer, error) {
	if len(o.Key) < 32 || o.Users == nil || !o.Users.snapshots || o.Clock == nil ||
		!validFirstPartyName(o.Access.Issuer) || o.Access.Issuer != o.Refresh.Issuer ||
		o.Access.Audience == o.Refresh.Audience ||
		!validFirstPartyPolicy(o.Access, jwtpolicy.Access, 24*time.Hour) ||
		!validFirstPartyPolicy(o.Refresh, jwtpolicy.Refresh, 7*24*time.Hour) {
		return nil, jwtpolicy.ErrInvalidPolicy
	}
	return &FirstPartyIssuer{
		key: bytes.Clone(o.Key), access: o.Access, refresh: o.Refresh,
		lookup: o.Users.GetUser, clock: o.Clock,
	}, nil
}

// IssuePair checks eligibility at one snapshot lookup. The caller must have
// authenticated the exact subject before requesting a pair.
func (i *FirstPartyIssuer) IssuePair(ctx context.Context, id string) (*TokenPair, error) {
	if i == nil || i.lookup == nil {
		return nil, jwtpolicy.ErrInvalidPolicy
	}
	if ctx == nil || !validFirstPartyName(id) {
		return nil, ErrFirstPartySubject
	}
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("issue pair: %w", err)
	}
	user, lookupErr := i.lookup(ctx, id)
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("issue pair: %w", err)
	}
	if lookupErr != nil || user == nil || !user.Active || user.ID != id {
		return nil, ErrFirstPartySubject
	}

	now := i.clock().UTC()
	const lastSecond = 253402300799 // 9999-12-31T23:59:59Z
	issued := now.Unix()
	accessTTL := int64(i.access.MaxLifetime / time.Second)
	refreshTTL := int64(i.refresh.MaxLifetime / time.Second)
	if now.Year() < 1970 || now.Year() > 9999 || issued <= 0 || max(accessTTL, refreshTTL) > lastSecond-issued {
		return nil, jwtpolicy.ErrInvalidPolicy
	}
	access, err := i.sign(id, i.access, now, issued+accessTTL)
	if err != nil {
		return nil, err
	}
	refresh, err := i.sign(id, i.refresh, now, issued+refreshTTL)
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("issue pair: %w", err)
	}
	return &TokenPair{
		AccessToken: access, RefreshToken: refresh, TokenType: "Bearer",
		ExpiresIn: accessTTL, ExpiresAt: time.Unix(issued+accessTTL, 0).UTC(),
	}, nil
}

func (i *FirstPartyIssuer) sign(id string, p jwtpolicy.FirstPartyPolicy, now time.Time, expires int64) (string, error) {
	token := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{
		"iss": p.Issuer, "aud": []string{p.Audience}, "sub": id, "user_id": id,
		"type": p.Purpose, "iat": now.Unix(), "exp": expires,
	})
	compact, err := token.SignedString(i.key)
	if err != nil {
		return "", ErrFirstPartyIssue
	}
	claims, err := i.verify(p, compact, now)
	if err != nil || claims.Subject != id {
		return "", ErrFirstPartyIssue
	}
	return compact, nil
}

// Verify uses the independently selected purpose and never looks up a user.
func (i *FirstPartyIssuer) Verify(purpose jwtpolicy.Purpose, compact string) (FirstPartyClaims, error) {
	if i == nil || i.clock == nil {
		return FirstPartyClaims{}, fmt.Errorf("verify token: %w", jwtpolicy.ErrInvalidPolicy)
	}
	switch purpose {
	case jwtpolicy.Access:
		return i.verify(i.access, compact, i.clock())
	case jwtpolicy.Refresh:
		return i.verify(i.refresh, compact, i.clock())
	default:
		return FirstPartyClaims{}, fmt.Errorf("verify token: %w", jwtpolicy.ErrInvalidPolicy)
	}
}

func (i *FirstPartyIssuer) verify(p jwtpolicy.FirstPartyPolicy, compact string, now time.Time) (FirstPartyClaims, error) {
	v, err := jwtpolicy.VerifyFirstPartyHS256(compact, i.key, p, now)
	if err != nil {
		return FirstPartyClaims{}, fmt.Errorf("verify token: %w", err)
	}
	// JWT audience membership alone also accepts scalars and extra entries.
	aud, _ := v.Claims["aud"].([]any)
	sub, _ := v.Claims["sub"].(string)
	if len(aud) != 1 || aud[0] != p.Audience || v.Claims["iss"] != p.Issuer ||
		!validFirstPartyName(sub) || v.Claims["user_id"] != sub {
		return FirstPartyClaims{}, fmt.Errorf("verify token: %w", jwtpolicy.ErrInvalidToken)
	}
	return FirstPartyClaims{Subject: sub, Purpose: v.Purpose, IssuedAt: v.IssuedAt, ExpiresAt: v.ExpiresAt}, nil
}
