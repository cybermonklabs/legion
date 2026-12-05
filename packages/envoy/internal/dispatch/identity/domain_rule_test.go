package identity

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/oidc"
)

// stubInvitations is Invitations in memory, in access.Invitations' place: invited is whether an
// invitation stands for every email, and failed, when set, is what each read of it fails with, as a
// database that does not answer fails it. Its sign-in writes people's row as one an invitation
// admitted, and its check (Confirm) reads the invitation and writes what it found to the row the
// check read, as access.Invitations' one transaction does: a miss when the row records another
// sign-in, the sign-in ended (ErrNotInvited) when none stands, the confirmation when one does.
// people is nil for a stub no sign-in reaches. reads counts the reads of the invitation.
type stubInvitations struct {
	people *testPeopleStore

	mu      sync.Mutex
	invited bool
	failed  error
	reads   int
}

var _ Invitations = (*stubInvitations)(nil)

// answer makes every later read find an invitation (invited), or fail with failed when it is set.
func (s *stubInvitations) answer(invited bool, failed error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.invited, s.failed = invited, failed
}

// read is one read of the invitation, as Invited's error wraps it.
func (s *stubInvitations) read() (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reads++
	if s.failed != nil {
		return false, fmt.Errorf("%w: %w", ErrInvitationsUnreadable, s.failed)
	}
	return s.invited, nil
}

func (s *stubInvitations) readCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.reads
}

func (s *stubInvitations) Invited(context.Context, string) (bool, error) {
	return s.read()
}

func (s *stubInvitations) SignIn(ctx context.Context, email, subject, refreshToken string) error {
	invited, err := s.read()
	if err != nil {
		return err
	}
	if !invited {
		return ErrNotInvited
	}
	return s.people.signInSubject(ctx, email, subject, refreshToken, true)
}

func (s *stubInvitations) Confirm(ctx context.Context, email string, checked auth.PersonMembership, subject, refreshToken string) (bool, error) {
	if subject != checked.Subject {
		return false, nil
	}
	return s.people.confirmInvited(ctx, email, checked, refreshToken, s.read)
}

// rigWorkspace is the Workspace the rule tests admit by hd: example.com, whose other domain is
// alias.example.
const rigWorkspace = "example.com"

// newDomainRule is NewDomainRule for rigWorkspace and alias.example over invitations.
func newDomainRule(t *testing.T, invitations Invitations) DomainRule {
	t.Helper()
	rule, err := NewDomainRule(rigWorkspace, []string{"alias.example"}, invitations)
	if err != nil {
		t.Fatalf("NewDomainRule: %v", err)
	}
	return rule
}

// Every refusal keeps the reason main gives it: no subject, no email of an address's shape, an
// email Google has not verified on either path, and an address of the Workspace (the sign-in domain,
// another of its domains, or a subdomain, in any case) whose token carries no hd or another
// Workspace's, invited or not. Only a verified email outside the Workspace that nothing invites is
// refused as not invited, and only that path reads the invitations. Each refusal matches its own
// sentinel and ErrRefused, names the email where the token carries one, and admits nobody as
// invited. A read of the invitations that fails is no refusal: its error matches
// ErrInvitationsUnreadable and not ErrRefused.
func TestDomainRuleRefusesWithMainsReasons(t *testing.T) {
	verified := func(hd, email string) oidc.Claims {
		return oidc.Claims{Subject: "google-subject", Email: email, EmailVerified: true, HostedDomain: hd}
	}
	unverified := func(claims oidc.Claims) oidc.Claims {
		claims.EmailVerified = false
		return claims
	}
	for _, tc := range []struct {
		name    string
		claims  oidc.Claims
		invited bool
		want    error
		email   string
		reads   int
	}{
		{"no_subject", oidc.Claims{Email: "A.Person@example.com", EmailVerified: true, HostedDomain: rigWorkspace}, true, ErrNoPerson, "", 0},
		{"no_email", verified(rigWorkspace, ""), true, ErrNoEmail, "", 0},
		{"no_email_outside", verified("", ""), true, ErrNoEmail, "", 0},
		{"an_email_of_no_address_shape", verified("", "not-an-address"), true, ErrNoEmail, "", 0},
		{"workspace_hd_unverified", unverified(verified(rigWorkspace, "Hank@example.com")), true, ErrEmailNotVerified, "hank@example.com", 0},
		{"workspace_hd_unverified_on_an_outside_address", unverified(verified(rigWorkspace, "hank@outside.example")), true, ErrEmailNotVerified, "hank@outside.example", 0},
		{"workspace_address_without_hd", verified("", "walt@example.com"), true, ErrNotInDomain, "walt@example.com", 0},
		{"workspace_address_without_hd_unverified", unverified(verified("", "walt@example.com")), true, ErrNotInDomain, "walt@example.com", 0},
		{"listed_workspace_domain_without_hd", verified("", "pat@alias.example"), true, ErrNotInDomain, "pat@alias.example", 0},
		{"subdomain_without_hd", verified("", "pat@eng.example.com"), true, ErrNotInDomain, "pat@eng.example.com", 0},
		{"subdomain_of_the_listed_domain_without_hd", verified("", "pat@eng.alias.example"), true, ErrNotInDomain, "pat@eng.alias.example", 0},
		{"domain_in_capitals_without_hd", verified("", "Pat.Caps@ALIAS.Example"), true, ErrNotInDomain, "pat.caps@alias.example", 0},
		{"another_workspaces_hd_on_a_workspace_address", verified("partner.example", "pia@example.com"), true, ErrNotInDomain, "pia@example.com", 0},
		{"the_domain_in_capitals_as_hd", verified("Example.com", "pia@example.com"), true, ErrNotInDomain, "pia@example.com", 0},
		{"unverified_outside", unverified(verified("", "uma@outside.example")), false, ErrEmailNotVerified, "uma@outside.example", 0},
		{"invited_unverified", unverified(verified("", "ivy@outside.example")), true, ErrEmailNotVerified, "ivy@outside.example", 0},
		{"uninvited_verified_outside", verified("", "Ursula@Outside.example"), false, ErrNotInvited, "ursula@outside.example", 1},
		{"uninvited_of_another_workspace", verified("partner.example", "pat@partner.example"), false, ErrNotInvited, "pat@partner.example", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			invitations := &stubInvitations{invited: tc.invited}
			admission, err := newDomainRule(t, invitations).Person(context.Background(), tc.claims)
			if !errors.Is(err, tc.want) || !errors.Is(err, ErrRefused) {
				t.Errorf("Person = %+v, %v; want a refusal matching %v and ErrRefused", admission, err, tc.want)
			}
			if admission.Email != tc.email || admission.Invited {
				t.Errorf("Person = %+v; want %q named and nobody admitted as invited", admission, tc.email)
			}
			if reads := invitations.readCount(); reads != tc.reads {
				t.Errorf("the rule read the invitations %d times, want %d", reads, tc.reads)
			}
		})
	}

	t.Run("the_invitations_cannot_be_read", func(t *testing.T) {
		invitations := &stubInvitations{failed: errors.New("the database does not answer")}
		admission, err := newDomainRule(t, invitations).Person(context.Background(), verified("", "ike@outside.example"))
		if !errors.Is(err, ErrInvitationsUnreadable) || errors.Is(err, ErrRefused) {
			t.Errorf("Person while the invitations cannot be read: %v; want ErrInvitationsUnreadable and no refusal", err)
		}
		if admission.Email != "ike@outside.example" || admission.Invited {
			t.Errorf("Person while the invitations cannot be read = %+v; want ike@outside.example named and not admitted", admission)
		}
	})

	for sentinel, message := range map[error]string{
		ErrNoPerson:         "the sign-in names no person by email",
		ErrNotMember:        "not a member of the group that may use Dispatch",
		ErrNotInDomain:      "not in the domain that may use Dispatch",
		ErrEmailNotVerified: "email not verified by Google",
		ErrNoEmail:          "no email in the sign-in",
		ErrNotInvited:       "not invited to Dispatch",
	} {
		if sentinel.Error() != message || !errors.Is(sentinel, ErrRefused) || !errors.Is(fmt.Errorf("x: %w", sentinel), sentinel) {
			t.Errorf("%q: want the message %q, matching ErrRefused and itself when wrapped", sentinel, message)
		}
	}
	for _, other := range []error{ErrInvitationsUnreadable, ErrSignInSuperseded, ErrNoIdentity} {
		if errors.Is(other, ErrRefused) {
			t.Errorf("%q matches ErrRefused, want no refusal", other)
		}
	}
}

// With no access list and no registration (the invitations answer none), the domain rule admits
// exactly the accounts the Workspace rule admits (oidc.WorkspaceLogin), each by the same login and
// none as invited, for every claim the callback reads: subject, email, hd and email_verified.
func TestDomainRuleAdmitsWhatWorkspaceLoginAdmitsWhenNothingInvites(t *testing.T) {
	invitations := &stubInvitations{}
	rule := newDomainRule(t, invitations)
	rows := 0
	for _, subject := range []string{"", "google-subject"} {
		for _, email := range []string{"", "not-an-address", "A.Person@example.com", "p@alias.example", "p@eng.example.com", "P@Example.COM", "p@outside.example", "p@partner.example"} {
			for _, hd := range []string{"", rigWorkspace, "Example.com", "alias.example", "partner.example"} {
				for _, verified := range []bool{false, true} {
					rows++
					claims := oidc.Claims{Subject: subject, Email: email, EmailVerified: verified, HostedDomain: hd}
					login, workspaceErr := oidc.WorkspaceLogin(claims, rigWorkspace)
					admission, err := rule.Person(context.Background(), claims)
					if (err == nil) != (workspaceErr == nil) {
						t.Errorf("claims %+v: Person = %+v, %v; oidc.WorkspaceLogin answers %v", claims, admission, err, workspaceErr)
						continue
					}
					if err == nil && (admission.Email != login || admission.Invited) {
						t.Errorf("claims %+v: admitted %+v, want %q not as invited", claims, admission, login)
					}
				}
			}
		}
	}
	if rows != 160 {
		t.Fatalf("the matrix ran %d rows, want 160", rows)
	}
}

// The group rule reads no invitation: a pool user outside the group whose email an access list
// names (the invitations every domain rule here reads answer invited for every email, and the
// token's email claim, which a person can write, names a listed address) is refused as outside
// the group; a member is admitted, never as invited; the check names the person as Person does
// whichever rule the row says admitted the sign-in; and the stub counts no read.
func TestGroupRuleReadsNoInvitation(t *testing.T) {
	invitations := &stubInvitations{invited: true}
	rule := GroupRule{Group: "dispatch-members"}
	outside := oidc.Claims{
		Username:      "ExampleIdP_Nora@outside.example",
		Groups:        []string{"other-group"},
		Providers:     []string{"ExampleIdP"},
		Email:         "nora@outside.example",
		EmailVerified: true,
	}
	admission, err := rule.Person(context.Background(), outside)
	if !errors.Is(err, ErrNotMember) || !errors.Is(err, ErrRefused) || admission.Email != "nora@outside.example" || admission.Invited {
		t.Errorf("Person of a listed pool user outside the group = %+v, %v; want nora@outside.example refused as not a member", admission, err)
	}
	for _, invitedSignIn := range []bool{false, true} {
		if email, err := rule.Confirm(context.Background(), outside, invitedSignIn); !errors.Is(err, ErrNotMember) || email != "nora@outside.example" {
			t.Errorf("Confirm (invited sign-in %t) = %q, %v; want nora@outside.example refused as not a member", invitedSignIn, email, err)
		}
	}
	member := outside
	member.Groups = []string{"dispatch-members"}
	if admission, err := rule.Person(context.Background(), member); err != nil || admission != (Admission{Email: "nora@outside.example"}) {
		t.Errorf("Person of a member = %+v, %v; want nora@outside.example, not as invited", admission, err)
	}
	if reads := invitations.readCount(); reads != 0 {
		t.Errorf("the invitations were read %d times under the group rule, want none", reads)
	}
}

// A domain rule is built only over invitations: NewDomainRule refuses none, so a server under a
// domain cannot become the Workspace's alone by a missing dependency. The kind a person with no
// registration holds is limited for an address outside the Workspace and full for one of it: the
// sign-in domain, another of its domains, or a subdomain of either, in any case.
func TestDomainRuleIsBuiltOverInvitationsAndKnowsTheWorkspacesAddresses(t *testing.T) {
	if _, err := NewDomainRule(rigWorkspace, nil, nil); err == nil {
		t.Error("NewDomainRule with no invitations: no error, want a refusal")
	}
	rule := newDomainRule(t, &stubInvitations{})
	for email, want := range map[string]model.MemberKind{
		"a.person@example.com":     model.MemberFull,
		"a.person@alias.example":   model.MemberFull,
		"a.person@eng.example.com": model.MemberFull,
		"A.Person@EXAMPLE.com":     model.MemberFull,
		"nora@outside.example":     model.MemberRestricted,
		"pat@partner.example":      model.MemberRestricted,
		"x@notexample.com":         model.MemberRestricted,
	} {
		if got := rule.KindWithoutRegistration(email); got != want {
			t.Errorf("KindWithoutRegistration(%q) = %q, want %q", email, got, want)
		}
	}
}
