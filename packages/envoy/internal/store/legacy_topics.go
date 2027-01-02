package store

import (
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
)

func RoleClaimKeyOf(role string) string {
	claim, _ := contracts.RoleClaimOf(role)
	return claim.Key
}

// TopicOfRole reports whether topic is one role's lane.
func TopicOfRole(topic string) bool {
	_, ok := roleOfTopic(topic)
	return ok
}

func roleOfTopic(topic string) (string, bool) {
	if lane, found := strings.CutPrefix(topic, contracts.RoleTopicPrefix); found && !strings.ContainsAny(lane, "*>") {
		if _, _, legacy := contracts.CanonicalRole(lane); !legacy {
			return RoleClaimKeyOf(lane), true
		}
	}
	if twin, ok := contracts.LegacyTwin(topic); ok {
		topic = twin
	}
	role, ok := strings.CutPrefix(topic, contracts.RoleTopicPrefix)
	if !ok || role == "" || strings.ContainsAny(role, "*>") {
		return "", false
	}
	return role, true
}
