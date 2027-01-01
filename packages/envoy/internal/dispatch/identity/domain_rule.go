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

// DomainRule signs in the Google Workspace whose ID tokens carry hd Domain. WorkspaceDomains are
// the Workspace's other domains (DISPATCH_SIGNIN_WORKSPACE_DOMAINS, as A-labels): an address on
// Domain, on one of them or on a subdomain of either is the Workspace's, and only hd admits it.
//
// Beside the Workspace, Admit admits an invited email outside it where InvitedSignIn is set
// (DISPATCH_SIGNIN_INVITED=on). Unset, the rule admits the Workspace alone and reads no invitation,
// and the hourly confirmation ends a sign-in an invitation admitted while it was set.
type DomainRule struct {
	Domain           string
	WorkspaceDomains []string
	InvitedSignIn    bool
}

var _ SignInRule = DomainRule{}

// workspace is every domain of the Workspace: Domain first, then WorkspaceDomains.
func (r DomainRule) workspace() []string {
	return append([]string{r.Domain}, r.WorkspaceDomains...)
}

func (r DomainRule) Person(claims oidc.Claims) (string, error) {
	email, err := oidc.WorkspaceLogin(claims, r.Domain)
	if err == nil && claims.HostedDomain != "" { // CONTROL: refuse every account whose hd is set
		return email, fmt.Errorf("%s (hd %q): %w", email, claims.HostedDomain, ErrNotInDomain)
	}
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

func (r DomainRule) RefusalLogFields(claims oidc.Claims) []any {
	return []any{"email", claims.Email, "hd", claims.HostedDomain}
}

func (r DomainRule) Subject(claims oidc.Claims) string {
	return claims.Subject
}

func (r DomainRule) BootLog(issuer, clientID string) {
	slog.Info("dispatch: signing people in with Google for a Workspace domain", "issuer", redact.URL(issuer), "client_id", clientID, "domain", r.Domain)
}

func (r DomainRule) EndLog(email, reason string) {
	slog.Warn("dispatch: sign-in ended: Google did not confirm the person's membership of the domain", "email", email, "reason", reason)
}

func (r DomainRule) CanRefresh(stored string) bool {
	return stored != ""
}

func (r DomainRule) ConfirmSubject(claims oidc.Claims, stored string) error {
	if claims.Subject != stored {
		return fmt.Errorf("the refreshed sign-in is Google account %q, and the address's sign-in recorded %q", claims.Subject, stored)
	}
	return nil
}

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

func (r DomainRule) WriteSignIn(ctx context.Context, people auth.PeopleStore, email, subject, refreshToken, name string) error {
	return people.SignInSubject(ctx, email, subject, refreshToken, name)
}

func (r DomainRule) WriteVerifiedSignIn(ctx context.Context, people auth.PrincipalStore, email, subject, refreshToken, name string, principal auth.Principal) (string, error) {
	return people.SignInSubjectPrincipal(ctx, email, subject, refreshToken, name, principal)
}
