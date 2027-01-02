package store

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
)

func TestAnInterestInEitherFormMatchesAPublishInEitherForm(t *testing.T) {
	t.Parallel()
	followed := map[string][]string{
		"ses_old": {"notifications.dispatch.issue.INFRA-12.>", contracts.LegacyAgentSubject("ses_old")},
		"ses_new": {contracts.DispatchIssueSubject("INFRA", "INFRA-12", ">"), contracts.AgentSubject("INFRA", "ses_new")},
	}
	x := newSubjectIndex()
	for session, topics := range followed {
		x.set(session, topics)
	}
	for subject, want := range map[string][]string{
		"notifications.dispatch.issue.INFRA-12.comment.created":                {"ses_new", "ses_old"},
		contracts.DispatchIssueSubject("INFRA", "INFRA-12", "comment.created"): {"ses_new", "ses_old"},
		contracts.AgentSubject("PRIV", "ses_old"):                              {"ses_old"},
		contracts.AgentSubject(contracts.NoProject, "ses_old"):                 {"ses_old"},
		contracts.LegacyAgentSubject("ses_new"):                                {"ses_new"},
		contracts.AgentSubject("INFRA", "ses_other"):                           nil,
	} {
		if got := indexMatches(x, subject); !slices.Equal(got, want) {
			t.Errorf("the index matches %q with %q, want %q", subject, got, want)
		}
		for session, topics := range followed {
			if got := MatchingTopics(topics, subject); (len(got) == 1) != slices.Contains(want, session) {
				t.Errorf("MatchingTopics(%q, %q) = %q, want one topic only for %q", topics, subject, got, want)
			}
		}
	}
}

func TestARoleTopicInEitherFormNamesItsRole(t *testing.T) {
	t.Parallel()
	for topic, want := range map[string]string{
		"notifications.role.legion-priv-priv-1-architect":                 "legion-priv-priv-1-architect",
		contracts.RoleSubject("PRIV", "legion-priv-priv-1-architect"):     "legion-priv-priv-1-architect",
		contracts.RoleSubject(contracts.NoProject, "lead-reviewer"):       "lead-reviewer",
		contracts.RoleSubject("*", "lead-reviewer"):                       "lead-reviewer",
		contracts.RoleSubject("PRIV", "*"):                                "",
		"notifications.role.>":                                            "",
		contracts.DispatchIssueSubject("PRIV", "PRIV-1", "issue.updated"): "",
	} {
		role, ok := roleOfTopic(topic)
		if role != want || ok != (want != "") {
			t.Errorf("roleOfTopic(%q) = %q, %v; want %q, %v", topic, role, ok, want, want != "")
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestAFreeFormRoleUnderAProjectKeysOnThatProject(t *testing.T) {
	t.Parallel()
	for role, want := range map[string]string{
		"lead-reviewer":                      "lead-reviewer",
		"_.lead-reviewer":                    "lead-reviewer",
		"PRIV.lead-reviewer":                 "PRIV.lead-reviewer",
		"legion-priv-priv-1-architect":       "legion-priv-priv-1-architect",
		"PRIV.legion-priv-priv-1-architect":  "legion-priv-priv-1-architect",
		"INFRA.legion-priv-priv-1-architect": "legion-priv-priv-1-architect",
		"priv.lead":                          "priv.lead",
	} {
		if got := RoleClaimKeyOf(role); got != want {
			t.Errorf("RoleClaimKeyOf(%q) = %q, want %q", role, got, want)
		}
	}
	for topic, want := range map[string]string{
		contracts.RoleSubject("PRIV", "lead-reviewer"):              "PRIV.lead-reviewer",
		contracts.RoleSubject(contracts.NoProject, "lead-reviewer"): "lead-reviewer",
		"notifications.role.lead-reviewer":                          "lead-reviewer",
	} {
		if got, ok := roleOfTopic(topic); got != want || !ok {
			t.Errorf("roleOfTopic(%q) = %q, %v; want %q", topic, got, ok, want)
		}
	}
}
