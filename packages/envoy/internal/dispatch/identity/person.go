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

// The errors SignInRule.End answers, each ErrNoIdentity to every caller, saying what the end wrote;
// the membership pass counts its refreshes by them.
var (
	// ErrEndedHeld means the end forgot the refresh token and recorded a hold (auth.EndHold).
	ErrEndedHeld = fmt.Errorf("%w: the sign-in ended, and the person is held until they sign in again", ErrNoIdentity)
	// ErrEndedKept means the end kept the refresh token for membership checks (auth.EndKeep).
	ErrEndedKept = fmt.Errorf("%w: the sign-in ended, and its refresh token is kept for membership checks", ErrNoIdentity)
	// ErrEndedForgot means the end forgot the refresh token and recorded no hold (auth.EndForget).
	ErrEndedForgot = fmt.Errorf("%w: the sign-in ended, and its refresh token is forgotten", ErrNoIdentity)
	// ErrEndedNothing means the end wrote nothing: the address's row changed after the refresh read
	// it, so the failure was that read's.
	ErrEndedNothing = fmt.Errorf("%w: the end wrote nothing, since the address's row changed after the refresh read it", ErrNoIdentity)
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
	// Holds says whether Dispatch holds anyone's credentials under this rule: the Google rule
	// holds a person Google no longer confirms, as once they leave the Workspace, until they sign
	// in again; the sign-in pool's group rule holds nobody, and a refused refresh ends the sign-in.
	Holds() bool
	// ConfirmSubject is the subject Membership.Confirm should record for a refresh whose verified
	// claims, and whose membership's stored subject, are given.
	ConfirmSubject(claims oidc.Claims, stored string) (string, error)
	// End ends email's sign-in under this rule. subject and tokenRead are what the refresh read
	// (auth.PersonMembership's Subject and TokenRead), and mode what the end writes besides ending
	// the sessions (auth.EndMode); a rule that holds nobody always forgets. It answers what it
	// wrote, each ErrNoIdentity, since the request whose refresh failed is not signed in:
	// ErrEndedHeld, ErrEndedKept, ErrEndedForgot, or ErrEndedNothing where the row changed after the
	// refresh read it. Any other error is the store's.
	End(ctx context.Context, people auth.PeopleStore, sessions auth.SessionStore, email, subject, tokenRead string, mode auth.EndMode, reason string) error
	// WriteSignIn records a sign-in under this rule (auth.PeopleStore.SignIn or .SignInSubject),
	// given the subject this rule's own Subject method already resolved and the ID token's
	// hostedDomain; the store dates it by the database's clock. outlives is the question a
	// sign-in of another account asks first (auth.SignInOutlivingAsk); a rule that holds nobody never
	// asks it.
	WriteSignIn(ctx context.Context, people auth.PeopleStore, email, subject, refreshToken, name, hostedDomain string, outlives auth.SignInOutlivingAsk) error
	// WriteVerifiedSignIn records a sign-in under this rule as WriteSignIn does and, in the same
	// transaction, binds principal, the account the issuer's verified ID token names, to email's
	// browsers (auth.PrincipalStore.SignInPrincipal or .SignInSubjectPrincipal), answering the
	// binding's run for the browser's principal cookie.
	WriteVerifiedSignIn(ctx context.Context, people auth.PrincipalStore, email, subject, refreshToken, name, hostedDomain string, outlives auth.SignInOutlivingAsk, principal auth.Principal) (string, error)
	// WriteConfirm records a refresh that confirmed email's membership under this rule
	// (auth.PeopleStore.Confirm or .ConfirmSubject), given the subject this rule's own
	// ConfirmSubject method already resolved, the stored token the refresh read
	// (auth.PersonMembership.TokenRead) and the refreshed ID token's hostedDomain; the store dates
	// it by the database's clock.
	WriteConfirm(ctx context.Context, people auth.PeopleStore, email, subject, tokenRead, refreshToken, hostedDomain string) error
	// ConfirmCookie confirms, after a sign-in has read the session generation it will put in a
	// cookie, that email's row still names subject as the account that just signed in
	// (auth.PeopleStore.Membership): a sign-in by another account that committed since has
	// already taken the address, and issuing a cookie here would hand it to the wrong account.
	// ErrSignInSuperseded means it has. A rule that records no subject has nothing to confirm.
	ConfirmCookie(ctx context.Context, people auth.PeopleStore, email, subject string) error
}
