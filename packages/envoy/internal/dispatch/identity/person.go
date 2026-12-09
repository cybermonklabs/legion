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
	ErrNoPerson error = refusal("the sign-in names no person by email")
	// ErrNotMember means the person is not in the group that may use Dispatch.
	ErrNotMember error = refusal("not a member of the group that may use Dispatch")
	// ErrNotInDomain means a Google account is not in the Workspace domain that may use Dispatch.
	ErrNotInDomain error = refusal("not in the domain that may use Dispatch")
	// ErrEmailNotVerified means Google has not verified the account's email.
	ErrEmailNotVerified error = refusal("email not verified by Google")
	// ErrNoEmail means a Google ID token carries no email address to name the person by.
	ErrNoEmail error = refusal("no email in the sign-in")
	// ErrSignInSuperseded means another account's sign-in has already taken the address since
	// this one recorded its subject, so the cookie this sign-in would issue must not be given out.
	ErrSignInSuperseded = errors.New("another account signed in to this address meanwhile")
	// ErrRefused marks a sign-in rule's refusal of an account: the account may not use Dispatch, so
	// the callback shows its refusal page and the check ends the sign-in. ErrNoPerson,
	// ErrNotMember, ErrNotInDomain, ErrEmailNotVerified, ErrNoEmail and ErrNotInvited each match
	// it. A failure to decide, such as ErrInvitationsUnreadable, is no refusal and does neither.
	ErrRefused = errors.New("the sign-in is refused")
	// ErrNotInvited means a verified Google email outside the Workspace is named by no project's
	// access list, directly or through a group, and holds no admin's registration, so no invitation
	// admits it.
	ErrNotInvited error = refusal("not invited to Dispatch")
	// ErrInvitationsUnreadable means the invitations of an email could not be read, so whether one
	// admits it is not decided: the sign-in is neither admitted nor refused, and a sign-in already
	// recorded is neither confirmed nor ended.
	ErrInvitationsUnreadable = errors.New("the invitations to Dispatch could not be read")
)

// refusal is a kind of ErrRefused: errors.Is matches it to itself and to ErrRefused, and its text
// is its own reason alone.
type refusal string

func (r refusal) Error() string { return string(r) }

func (r refusal) Is(target error) bool { return target == ErrRefused }

// Admission is the person a sign-in rule admits: Email, lowercased, and Invited, whether an
// invitation admitted them (DomainRule: an access list or an admin's registration names a verified
// email outside the Workspace) rather than the Workspace's hd or the sign-in pool's group. A
// refusal that names a person answers their Email too, so the refusal can name them.
type Admission struct {
	Email   string
	Invited bool
}

// SignInRule is who may sign in to Dispatch and how Dispatch treats their sign-in: GroupRule for
// the members of a Cognito sign-in pool's group, WorkspaceRule for the people of a Google Workspace
// domain alone, or DomainRule for them and the people outside the Workspace an invitation admits.
// cmd/dispatch's signInRule chooses one from boot's settings, once, and every other package
// consults the value it returns rather than branching on which settings are set.
type SignInRule interface {
	// Person names the person a verified ID token signs in under this rule, and checks they may
	// use Dispatch; it reads the claims of the rule's own issuer, and, under DomainRule, the
	// invitations of a verified email outside the Workspace. A refusal matches ErrRefused; any
	// other error (ErrInvitationsUnreadable) decided nothing.
	Person(ctx context.Context, claims oidc.Claims) (Admission, error)
	// Confirm judges the verified claims of a refreshed sign-in for the hourly check (Membership),
	// by the rule that admitted the sign-in: invitedSignIn is whether an invitation did, as the
	// row records it (auth.PersonMembership.InvitedSignIn). It returns the email the claims name,
	// lowercased as Person names it, for the check to compare with the person's. A refusal matches
	// ErrRefused, and ends the sign-in.
	Confirm(ctx context.Context, claims oidc.Claims, invitedSignIn bool) (string, error)
	// RefusalLogFields names the slog fields a sign-in refusal's log line carries. Callers append
	// "reason", err to what this returns.
	RefusalLogFields(claims oidc.Claims) []any
	// Subject is the account a sign-in under this rule records with the person
	// (auth.PeopleStore.SignInSubject's subject); empty for a rule that records none.
	Subject(claims oidc.Claims) string
	// BootLog logs that boot is signing people in under this rule through issuer as clientID.
	BootLog(issuer, clientID string)
	// CanRefresh says whether stored, the subject a membership's row records
	// (auth.PersonMembership.Subject, empty when it records none), lets this rule confirm it
	// without asking the issuer first.
	CanRefresh(stored string) bool
	// ConfirmSubject refuses a refresh whose verified claims name another account than stored, the
	// subject the membership's row records, with an error whose text Membership.Confirm ends the
	// sign-in with. A rule that records no subject refuses none.
	ConfirmSubject(claims oidc.Claims, stored string) error
	// End ends email's sign-in under this rule, returning ErrNoIdentity once it no longer stands.
	// checked is the membership the check read, whose sign-in alone it may end.
	End(ctx context.Context, people auth.PeopleStore, sessions auth.SessionStore, email string, checked auth.PersonMembership, reason string) error
	// WriteSignIn records the sign-in of admission, the person this rule's own Person admitted
	// (auth.PeopleStore.SignIn or .SignInSubject, or Invitations.SignIn for an invited one), given
	// the subject this rule's own Subject method already resolved; the store dates it by the
	// database's clock. An error that matches ErrRefused refuses the sign-in after all: an
	// invitation withdrawn since Person read it.
	WriteSignIn(ctx context.Context, people auth.PeopleStore, admission Admission, subject, refreshToken string) error
	// WriteConfirm records a refresh that confirmed email's membership under this rule
	// (auth.PeopleStore.Confirm or .ConfirmSubject, or Invitations.Confirm for an invited sign-in),
	// given checked, the membership the check read, once the refresh's account has passed this
	// rule's own ConfirmSubject; the store dates it by the database's clock. confirmed false means
	// the row no longer records the sign-in checked names, so nothing was written. ErrNotInvited
	// means the write found no invitation standing and has ended the sign-in itself.
	WriteConfirm(ctx context.Context, people auth.PeopleStore, email string, checked auth.PersonMembership, refreshToken string) (confirmed bool, err error)
	// ConfirmCookie confirms, after a sign-in has read the session generation it will put in a
	// cookie, that email's row still names subject as the account that just signed in
	// (auth.PeopleStore.Membership): a sign-in by another account that committed since has
	// already taken the address, and issuing a cookie here would hand it to the wrong account.
	// ErrSignInSuperseded means it has. A rule that records no subject has nothing to confirm.
	ConfirmCookie(ctx context.Context, people auth.PeopleStore, email, subject string) error
}
