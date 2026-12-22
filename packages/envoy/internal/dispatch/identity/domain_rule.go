package identity

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/redact"
)

// DomainRule signs in the people of Domain, a Google Workspace domain.
type DomainRule struct {
	Domain string
}

var _ SignInRule = DomainRule{}

// Person names the person by the ID token's `email` claim, which Google writes, and checks the
// account is of the domain by `hd`, the account's Workspace domain, never by the email's own
// domain: the Workspace rule the secrets broker's sign-in applies too (oidc.WorkspaceLogin), each
// of its refusals worded as Dispatch's own. A token with no subject is ErrNoPerson, one with no
// email of an address's shape ErrNoEmail, one of another domain or none ErrNotInDomain, and one
// whose email Google has not verified ErrEmailNotVerified.
func (r DomainRule) Person(claims oidc.Claims) (string, error) {
	email, err := oidc.WorkspaceLogin(claims, r.Domain)
	switch {
	case err == nil:
		return email, nil
	case errors.Is(err, oidc.ErrNoSubject):
		return "", fmt.Errorf("%w: the Google ID token carries no subject", ErrNoPerson)
	case errors.Is(err, oidc.ErrNoEmail):
		return "", ErrNoEmail
	case errors.Is(err, oidc.ErrNotInDomain):
		return email, fmt.Errorf("%s (hd %q): %w", email, claims.HostedDomain, ErrNotInDomain)
	case errors.Is(err, oidc.ErrEmailNotVerified):
		return email, fmt.Errorf("%s: %w", email, ErrEmailNotVerified)
	default:
		return email, err
	}
}

// RefusalLogFields names the email and hd Google's token carried.
func (r DomainRule) RefusalLogFields(claims oidc.Claims) []any {
	return []any{"email", claims.Email, "hd", claims.HostedDomain}
}

// Subject is the Google account (claims.Subject) a domain sign-in records with the person.
func (r DomainRule) Subject(claims oidc.Claims) string {
	return claims.Subject
}

// BootLog logs the issuer, through redact.URL, the client and the Workspace domain boot is signing
// people in under.
func (r DomainRule) BootLog(issuer, clientID string) {
	slog.Info("dispatch: signing people in with Google for a Workspace domain", "issuer", redact.URL(issuer), "client_id", clientID, "domain", r.Domain)
}

// CanRefresh is true only while stored, the account the address's row recorded, is set: a row
// that records none (a sign-in under a group, from before the column, or any other way) has
// nothing to check a refresh against, so the caller ends without asking Google.
func (r DomainRule) CanRefresh(stored string) bool {
	return stored != ""
}

// Holds is true: a person Google no longer confirms, as once they leave the Workspace, is held
// until they sign in again.
func (r DomainRule) Holds() bool {
	return true
}

// ConfirmSubject requires the refreshed token to still name the account stored records; a
// refreshed token naming another account is an error whose text names both, for the caller to end
// the sign-in with.
func (r DomainRule) ConfirmSubject(claims oidc.Claims, stored string) (string, error) {
	if claims.Subject != stored {
		return "", fmt.Errorf("the refreshed sign-in is Google account %q, and the address's sign-in recorded %q", claims.Subject, stored)
	}
	return stored, nil
}

// End ends email's sign-in only while the address's row still records subject and tokenRead, the
// Google account and the stored token this refresh read (auth.PeopleStore.EndSubject), writing what
// mode says, and answers what it wrote (SignInRule.End). Whenever the row has changed since the
// refresh read it, it writes nothing and answers ErrEndedNothing: the address has signed in again,
// by another account or by the same one; another process has already ended the person; or another
// process's confirmation has sealed the token again. The failure was then the old read's, and the
// old token's request is simply not signed in.
func (r DomainRule) End(ctx context.Context, people auth.PeopleStore, sessions auth.SessionStore, email, subject, tokenRead string, mode auth.EndMode, reason string) error {
	ended, err := people.EndSubject(ctx, email, subject, tokenRead, mode)
	if err != nil {
		return err
	}
	switch {
	case !ended:
		slog.Info("dispatch: a failed confirmation ended nothing: the address's row changed since the refresh read it (a later sign-in, confirmation or end wrote it)", "email", email, "reason", reason)
		return ErrEndedNothing
	case mode == auth.EndHold:
		slog.Warn("dispatch: sign-in ended, and the person's personal tokens and broker credentials are refused until they sign in again: Google did not confirm the person's membership of the domain", "email", email, "reason", reason)
		return ErrEndedHeld
	case mode == auth.EndKeep:
		slog.Warn("dispatch: sign-in ended, and the refresh token kept for membership checks", "email", email, "reason", reason)
		return ErrEndedKept
	default:
		slog.Warn("dispatch: sign-in ended: Google did not confirm the person's membership of the domain", "email", email, "reason", reason)
		return ErrEndedForgot
	}
}

// ConfirmCookie reads the address's row (auth.PeopleStore.Membership) and refuses with
// ErrSignInSuperseded when it no longer names subject: a sign-in by another Google account
// committed in between and has already taken the address.
func (r DomainRule) ConfirmCookie(ctx context.Context, people auth.PeopleStore, email, subject string) error {
	membership, _, err := people.Membership(ctx, email)
	if err != nil {
		return err
	}
	if membership.Subject != subject {
		return ErrSignInSuperseded
	}
	return nil
}

// WriteSignIn records a sign-in for the Workspace domain (auth.PeopleStore.SignInSubject), with
// its hosted domain, asking outlives where another account takes the address.
func (r DomainRule) WriteSignIn(ctx context.Context, people auth.PeopleStore, email, subject, refreshToken, name, hostedDomain string, outlives auth.SignInOutlivingAsk) error {
	_, err := people.SignInSubject(ctx, email, subject, refreshToken, name, hostedDomain, outlives)
	return err
}

// WriteVerifiedSignIn records a verified sign-in for the Workspace domain and binds its principal
// (auth.PrincipalStore.SignInSubjectPrincipal), with its hosted domain, asking outlives where
// another account takes the address.
func (r DomainRule) WriteVerifiedSignIn(ctx context.Context, people auth.PrincipalStore, email, subject, refreshToken, name, hostedDomain string, outlives auth.SignInOutlivingAsk, principal auth.Principal) (string, error) {
	run, _, err := people.SignInSubjectPrincipal(ctx, email, subject, refreshToken, name, hostedDomain, outlives, principal)
	return run, err
}

// WriteConfirm records a refresh that confirmed email's domain-mode membership, with the
// refreshed token's hosted domain, while the row still holds the token the refresh read
// (auth.PeopleStore.ConfirmSubject). A write that finds a later sign-in is no failure: that
// sign-in confirmed the person itself.
func (r DomainRule) WriteConfirm(ctx context.Context, people auth.PeopleStore, email, subject, tokenRead, refreshToken, hostedDomain string) error {
	_, err := people.ConfirmSubject(ctx, email, subject, tokenRead, refreshToken, hostedDomain)
	return err
}
