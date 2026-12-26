package jwtpolicy_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/GoCodeAlone/modular/modules/auth/jwtpolicy"
)

func TestCopyFirstPartyCustomClaimsReserved(t *testing.T) {
	// Independently enumerate both issuer-owned and registered names, including
	// names the legacy issuer does not currently emit.
	for _, name := range []string{"iss", "sub", "aud", "exp", "nbf", "iat", "jti", "type", "user_id", "counter", "IſS", "UſER_ID"} {
		for _, alias := range []string{name, strings.ToUpper(name)} {
			t.Run(alias, func(t *testing.T) {
				for _, value := range []any{nil, "synthetic-sensitive-value", 0} {
					result, err := jwtpolicy.CopyFirstPartyCustomClaims(map[string]any{"ordinary": true, alias: value})
					if result != nil || !errors.Is(err, jwtpolicy.ErrReservedClaim) {
						t.Fatalf("expected no result and reserved claim error, got result present=%t error=%v", result != nil, err)
					}
					if err.Error() != jwtpolicy.ErrReservedClaim.Error() {
						t.Fatal("reserved claim error must be redacted")
					}
				}
			})
		}
	}
}

func TestCopyFirstPartyCustomClaimsAllowed(t *testing.T) {
	nilResult, err := jwtpolicy.CopyFirstPartyCustomClaims(nil)
	if err != nil || len(nilResult) != 0 {
		t.Fatal("nil custom claims must be accepted")
	}
	in := map[string]any{"email": "fixture@example.test", "roles": []string{"reader"}, "permissions": []string{"read"}, "tenant": "original", "nested": map[string]any{"exp": 0}, "user_id_extra": "ordinary"}
	out, err := jwtpolicy.CopyFirstPartyCustomClaims(in)
	if err != nil || len(out) != len(in) {
		t.Fatalf("ordinary custom claims must be accepted: %v", err)
	}
	out["tenant"] = "changed"
	in["email"] = "changed"
	if in["tenant"] != "original" || out["email"] != "fixture@example.test" {
		t.Fatal("top-level claim map must be detached")
	}
	if out["nested"].(map[string]any)["exp"] != 0 || out["user_id_extra"] != "ordinary" {
		t.Fatal("non-reserved nested/similar names are ordinary custom claims")
	}
}
