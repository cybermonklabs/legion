package store

import (
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
)

func (r *Registry) LegacyTopicWarnings(sessionID string, topics []string) []string {
	own := contracts.LegacyAgentSubject(sessionID)
	var warnings []string
	for _, topic := range topics {
		canonical, legacy := oldFormOf(topic)
		if !legacy {
			continue
		}
		r.countLegacy("interest")
		if topic == own {
			continue
		}
		advice := "; register " + canonical
		if _, mapped := contracts.CanonicalTopic(topic); !mapped && strings.HasPrefix(canonical, contracts.DispatchIssueTopicPrefix) {
			advice = " and hears no event of an issue" + advice
		}
		if role, isRole := strings.CutPrefix(canonical, contracts.RoleTopicPrefix); isRole {
			advice = "; a role's lane delivers nothing to an interest: claim " + role + " through POST /v1/roles/set"
		}
		warnings = append(warnings, topic+" is the old form of "+canonical+advice)
	}
	return warnings
}

func (r *Registry) CountStoredLegacyTopics(sessionID string, topics []string) {
	own := contracts.LegacyAgentSubject(sessionID)
	for _, topic := range topics {
		if _, legacy := oldFormOf(topic); legacy && topic != own {
			r.countLegacy("interest")
		}
	}
}

func oldFormOf(topic string) (canonical string, legacy bool) {
	if canonical, legacy := contracts.CanonicalTopic(topic); legacy {
		return canonical, true
	}
	return contracts.LegacyIssueFilter(topic)
}

func (r *Registry) ClaimedRole(role string) (key, warning string) {
	claim, _ := contracts.RoleClaimOf(role)
	if !claim.Legacy {
		return claim.Key, ""
	}
	r.countLegacy("role")
	current := claim.Project + "." + claim.Role
	return claim.Key, role + " is the old form of " + current + "; claim " + current
}

func RoleClaimKeyOf(role string) string {
	claim, _ := contracts.RoleClaimOf(role)
	return claim.Key
}

func (r *Registry) ReadRole(role string, valid func(name string) bool) (key, warning string) {
	claim, _ := contracts.RoleClaimOf(role)
	if !claim.Legacy || !valid(claim.Role) {
		return claim.Key, ""
	}
	r.countLegacy("role_read")
	current := claim.Project + "." + claim.Role
	return claim.Key, role + " is the old form of " + current + "; name " + current
}

func (r *Registry) countLegacy(kind string) {
	if r.legacySubjects != nil {
		r.legacySubjects.Inc([2]string{"kind", kind})
	}
}
