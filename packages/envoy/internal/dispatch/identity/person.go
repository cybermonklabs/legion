package identity

import (
	"context"
	"errors"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/oidc"
)

var (
	// ErrNoPerson means a verified ID token's username was not issued by a federated provider for
	// an email address, or a Google ID token carries no subject, so it names no person Dispatch
	// can trust.
	ErrNoPerson = errors.New("the sign-in names no person by email")
	// ErrNotMember means the person is not in the group that may use Dispatch.
	ErrNotMember = errors.New("not a member of the group that may use Dispatch")
	// ErrNotInDomain means a Google account is not in the Workspace domain that may use Dispatch.
	ErrNotInDomain = errors.New("not in the domain that may use Dispatch")
	// ErrEmailNotVerified means Google has not verified the account's email.
	ErrEmailNotVerified = errors.New("email not verified by Google")
	// ErrNoEmail means a Google ID token carries no email address to name the person by.
	ErrNoEmail = errors.New("no email in the sign-in")
	// ErrSignInSuperseded means another account's sign-in has already taken the address since
	// this one recorded its subject, so the cookie this sign-in would issue must not be given out.
	ErrSignInSuperseded = errors.New("another account signed in to this address meanwhile")
)

// SignInRule is who may sign in to Dispatch and how Dispatch treats their sign-in: GroupRule for
// the members of a Cognito sign-in pool's group, or DomainRule for the people of a Google
// Workspace domain. cmd/dispatch's signInRule chooses one from boot's settings, once, and every
// other package consults the value it returns rather than branching on which settings are set.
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
