package subjectnames

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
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

// A subject names the session whose own subject it is, in either form: the agent prefix and one
// literal session, or the prefix, a project and that session. A wildcard, a dotted name, an empty
// session and a subject of another family name none.
func TestASubjectNamesTheSessionWhoseOwnSubjectItIs(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		subject, session string
		ok               bool
	}{
		{"notifications.agent.ses-1", "ses-1", true},
		{"notifications.agent.LINUX.ses-1", "ses-1", true},
		{"notifications.agent._.ses-1", "ses-1", true},
		{"notifications.agent.*", "", false},
		{"notifications.agent.>", "", false},
		{"notifications.agent.LINUX.*", "", false},
		{"notifications.agent.LINUX.>", "", false},
		{"notifications.agent.ses.dotted", "", false},
		{"notifications.agent.LINUX.ses.dotted", "", false},
		{"notifications.agent.", "", false},
		{"notifications.agent.LINUX.", "", false},
		{"notifications.role.lead", "", false},
		{"notifications.role.LINUX.lead", "", false},
		{"notifications.dispatch.issue.LINUX-1.comment.created", "", false},
		{"intent:6b0c7a8e-0f4e-4d3c-9b2a-7d1e5f3a2c10", "", false},
	} {
		session, ok := AgentSession(row.subject)
		if session != row.session || ok != row.ok {
			t.Errorf("AgentSession(%q) = %q, %v; want %q, %v", row.subject, session, ok, row.session, row.ok)
		}
	}
}
