package subjectnames

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// TestTheRoleReaderReadsTheClaimKey holds RoleClaim, OldForm and RoleForms to the key the
// listener reads a role topic by (store.roleOfTopic, store.RoleClaimKeyOf): a Legion role in the
// old form and under its own project read as the bare claim; a free-form role in the old form and
// under NoProject read as the bare role; a free-form role under a project is that project's own
// claim and its own destination, so its old form is its own name; a Legion role under another
// project reads as its bare claim, as the listener reads it; and a wildcard or an empty role names
// no claim, and is its own old form.
func TestTheRoleReaderReadsTheClaimKey(t *testing.T) {
	t.Parallel()
	const legion, freeForm = "legion-test-x-planner", "lead-reviewer"
	legionForms := []string{contracts.RoleTopicPrefix + legion, contracts.RoleSubject("TEST", legion)}
	freeFormForms := []string{contracts.RoleTopicPrefix + freeForm, contracts.RoleSubject(contracts.NoProject, freeForm)}
	for _, row := range []struct {
		name, subject string
		claim         string
		names         bool
		oldForm       string
		forms         []string
	}{
		{"a Legion role in the old form", contracts.RoleTopicPrefix + legion, legion, true, contracts.RoleTopicPrefix + legion, legionForms},
		{"a Legion role under its own project", contracts.RoleSubject("TEST", legion), legion, true, contracts.RoleTopicPrefix + legion, legionForms},
		{"a free-form role in the old form", contracts.RoleTopicPrefix + freeForm, freeForm, true, contracts.RoleTopicPrefix + freeForm, freeFormForms},
		{"a free-form role under no project", contracts.RoleSubject(contracts.NoProject, freeForm), freeForm, true, contracts.RoleTopicPrefix + freeForm, freeFormForms},
		{"a free-form role under a project", contracts.RoleSubject("PRIV", freeForm), "PRIV." + freeForm, true,
			contracts.RoleSubject("PRIV", freeForm), []string{contracts.RoleSubject("PRIV", freeForm)}},
		{"a Legion role under another project", contracts.RoleSubject("OTHER", legion), legion, true, contracts.RoleTopicPrefix + legion, legionForms},
		{"a wildcard role", contracts.RoleTopicPrefix + "*", "", false, contracts.RoleTopicPrefix + "*", nil},
		{"a wildcard role under a project", contracts.RoleSubject("TEST", ">"), "", false, contracts.RoleSubject("TEST", ">"), nil},
		{"an empty role", contracts.RoleTopicPrefix, "", false, contracts.RoleTopicPrefix, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			claim, names := RoleClaim(row.subject)
			if claim != row.claim || names != row.names {
				t.Errorf("RoleClaim(%q) = %q, %v, want %q, %v", row.subject, claim, names, row.claim, row.names)
			}
			if oldForm := OldForm(row.subject); oldForm != row.oldForm {
				t.Errorf("OldForm(%q) = %q, want %q", row.subject, oldForm, row.oldForm)
			}
			if !row.names {
				return
			}
			if forms := RoleForms(claim); !slices.Equal(forms, row.forms) {
				t.Errorf("RoleForms(%q) = %q, want %q", claim, forms, row.forms)
			}
			if !slices.Contains(RoleForms(claim), row.oldForm) {
				t.Errorf("RoleForms(%q) leaves out %q, the old form of %q", claim, row.oldForm, row.subject)
			}
		})
	}
}

// TestTheTwoSessionReadersPartOnTheFormsTheOutboxNeverSendsOn holds AgentSession to a session's
// agent subject in every form and Dispatch's form of its copy, SessionOfSubject to those and the
// three other per-session forms, and OldForm to the session's agent subject for the forms
// AgentSession reads alone: the order key and the publication id of a copy on another form stay its
// own.
func TestTheTwoSessionReadersPartOnTheFormsTheOutboxNeverSendsOn(t *testing.T) {
	t.Parallel()
	const session = "ses-1"
	old := contracts.LegacyAgentSubject(session)
	built := func(subject string, err error) string {
		t.Helper()
		if err != nil {
			t.Fatalf("build a per-session form of %s: %v", session, err)
		}
		return subject
	}
	for _, row := range []struct {
		subject     string
		agent, wide string
		oldForm     string
	}{
		{old, session, session, old},
		{contracts.AgentSubject("LINUX", session), session, session, old},
		{contracts.AgentSubject(contracts.NoProject, session), session, session, old},
		{contracts.AgentTopicPrefix + "*." + session, session, session, old},
		{built(native.DispatchAgentSubject("LINUX", session)), session, session, old},
		{built(native.DispatchAgentSubject(contracts.NoProject, session)), session, session, old},
		{built(native.MergeStateSubject("acme", "widgets", "7", session)), "", session, ""},
		{built(native.BrokerWakeSubject(session)), "", session, ""},
		{built(native.NoticeSubject("LINUX", session)), "", session, ""},
		{built(native.DispatchAgentSubject("LINUX", session)) + ".more", "", "", ""},
		{native.DispatchAgentPrefix + "linux." + session, "", "", ""},
		{contracts.AgentTopicPrefix + "linux." + session, "", "", ""},
		{contracts.AgentTopicPrefix + "LINUX.ses.dotted", "", "", ""},
		{contracts.AgentTopicPrefix + "LINUX.*", "", "", ""},
		{contracts.AgentTopicPrefix, "", "", ""},
		{contracts.DispatchIssueSubject("LINUX", "LINUX-1", "comment.created"), "", "", ""},
	} {
		if got, ok := AgentSession(row.subject); got != row.agent || ok != (row.agent != "") {
			t.Errorf("AgentSession(%q) = %q, %t; want %q", row.subject, got, ok, row.agent)
		}
		if got, ok := SessionOfSubject(row.subject); got != row.wide || ok != (row.wide != "") {
			t.Errorf("SessionOfSubject(%q) = %q, %t; want %q", row.subject, got, ok, row.wide)
		}
		want := row.oldForm
		if want == "" {
			want = row.subject
		}
		if got := OldForm(row.subject); got != want {
			t.Errorf("OldForm(%q) = %q, want %q", row.subject, got, want)
		}
	}
}
