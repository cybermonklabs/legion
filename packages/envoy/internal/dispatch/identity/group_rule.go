package identity

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/fold"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/redact"
)

// GroupRule signs in the members of Group, a Cognito sign-in pool's group (`cognito:groups`).
type GroupRule struct {
	Group string
}

var _ SignInRule = GroupRule{}

// Person names the person by the email the username a federated provider issued carries,
// `<provider>_<email>` for a provider the token's identities name, and never from the email
// claim, which a person can write. A person outside the group is ErrNotMember.
func (r GroupRule) Person(claims oidc.Claims) (string, error) {
	email, ok := providerEmail(claims)
	if !ok {
		return "", fmt.Errorf("%w: username %q", ErrNoPerson, claims.Username)
	}
	if !slices.Contains(claims.Groups, r.Group) {
		return email, fmt.Errorf("%s: %w", email, ErrNotMember)
	}
	return email, nil
}

// RefusalLogFields names the pool username a refusal's log line carries.
func (r GroupRule) RefusalLogFields(claims oidc.Claims) []any {
	return []any{"username", claims.Username}
}

// Subject is always empty under a group: Dispatch records no account subject for a pool sign-in.
func (r GroupRule) Subject(claims oidc.Claims) string {
	return ""
}

// BootLog logs the pool issuer, through redact.URL, the client and the group boot is signing people
// in under.
func (r GroupRule) BootLog(issuer, clientID string) {
	slog.Info("dispatch: signing people in through the sign-in pool", "issuer", redact.URL(issuer), "client_id", clientID, "group", r.Group)
}

// CanRefresh is always true: a group's row always has something to refresh.
func (r GroupRule) CanRefresh(stored string) bool {
	return true
}

// Holds is false: a refused refresh ends a pool sign-in (End), and holds nobody.
func (r GroupRule) Holds() bool {
	return false
}

// ConfirmSubject always records no subject under a group.
func (r GroupRule) ConfirmSubject(claims oidc.Claims, stored string) (string, error) {
	return "", nil
}

// End ends email's sessions and forgets their refresh token (auth.SessionStore.RevokeSessions,
// auth.PeopleStore.End) whatever mode says, and answers ErrEndedForgot: the pool's group rule holds
// nobody and keeps no token.
func (r GroupRule) End(ctx context.Context, people auth.PeopleStore, sessions auth.SessionStore, email, subject, tokenRead string, mode auth.EndMode, reason string) error {
	slog.Warn("dispatch: sign-in ended: the sign-in pool did not confirm the person's membership", "email", email, "reason", reason)
	if err := sessions.RevokeSessions(ctx, email); err != nil {
		return err
	}
	if err := people.End(ctx, email); err != nil {
		return err
	}
	return ErrEndedForgot
}

// ConfirmCookie never refuses under a group: Dispatch records no subject for a pool sign-in, so
// there is nothing another sign-in could have taken the address under.
func (r GroupRule) ConfirmCookie(ctx context.Context, people auth.PeopleStore, email, subject string) error {
	return nil
}

// WriteSignIn records a sign-in through the Cognito sign-in pool (auth.PeopleStore.SignIn);
// subject, always empty under a group, is unused, and so are hostedDomain, which a pool's token
// does not carry, and outlives, since a pool's sign-in holds nobody.
func (r GroupRule) WriteSignIn(ctx context.Context, people auth.PeopleStore, email, subject, refreshToken, name, hostedDomain string, outlives auth.SignInOutlivingAsk) error {
	return people.SignIn(ctx, email, refreshToken, name)
}

// WriteVerifiedSignIn records a verified sign-in through the Cognito sign-in pool and binds its
// principal (auth.PrincipalStore.SignInPrincipal); subject, always empty under a group, is unused,
// and so is outlives, since a pool's sign-in holds nobody.
func (r GroupRule) WriteVerifiedSignIn(ctx context.Context, people auth.PrincipalStore, email, subject, refreshToken, name, hostedDomain string, outlives auth.SignInOutlivingAsk, principal auth.Principal) (string, error) {
	return people.SignInPrincipal(ctx, email, refreshToken, name, hostedDomain, principal)
}

// WriteConfirm records a refresh that confirmed email's membership (auth.PeopleStore.Confirm);
// subject, always empty under a group, is unused, and so are tokenRead and hostedDomain.
func (r GroupRule) WriteConfirm(ctx context.Context, people auth.PeopleStore, email, subject, tokenRead, refreshToken, hostedDomain string) error {
	return people.Confirm(ctx, email, refreshToken)
}

// providerEmail is the email a federated provider's username carries, the Cognito sign-in pool's
// `<provider>_<email>` shape, with its ASCII letters lowered (fold.ASCII) and nothing else folded.
func providerEmail(claims oidc.Claims) (string, bool) {
	for _, provider := range claims.Providers {
		if provider == "" {
			continue
		}
		if rest, ok := strings.CutPrefix(claims.Username, provider+"_"); ok && oidc.EmailShape.MatchString(rest) {
			return fold.ASCII(rest), true
		}
	}
	return "", false
}
