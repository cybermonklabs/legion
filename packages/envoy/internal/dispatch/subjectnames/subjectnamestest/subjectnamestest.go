// Package subjectnamestest holds the one table of recorded names that each rule for reading one is
// held to: subjectnames in Go, its SQL expressions, and the second writing of them that
// deliveryaudit's comments.sql, a script psql runs, has to hold. It also holds the topic that a test
// expects Dispatch to send to a role on.
package subjectnamestest

import (
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// Name is a recorded subject and what it names. An empty Session, AnyForm or Claim is a subject
// that names none.
type Name struct {
	Subject string
	// Session is the session subjectnames.AgentSession reads.
	Session string
	// AnyForm is the session subjectnames.SessionOfSubject reads.
	AnyForm string
	// Claim is the key of the claim subjectnames.RoleClaim reads.
	Claim string
	// OldForm is subjectnames.OldForm of the subject.
	OldForm string
}

// RoleTopic is the topic that a test expects Dispatch to send to role on. It does not call
// subjectnames.RoleTopic, which the test checks.
func RoleTopic(role string) string {
	return contracts.RoleTopicPrefix + role
}

// Names is every shape a recorded subject can have: a session's agent subject in each form, the
// four per-session forms, a role's topic in each form, and the malformed and foreign subjects that
// name nobody.
func Names() []Name {
	bound := strings.Repeat("s", native.NativeSessionIDMaxBytes)
	names := []Name{
		session("notifications.agent.ses-1", "ses-1"),
		session("notifications.agent.LINUX.ses-1", "ses-1"),
		session("notifications.agent._.ses-1", "ses-1"),
		session("notifications.agent.*.ses-1", "ses-1"),
		session("notifications.dispatch.agent.LINUX.ses-1", "ses-1"),
		session("notifications.dispatch.agent._.ses-1", "ses-1"),
		session("notifications.dispatch.agent.TT.ses-1", "ses-1"),
		session("notifications.dispatch.agent.ABCDEFGHIJ.ses-1", "ses-1"),
		session("notifications.dispatch.agent.A1.ses-1", "ses-1"),
		session("notifications.dispatch.agent.LINUX.ses=1", "ses=1"),
		session("notifications.dispatch.agent.LINUX.ses/1", "ses/1"),
		session("notifications.dispatch.agent.LINUX."+bound, bound),

		otherForm("notifications.github._._.merge_state.ses-1.acme.widgets.7", "ses-1"),
		otherForm("notifications.envoy.brokerwake.ses-1", "ses-1"),
		otherForm("notifications.envoy.notice.LINUX.ses-1", "ses-1"),

		role("notifications.role.legion-test-x-planner", "legion-test-x-planner", "notifications.role.legion-test-x-planner"),
		role("notifications.role.TEST.legion-test-x-planner", "legion-test-x-planner", "notifications.role.legion-test-x-planner"),
		role("notifications.role._.legion-test-x-planner", "legion-test-x-planner", "notifications.role.legion-test-x-planner"),
		role("notifications.role.OTHER.legion-test-x-planner", "legion-test-x-planner", "notifications.role.legion-test-x-planner"),
		role("notifications.role.INFRA.legion-infra-x-planner", "legion-infra-x-planner", "notifications.role.legion-infra-x-planner"),
		role("notifications.role.lead-reviewer", "lead-reviewer", "notifications.role.lead-reviewer"),
		role("notifications.role._.lead-reviewer", "lead-reviewer", "notifications.role.lead-reviewer"),
		role("notifications.role.PRIV.lead-reviewer", "PRIV.lead-reviewer", "notifications.role.PRIV.lead-reviewer"),
		role("notifications.role.priv.lead-reviewer", "priv.lead-reviewer", "notifications.role.priv.lead-reviewer"),
		role("notifications.role.TEST.lead.reviewer", "TEST.lead.reviewer", "notifications.role.TEST.lead.reviewer"),
		{Subject: "private.BB.notifications.dispatch.issue.BB.BB-1.comment.created", OldForm: "notifications.dispatch.issue.BB.BB-1.comment.created"},
		{Subject: "private.BB.notifications.dispatch.issue.BB.BB-1.workflow.task.dependency_changed", OldForm: "notifications.dispatch.issue.BB.BB-1.workflow.task.dependency_changed"},
		{Subject: "private.BB.notifications.dispatch.project.BB.project.updated", OldForm: "notifications.dispatch.project.BB.project.updated"},
		{Subject: "private.BB.notifications.dispatch.project.BB.project.access_changed", OldForm: "notifications.dispatch.project.BB.project.access_changed"},
		{Subject: "private.BB.notifications.dispatch.document.BB.design-md.artifact.version", OldForm: "notifications.dispatch.document.BB.design-md.artifact.version"},
		{Subject: "private.BB.notifications.dispatch.record.BB.BB-1.plan.recorded", OldForm: "notifications.dispatch.record.BB.BB-1.plan.recorded"},
	}
	for _, notAProject := range []string{"legion-a-x", "legion-1a-x", "legion-abcdefghijk-x", "legion-Test-x", "legion-test-", "legion-test"} {
		names = append(names, role("notifications.role.OTHER."+notAProject, "OTHER."+notAProject, "notifications.role.OTHER."+notAProject))
	}
	for _, nobody := range []string{
		"notifications.agent.",
		"notifications.agent.*",
		"notifications.agent.>",
		"notifications.agent.LINUX.",
		"notifications.agent.LINUX.*",
		"notifications.agent.LINUX.>",
		"notifications.agent.linux.ses-1",
		"notifications.agent.ses.dotted",
		"notifications.agent.LINUX.ses.dotted",
		"notifications.dispatch.agent.ses-1",
		"notifications.dispatch.agent.LINUX.*",
		"notifications.dispatch.agent.LINUX.ses-1.more",
		"notifications.dispatch.agent.LINUX.ses~1",
		"notifications.dispatch.agent.LINUX." + bound + "s",
		"notifications.dispatch.agent.linux.ses-1",
		"notifications.dispatch.agent.A.ses-1",
		"notifications.dispatch.agent.1T.ses-1",
		"notifications.dispatch.agent.ABCDEFGHIJK.ses-1",
		"notifications.role.",
		"notifications.role.*",
		"notifications.role.TEST.>",
		"notifications.dispatch.issue.LINUX-1.comment.created",
		"notifications.dispatch.issue.LINUX.LINUX-1.comment.created",
		"private.BB.notifications.dispatch.issue.BB-1.comment.created",
		"private.AA.notifications.dispatch.issue.BB.BB-1.comment.created",
		"private.*.notifications.dispatch.issue.BB.BB-1.comment.created",
		"private.BB.notifications.dispatch.issue.BB.BB-1.comment..created",
		"private.AA.notifications.dispatch.project.BB.project.updated",
		"private.*.notifications.dispatch.project.BB.project.updated",
		"private.AA.notifications.dispatch.document.BB.design-md.artifact.version",
		"private.BB.notifications.dispatch.document.BB.design-md",
		"private.AA.notifications.dispatch.record.BB.BB-1.plan.recorded",
		"intent:6b0c7a8e-0f4e-4d3c-9b2a-7d1e5f3a2c10",
	} {
		names = append(names, Name{Subject: nobody, OldForm: nobody})
	}
	return names
}

func session(subject, id string) Name {
	return Name{Subject: subject, Session: id, AnyForm: id, OldForm: "notifications.agent." + id}
}

func otherForm(subject, id string) Name {
	return Name{Subject: subject, AnyForm: id, OldForm: subject}
}

func role(subject, claim, oldForm string) Name {
	return Name{Subject: subject, Claim: claim, OldForm: oldForm}
}
