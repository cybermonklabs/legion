package oauthstore

import "github.com/sjawhar/envoy/internal/cipher/oauthwire"

// SessionUse is the use that a token of principal was issued for. extra holds the token's claims as
// they are stored, and claims the same ones read. A claim that extra does not hold stays null: an
// older build stored no service, which is not the empty service of a token that names none.
func SessionUse(principal string, claims oauthwire.Claims, extra map[string]any) oauthwire.SessionUse {
	stored := func(claim string) *string {
		if value, ok := extra[claim].(string); ok {
			return &value
		}
		return nil
	}
	use := oauthwire.SessionUse{
		Session: claims.Session, Principal: &principal, Person: stored(oauthwire.ClaimPerson), Service: stored(oauthwire.ClaimService),
		HeldFor: stored(oauthwire.ClaimHeldFor), ProjectScope: stored(oauthwire.ClaimProjectScope),
	}
	if claims.Projects != nil {
		use.Projects = &claims.Projects
	}
	return use
}

// CredentialUse is the row of the record for a credential that principal gets with claims.
func CredentialUse(principal string, claims oauthwire.Claims) oauthwire.NumberedUse {
	use := SessionUse(principal, claims, claims.Extra())
	return oauthwire.NumberedUse{
		Kind: oauthwire.UseRecord, Session: use.Session, Principal: use.Principal, Principals: []string{}, CoveredBy: []int64{},
		TokenUse: oauthwire.TokenUse{Person: use.Person, Service: use.Service, HeldFor: use.HeldFor, ProjectScope: use.ProjectScope, Projects: use.Projects},
	}
}
