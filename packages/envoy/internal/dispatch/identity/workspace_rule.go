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

// WorkspaceRule signs in the people of Domain, a Google Workspace domain, by the ID token's hd
// alone: Identity-Aware Proxy's rule, which admits no invitation. DomainRule, Google sign-in's
// rule, admits by it first.
type WorkspaceRule struct {
	Domain string
}

var _ SignInRule = WorkspaceRule{}

// Person names the person by the ID token's `email` claim, which Google writes, and checks the
// account is of the domain by `hd`, the account's Workspace domain, never by the email's own
// domain: the Workspace rule the secrets broker's sign-in applies too (oidc.WorkspaceLogin), each
// of its refusals worded as Dispatch's own. A token with no subject is ErrNoPerson, one with no
// email of an address's shape ErrNoEmail, one of another domain or none ErrNotInDomain, and one
// whose email Google has not verified ErrEmailNotVerified. Nobody is admitted as invited.
func (r WorkspaceRule) Person(_ context.Context, claims oidc.Claims) (Admission, error) {
	login, err := oidc.WorkspaceLogin(claims, r.Domain)
	if err != nil {
		return Admission{Email: login}, workspaceRefusal(claims, login, err)
	}
	return Admission{Email: login}, nil
}

// workspaceRefusal is err, oidc.WorkspaceLogin's refusal of claims, worded as Dispatch's own and
// naming login, the email the claims carry, where it has an address's shape.
func workspaceRefusal(claims oidc.Claims, login string, err error) error {
	switch {
	case errors.Is(err, oidc.ErrNoSubject):
		return fmt.Errorf("%w: the Google ID token carries no subject", ErrNoPerson)
	case errors.Is(err, oidc.ErrNoEmail):
		return ErrNoEmail
	case errors.Is(err, oidc.ErrNotInDomain):
		return fmt.Errorf("%s (hd %q): %w", login, claims.HostedDomain, ErrNotInDomain)
	case errors.Is(err, oidc.ErrEmailNotVerified):
		return fmt.Errorf("%s: %w", login, ErrEmailNotVerified)
	default:
		return err
	}
}

// Confirm judges a refreshed token as Person judges a sign-in, whichever rule the row says
// admitted it: the Workspace rule admits by hd alone.
func (r WorkspaceRule) Confirm(ctx context.Context, claims oidc.Claims, _ bool) (string, error) {
	admission, err := r.Person(ctx, claims)
	return admission.Email, err
}

// RefusalLogFields names the email and hd Google's token carried.
func (r WorkspaceRule) RefusalLogFields(claims oidc.Claims) []any {
	return []any{"email", claims.Email, "hd", claims.HostedDomain}
}

// Subject is the Google account (claims.Subject) a domain sign-in records with the person.
func (r WorkspaceRule) Subject(claims oidc.Claims) string {
	return claims.Subject
}

// BootLog logs the issuer, through redact.URL, the client and the Workspace domain boot is signing
// people in under.
func (r WorkspaceRule) BootLog(issuer, clientID string) {
	slog.Info("dispatch: signing people in with Google for a Workspace domain", "issuer", redact.URL(issuer), "client_id", clientID, "domain", r.Domain)
}

// CanRefresh is true only while stored, the account the address's row recorded, is set: a row
// that records none (a sign-in under a group, from before the column, or any other way) has
// nothing to check a refresh against, so the caller ends without asking Google.
func (r WorkspaceRule) CanRefresh(stored string) bool {
	return stored != ""
}

// ConfirmSubject requires the refreshed token to still name the account stored records; a
// refreshed token naming another account is an error whose text names both, for the caller to end
// the sign-in with.
func (r WorkspaceRule) ConfirmSubject(claims oidc.Claims, stored string) (string, error) {
	if claims.Subject != stored {
		return "", fmt.Errorf("the refreshed sign-in is Google account %q, and the address's sign-in recorded %q", claims.Subject, stored)
	}
	return stored, nil
}

// End ends email's sign-in only while the address's row still records the sign-in checked names,
// the one this refresh read: the same Google account, signed in at the same moment under the same
// rule (auth.PeopleStore.EndSubject). When the address has signed in again since, by another
// account or the same one, the failure was the old sign-in's, so it writes nothing and the old
// sign-in's request is simply not signed in.
func (r WorkspaceRule) End(ctx context.Context, people auth.PeopleStore, sessions auth.SessionStore, email string, checked auth.PersonMembership, reason string) error {
	ended, err := people.EndSubject(ctx, email, checked)
	if err != nil {
		return err
	}
	if !ended {
		slog.Info("dispatch: a failed confirmation ended nothing: the address has signed in again since", "email", email, "reason", reason)
		return ErrNoIdentity
	}
	slog.Warn("dispatch: sign-in ended: Google did not confirm the person's sign-in", "email", email, "invited", checked.InvitedSignIn, "reason", reason)
	return ErrNoIdentity
}

// ConfirmCookie reads the address's row (auth.PeopleStore.Membership) and refuses with
// ErrSignInSuperseded when it no longer names subject: a sign-in by another Google account
// committed in between and has already taken the address.
func (r WorkspaceRule) ConfirmCookie(ctx context.Context, people auth.PeopleStore, email, subject string) error {
	membership, _, err := people.Membership(ctx, email)
	if err != nil {
		return err
	}
	if membership.Subject != subject {
		return ErrSignInSuperseded
	}
	return nil
}

// WriteSignIn records a sign-in for the Workspace domain (auth.PeopleStore.SignInSubject).
func (r WorkspaceRule) WriteSignIn(ctx context.Context, people auth.PeopleStore, admission Admission, subject, refreshToken string) error {
	return people.SignInSubject(ctx, admission.Email, subject, refreshToken)
}

// WriteConfirm records a refresh that confirmed email's domain-mode membership while the row still
// records the sign-in checked names (auth.PeopleStore.ConfirmSubject); subject, which ConfirmSubject
// held to checked's, adds nothing to that.
func (r WorkspaceRule) WriteConfirm(ctx context.Context, people auth.PeopleStore, email string, checked auth.PersonMembership, subject, refreshToken string) (bool, error) {
	return people.ConfirmSubject(ctx, email, checked, refreshToken)
}
