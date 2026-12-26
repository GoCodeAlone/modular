package auth

import (
	"fmt"

	"github.com/GoCodeAlone/modular/modules/auth/jwtpolicy"
)

// GenerateTokenWithProtectedClaims is an opt-in issuance guard on the existing
// token-pair generator. It refuses issuer-reserved custom claim names before
// signing, counter allocation or event emission. It does not activate the
// strict verification profile, change configured lifetimes, or authorize
// ordinary custom attributes. The existing GenerateToken and RefreshToken
// methods retain their existing public contract. RefreshToken uses this guard
// for its internally constructed, stored-user output attributes.
func (s *Service) GenerateTokenWithProtectedClaims(userID string, customClaims map[string]any) (*TokenPair, error) {
	copied, err := jwtpolicy.CopyFirstPartyCustomClaims(customClaims)
	if err != nil {
		return nil, fmt.Errorf("protect custom JWT claims: %w", err)
	}
	return s.GenerateToken(userID, copied)
}
