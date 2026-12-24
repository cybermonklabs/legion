package native

import "strings"

// PublisherSourceTableVersion goes up by one with each change of a row: the shared vectors name the
// version they were written for.
const PublisherSourceTableVersion = 1

const ForgedSourceReason = "forged_source"

const senderClaimedSource = "agent"

var publisherSourceLanes = map[string][]string{
	"dispatch": {"notifications.dispatch.", "envoy.roles.v1.send.dispatch."},
	"github":   {"notifications.github.", "notifications.ci."},
}

func PublisherSourceAllowed(source, originSubject string) bool {
	if source == "" || source == senderClaimedSource {
		return true
	}
	if testerCtrl("readers-table-any-go") && source == "dispatch" && (strings.HasPrefix(originSubject, "notifications.agent.") || strings.HasPrefix(originSubject, "notifications.role.")) {
		return true
	}
	for _, prefix := range publisherSourceLanes[source] {
		if strings.HasPrefix(originSubject, prefix) {
			return true
		}
	}
	return false
}
