package identity

import (
	"context"
	"errors"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/auth"
	"github.com/cybermonklabs/legion/packages/envoy/internal/oidc"
)

var (
	ErrNoPerson         = errors.New("the sign-in names no person by email")
	ErrNotMember        = errors.New("not a member of the group that may use Dispatch")
	ErrNotInDomain      = errors.New("not in the domain that may use Dispatch")
	ErrEmailNotVerified = errors.New("email not verified by Google")
	ErrNoEmail          = errors.New("no email in the sign-in")
	ErrSignInSuperseded = errors.New("another account signed in to this address meanwhile")
)

type SignInRule interface {
	Person(claims oidc.Claims) (string, error)
	RefusalLogFields(claims oidc.Claims) []any
	Subject(claims oidc.Claims) string
	BootLog(issuer, clientID string)
	CanRefresh(stored string) bool
	ConfirmSubject(claims oidc.Claims, stored string) (string, error)
	End(ctx context.Context, people auth.PeopleStore, sessions auth.SessionStore, email, subject, reason string) error
	WriteSignIn(ctx context.Context, people auth.PeopleStore, email, subject, refreshToken, name string) error
	WriteVerifiedSignIn(ctx context.Context, people auth.PrincipalStore, email, subject, refreshToken, name string, principal auth.Principal) (string, error)
	WriteConfirm(ctx context.Context, people auth.PeopleStore, email, subject, refreshToken string) error
	ConfirmCookie(ctx context.Context, people auth.PeopleStore, email, subject string) error
}
