package identity

import (
	"context"
	"errors"
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/oidc"
)

var (
	ErrNoPerson         = errors.New("the sign-in names no person by email")
	ErrNotMember        = errors.New("not a member of the group that may use Dispatch")
	ErrNotInDomain      = errors.New("not in the domain that may use Dispatch")
	ErrEmailNotVerified = errors.New("email not verified by Google")
	ErrNoEmail          = errors.New("no email in the sign-in")
	ErrSignInSuperseded = errors.New("another account signed in to this address meanwhile")
)

var (
	ErrEndedHeld    = fmt.Errorf("%w: the sign-in ended, and the person is held until they sign in again", ErrNoIdentity)
	ErrEndedKept    = fmt.Errorf("%w: the sign-in ended, and its refresh token is kept for membership checks", ErrNoIdentity)
	ErrEndedForgot  = fmt.Errorf("%w: the sign-in ended, and its refresh token is forgotten", ErrNoIdentity)
	ErrEndedNothing = fmt.Errorf("%w: the end wrote nothing, since the address's row changed after the refresh read it", ErrNoIdentity)
)

type SignInRule interface {
	Person(claims oidc.Claims) (string, error)
	RefusalLogFields(claims oidc.Claims) []any
	Subject(claims oidc.Claims) string
	BootLog(issuer, clientID string)
	CanRefresh(stored string) bool
	Holds() bool
	ConfirmSubject(claims oidc.Claims, stored string) (string, error)
	End(ctx context.Context, people auth.PeopleStore, sessions auth.SessionStore, email, subject, tokenRead string, mode auth.EndMode, reason string) error
	WriteSignIn(ctx context.Context, people auth.PeopleStore, email, subject, refreshToken, name, hostedDomain string, outlives auth.SignInOutlivingAsk) error
	WriteVerifiedSignIn(ctx context.Context, people auth.PrincipalStore, email, subject, refreshToken, name, hostedDomain string, outlives auth.SignInOutlivingAsk, principal auth.Principal) (string, error)
	WriteConfirm(ctx context.Context, people auth.PeopleStore, email, subject, tokenRead, refreshToken, hostedDomain string) error
	ConfirmCookie(ctx context.Context, people auth.PeopleStore, email, subject string) error
}
