package identity

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/auth"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fold"
	"github.com/cybermonklabs/legion/packages/envoy/internal/oidc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/redact"
)

type GroupRule struct {
	Group string
}

var _ SignInRule = GroupRule{}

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

func (r GroupRule) RefusalLogFields(claims oidc.Claims) []any {
	return []any{"username", claims.Username}
}

func (r GroupRule) Subject(claims oidc.Claims) string {
	return ""
}

func (r GroupRule) BootLog(issuer, clientID string) {
	slog.Info("dispatch: signing people in through the sign-in pool", "issuer", redact.URL(issuer), "client_id", clientID, "group", r.Group)
}

func (r GroupRule) CanRefresh(stored string) bool {
	return true
}

func (r GroupRule) ConfirmSubject(claims oidc.Claims, stored string) (string, error) {
	return "", nil
}

func (r GroupRule) End(ctx context.Context, people auth.PeopleStore, sessions auth.SessionStore, email, subject, reason string) error {
	slog.Warn("dispatch: sign-in ended: the sign-in pool did not confirm the person's membership", "email", email, "reason", reason)
	if err := sessions.RevokeSessions(ctx, email); err != nil {
		return err
	}
	if err := people.End(ctx, email); err != nil {
		return err
	}
	return ErrNoIdentity
}

func (r GroupRule) ConfirmCookie(ctx context.Context, people auth.PeopleStore, email, subject string) error {
	return nil
}

func (r GroupRule) WriteSignIn(ctx context.Context, people auth.PeopleStore, email, subject, refreshToken, name string) error {
	return people.SignIn(ctx, email, refreshToken, name)
}

func (r GroupRule) WriteVerifiedSignIn(ctx context.Context, people auth.PrincipalStore, email, subject, refreshToken, name string, principal auth.Principal) (string, error) {
	return people.SignInPrincipal(ctx, email, refreshToken, name, principal)
}

func (r GroupRule) WriteConfirm(ctx context.Context, people auth.PeopleStore, email, subject, refreshToken string) error {
	return people.Confirm(ctx, email, refreshToken)
}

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
