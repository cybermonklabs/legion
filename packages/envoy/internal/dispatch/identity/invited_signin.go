package identity

import (
	"context"
	"errors"
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/oidc"
)

// ErrInvitedFullMember refuses an invited Google sign-in of a full member whom no administrator
// registered: a sign-in by invitation makes no full member a restricted one
// (access.ErrFullMemberStays).
var ErrInvitedFullMember = errors.New("a sign-in by invitation makes no full member a limited member")

// InvitedPeople is the people store of a Google sign-in an invitation admits
// (peoplestore.PgPeopleStore): the invitation read (access.Invited), the sign-in settled under the
// invitation in one transaction, and the hourly confirmation that reads the invitation again.
type InvitedPeople interface {
	Invited(ctx context.Context, email string) (bool, error)
	SignInInvited(ctx context.Context, email, subject, refreshToken, name string, principal *auth.Principal) (string, error)
	ConfirmInvitedJudged(ctx context.Context, email string, judged auth.PersonMembership, refreshToken string) (confirmed, ended bool, err error)
}

// Admission is whom a Google sign-in names, and whether an invitation admitted it rather than
// the rule itself.
type Admission struct {
	Email   string
	Invited bool
}

// Admit decides a sign-in's claims. The rule's own decision (Person) comes first, and its refusal
// stands unless the rule is a Workspace domain rule that admits invitations (DomainRule with
// InvitedSignIn, DISPATCH_SIGNIN_INVITED=on), people reads invitations (InvitedPeople), and the
// refusal is that the account is not in the domain; with the setting off, no invitation is read. Then
// an address of the Workspace (WorkspaceAddress) keeps that refusal: only hd admits it. An email
// Google did not verify is ErrEmailNotVerified. Then the invitation is read: a failed read is its
// error, no refusal, and none standing is ErrNotInvited. Only then is the admission Invited.
func Admit(ctx context.Context, rule SignInRule, people auth.PeopleStore, claims oidc.Claims) (Admission, error) {
	email, err := rule.Person(claims)
	if err == nil {
		return Admission{Email: email}, nil
	}
	domain, isDomain := rule.(DomainRule)
	invitations, reads := people.(InvitedPeople)
	if !isDomain || !reads || !errors.Is(err, ErrNotInDomain) || WorkspaceAddress(domain, email) { // CONTROL: Admit ignores InvitedSignIn
		return Admission{Email: email}, err
	}
	if !claims.EmailVerified {
		return Admission{Email: email}, fmt.Errorf("%s: %w", email, ErrEmailNotVerified)
	}
	invited, err := invitations.Invited(ctx, email)
	switch {
	case err != nil:
		return Admission{Email: email}, fmt.Errorf("read the invitations of a sign-in: %w", err)
	case !invited:
		return Admission{Email: email}, fmt.Errorf("%s: %w", email, ErrNotInvited)
	}
	return Admission{Email: email, Invited: true}, nil
}

// IsRefusal reports whether err, from Admit or WriteInvitedSignIn, refuses the account, which the
// callback answers with its 403 page; any other error is a failure to decide.
func IsRefusal(err error) bool {
	for _, refusal := range []error{ErrNoPerson, ErrNotMember, ErrNotInDomain, ErrEmailNotVerified, ErrNoEmail,
		ErrNotInvited, ErrInvitedFullMember} {
		if errors.Is(err, refusal) {
			return true
		}
	}
	return false
}

// WriteInvitedSignIn records a sign-in Admit admitted by an invitation (InvitedPeople.SignInInvited)
// and answers its browser principal's run, "" for none. The settlement's refusals come back as
// identity's: ErrNotInvited where the invitation went meanwhile, and ErrInvitedFullMember for a full
// member whom no administrator registered, whom the sign-in would make restricted; either writes
// nothing.
func WriteInvitedSignIn(ctx context.Context, people auth.PeopleStore, email, subject, refreshToken, name string, principal *auth.Principal) (string, error) {
	invited, ok := people.(InvitedPeople)
	if !ok {
		return "", errors.New("the people store records no invited sign-in")
	}
	run, err := invited.SignInInvited(ctx, email, subject, refreshToken, name, principal)
	switch {
	case errors.Is(err, access.ErrNotInvited):
		return "", fmt.Errorf("%s: %w", email, ErrNotInvited)
	case errors.Is(err, access.ErrFullMemberStays):
		return "", fmt.Errorf("%s: %w", email, ErrInvitedFullMember)
	}
	return run, err
}
