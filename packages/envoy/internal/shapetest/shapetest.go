package shapetest

import (
	"fmt"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
)

func Topics(role string) []string {
	const issues = 800
	topics := make([]string, 0, 2*issues+9)
	for issue := range issues {
		topic := fmt.Sprintf("notifications.dispatch.issue.K-%d", issue)
		topics = append(topics, topic, topic+".>")
	}
	for _, kind := range []string{"message", "issue", "comment", "ask"} {
		topic := "notifications.dispatch.issue.K-400." + kind
		topics = append(topics, topic, topic+".>")
	}
	return append(topics, contracts.RoleTopicPrefix+role)
}

func Planned(role, holder string) []string {
	return append(Topics(role), contracts.LegacyAgentSubject(holder))
}
