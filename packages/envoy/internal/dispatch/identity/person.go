package identity

import (
	"context"
	"errors"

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

// RefusalReason is the class of a refusal Person answered, as a fixed word for its log line. The
// refusal's own text holds the claims it read, which the rule's RefusalLogFields name as fields.
func RefusalReason(err error) string {
	switch {
	case errors.Is(err, ErrNotMember):
		return "not-member"
	case errors.Is(err, ErrNotInDomain):
		return "not-in-domain"
	case errors.Is(err, ErrEmailNotVerified):
		return "email-not-verified"
	case errors.Is(err, ErrNoEmail):
		return "no-email"
	case errors.Is(err, ErrNoPerson):
		return "no-person"
	case errors.Is(err, ErrNotInvited):
		return "not-invited"
	case errors.Is(err, ErrInvitedSignInUnavailable):
		return "invited-unavailable"
	case errors.Is(err, ErrInvitedMemberOwns):
		return "invited-owner"
	default:
		return "refused"
	}
}

type SignInRule interface {
	Person(claims oidc.Claims) (string, error)
	RefusalLogFields(claims oidc.Claims) []any
	Subject(claims oidc.Claims) string
	BootLog(issuer, clientID string)
	EndLog(email, reason string)
	CanRefresh(stored string) bool
	ConfirmSubject(claims oidc.Claims, stored string) error
	WriteSignIn(ctx context.Context, people auth.PeopleStore, email, subject, refreshToken, name string) error
	WriteVerifiedSignIn(ctx context.Context, people auth.PrincipalStore, email, subject, refreshToken, name string, principal auth.Principal) (string, error)
	ConfirmCookie(ctx context.Context, people auth.PeopleStore, email, subject string) error
}
