package oidc

import (
	"context"
	"fmt"
	"regexp"
)

const GoogleIssuer = "https://accounts.google.com"

const googleSchemelessIssuer = "accounts.google.com"

func (v *Verifier) namesIssuer(iss string) bool { return issuerNamed(v.issuer, iss) }

func issuerNamed(issuer, iss string) bool {
	return iss == issuer || issuer == GoogleIssuer && iss == googleSchemelessIssuer
}

func CanonicalIssuer(iss string) string {
	if iss == googleSchemelessIssuer {
		return GoogleIssuer
	}
	return iss
}

var (
	googleServiceAgent   = regexp.MustCompile(`^service-(org-|folder-)?[0-9]+@|@gcp-sa-`)
	googleDefaultAccount = regexp.MustCompile(`^[a-z0-9-]+@(developer|appspot|cloudservices|cloudbuild)\.gserviceaccount\.com$`)
)

// IsGoogleServiceAgent reports whether account is one that Google's own services run as.
func IsGoogleServiceAgent(account string) bool { return googleServiceAgent.MatchString(account) }

// IsGoogleDefaultAccount reports whether account is one that Google makes in a project and runs its workloads
// as where they name no other, so it tells none of them from another.
func IsGoogleDefaultAccount(account string) bool { return googleDefaultAccount.MatchString(account) }

func (v *Verifier) VerifyGoogleIdentity(ctx context.Context, raw string) (Claims, error) {
	token, claims, err := v.verify(ctx, raw)
	if err != nil {
		return Claims{}, err
	}
	if err := readWorkspaceClaims(token, &claims); err != nil {
		return Claims{}, fmt.Errorf("%w: %v", ErrMalformed, err)
	}
	return claims, nil
}
