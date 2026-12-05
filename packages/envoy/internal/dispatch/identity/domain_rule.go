package identity

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/redact"
)

// Invitations is the sign-in of a person an invitation admits, a verified Google email outside the
// Workspace that a project's access list names, directly or through a group, or that an admin
// registered, and the hourly check of such a sign-in: *access.Invitations, over the server's
// system store and its bucket. Each email is the canonical address that keys the people row.
type Invitations interface {
	// Invited reports whether an invitation stands for email. A read that fails answers an error
	// that matches ErrInvitationsUnreadable.
	Invited(ctx context.Context, email string) (bool, error)
	// SignIn records the sign-in of email under the Google account subject with refreshToken, as
	// one an invitation admitted, reading the invitation again as it writes: one withdrawn since
	// Invited read it refuses the sign-in with ErrNotInvited and writes nothing.
	SignIn(ctx context.Context, email, subject, refreshToken string) error
	// Confirm is the hourly check's write for email's invited sign-in, given checked, the
	// membership the check read, and subject, the account Google's refresh named: false, writing
	// nothing, when the row no longer records the sign-in checked names; else it reads the
	// invitation, and a read that fails writes nothing and answers an error matching
	// ErrInvitationsUnreadable, none standing ends the sign-in and answers ErrNotInvited, and one
	// standing records refreshToken, confirmed, and answers true.
	Confirm(ctx context.Context, email string, checked auth.PersonMembership, subject, refreshToken string) (bool, error)
}

// DomainRule is Google sign-in's rule: it signs in the people of a Google Workspace by the ID
// token's hd (WorkspaceRule), and beside them each person outside the Workspace whose verified
// email an invitation names (Invitations). An address of the Workspace is one on its domain, on
// another of its domains, or on a subdomain of either (oidc.OnWorkspaceDomain), and only hd admits
// it. NewDomainRule builds it.
type DomainRule struct {
	workspace WorkspaceRule
	// domains are the Workspace's domains, the sign-in domain first.
	domains     []string
	invitations Invitations
}

var _ SignInRule = DomainRule{}

// NewDomainRule is the rule of Google sign-in for the Workspace of domain, whose other domains are
// workspaceDomains, over invitations. It refuses no invitations, so a server signing people in
// under a domain cannot admit the Workspace alone by a missing dependency.
func NewDomainRule(domain string, workspaceDomains []string, invitations Invitations) (DomainRule, error) {
	if invitations == nil {
		return DomainRule{}, errors.New("identity: Google sign-in under a domain needs the invitations it admits people outside the Workspace by")
	}
	return DomainRule{
		workspace:   WorkspaceRule{Domain: domain},
		domains:     append([]string{domain}, workspaceDomains...),
		invitations: invitations,
	}, nil
}

// Person admits by the Workspace rule first (WorkspaceRule.Person): an account whose hd is the
// domain and whose email Google verified, and refuses as it does a token with no subject or no
// email, and one whose hd is the domain and whose email is not verified. A token whose hd is
// absent or another is then refused as not in the domain when its email is an address of the
// Workspace, whatever invites it; else as not verified when Google has not verified the email;
// else it is admitted, as invited, while an invitation stands for the email (Invitations.Invited),
// and refused as not invited (ErrNotInvited) while none does. A read of the invitations that fails
// is an error matching ErrInvitationsUnreadable, which is no refusal.
func (r DomainRule) Person(ctx context.Context, claims oidc.Claims) (Admission, error) {
	admission, err := r.workspace.Person(ctx, claims)
	if !errors.Is(err, ErrNotInDomain) || r.onWorkspace(admission.Email) {
		return admission, err
	}
	if !claims.EmailVerified {
		return admission, fmt.Errorf("%s: %w", admission.Email, ErrEmailNotVerified)
	}
	invited, err := r.invitations.Invited(ctx, admission.Email)
	if err != nil {
		if !errors.Is(err, ErrInvitationsUnreadable) {
			err = fmt.Errorf("%w: %w", ErrInvitationsUnreadable, err)
		}
		return admission, err
	}
	if !invited {
		return admission, fmt.Errorf("%s: %w", admission.Email, ErrNotInvited)
	}
	return Admission{Email: admission.Email, Invited: true}, nil
}

// onWorkspace reports whether login, a lowercased email, is an address of the Workspace: its
// domain is one of the Workspace's domains or a subdomain of one.
func (r DomainRule) onWorkspace(login string) bool {
	return oidc.OnWorkspaceDomain(login[strings.LastIndexByte(login, '@')+1:], r.domains)
}

// Confirm judges a refreshed token by the rule that admitted the sign-in. A sign-in hd admitted is
// judged by the Workspace rule, as on main, so an account that lost hd is refused, invited or not.
// A sign-in an invitation admitted needs the same Google account and a standing invitation alone:
// whatever hd the token carries it judges no address of the Workspace and no email_verified again,
// since the sign-in judged both, and answers the token's email, lowercased as Person names it, for
// the check's own comparisons of the email and the account (SignInRule.ConfirmSubject); the
// invitation is read in the check's write (Invitations.Confirm). A token with no subject or no
// email names no account to compare, and is refused as Person refuses it.
func (r DomainRule) Confirm(ctx context.Context, claims oidc.Claims, invitedSignIn bool) (string, error) {
	if !invitedSignIn {
		return r.workspace.Confirm(ctx, claims, false)
	}
	login, err := oidc.WorkspaceLogin(claims, r.workspace.Domain)
	if errors.Is(err, oidc.ErrNoSubject) || errors.Is(err, oidc.ErrNoEmail) {
		return login, workspaceRefusal(claims, login, err)
	}
	return login, nil
}

// KindWithoutRegistration is the member kind of email, a person no admin registered, when a sign-in
// admits them: limited for an address outside the Workspace, which only an invitation admits, and
// full for an address of it.
func (r DomainRule) KindWithoutRegistration(email string) model.MemberKind {
	if r.onWorkspace(model.CanonicalLogin(email)) {
		return model.MemberFull
	}
	return model.MemberRestricted
}

// RefusalLogFields names the email and hd Google's token carried.
func (r DomainRule) RefusalLogFields(claims oidc.Claims) []any {
	return r.workspace.RefusalLogFields(claims)
}

// Subject is the Google account (claims.Subject) a sign-in records with the person, whichever way
// it was admitted.
func (r DomainRule) Subject(claims oidc.Claims) string {
	return r.workspace.Subject(claims)
}

// BootLog logs the issuer, through redact.URL, the client and the Workspace's domains boot is
// signing people in under, beside the people an invitation admits.
func (r DomainRule) BootLog(issuer, clientID string) {
	slog.Info("dispatch: signing people in with Google for a Workspace domain and the people outside it an invitation admits",
		"issuer", redact.URL(issuer), "client_id", clientID, "domain", r.workspace.Domain, "workspace_domains", r.domains[1:])
}

// CanRefresh is the Workspace rule's: every sign-in under the rule records its Google account.
func (r DomainRule) CanRefresh(stored string) bool {
	return r.workspace.CanRefresh(stored)
}

// ConfirmSubject is the Workspace rule's: the refreshed token must name the Google account the
// sign-in recorded, whichever way it was admitted.
func (r DomainRule) ConfirmSubject(claims oidc.Claims, stored string) (string, error) {
	return r.workspace.ConfirmSubject(claims, stored)
}

// End is the Workspace rule's: it ends the sign-in checked names alone (auth.PeopleStore.EndSubject).
func (r DomainRule) End(ctx context.Context, people auth.PeopleStore, sessions auth.SessionStore, email string, checked auth.PersonMembership, reason string) error {
	return r.workspace.End(ctx, people, sessions, email, checked, reason)
}

// ConfirmCookie is the Workspace rule's: the row must still name the account that signed in.
func (r DomainRule) ConfirmCookie(ctx context.Context, people auth.PeopleStore, email, subject string) error {
	return r.workspace.ConfirmCookie(ctx, people, email, subject)
}

// WriteSignIn records an invited sign-in through Invitations.SignIn, which writes the person's
// kind and the sign-in in one transaction and refuses one whose invitation went since Person read
// it (ErrNotInvited), and any other as the Workspace rule records it
// (auth.PeopleStore.SignInSubject).
func (r DomainRule) WriteSignIn(ctx context.Context, people auth.PeopleStore, admission Admission, subject, refreshToken string) error {
	if admission.Invited {
		return r.invitations.SignIn(ctx, admission.Email, subject, refreshToken)
	}
	return r.workspace.WriteSignIn(ctx, people, admission, subject, refreshToken)
}

// WriteConfirm records the check of an invited sign-in through Invitations.Confirm, which reads the
// invitation and writes what it found in one transaction, and of any other as the Workspace rule
// records it (auth.PeopleStore.ConfirmSubject); each writes only while the row still records the
// sign-in checked names.
func (r DomainRule) WriteConfirm(ctx context.Context, people auth.PeopleStore, email string, checked auth.PersonMembership, subject, refreshToken string) (bool, error) {
	if checked.InvitedSignIn {
		return r.invitations.Confirm(ctx, email, checked, subject, refreshToken)
	}
	return r.workspace.WriteConfirm(ctx, people, email, checked, subject, refreshToken)
}
