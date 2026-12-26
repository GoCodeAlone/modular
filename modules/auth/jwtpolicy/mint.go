package jwtpolicy

import (
	"errors"
	"strings"
)

// ErrReservedClaim denotes a custom claim name reserved to the first-party issuer.
var ErrReservedClaim = errors.New("custom claim is reserved to the first-party issuer")

// CopyFirstPartyCustomClaims returns a shallow copy of the custom claim map,
// or no map and ErrReservedClaim if a registered JWT name or first-party
// issuer-owned name (including a case-folded equivalent) is present. Presence
// is rejected even when the value is nil or the issuer does not emit that
// particular claim. A nil map is allowed. Nested values are not copied;
// callers must not mutate the input or its values concurrently with issuance.
// Ordinary authorization attributes remain trusted caller inputs. This guard
// does not validate their values, choose a token lifetime or verify signatures.
func CopyFirstPartyCustomClaims(custom map[string]any) (map[string]any, error) {
	if custom == nil {
		return nil, nil
	}
	copied := make(map[string]any, len(custom))
	for name, value := range custom {
		if firstPartyReservedClaim(name) {
			return nil, ErrReservedClaim
		}
		copied[name] = value
	}
	return copied, nil
}

func firstPartyReservedClaim(name string) bool {
	// Reserve all RFC 7519 registered names and this issuer's local identity,
	// purpose and uniqueness claims even when they are absent from a token.
	for _, reserved := range [...]string{"iss", "sub", "aud", "exp", "nbf", "iat", "jti", "type", "user_id", "counter"} {
		if strings.EqualFold(name, reserved) {
			return true
		}
	}
	return false
}
