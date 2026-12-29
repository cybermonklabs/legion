package native

import "strings"

// PublisherSourceTableVersion goes up by one with each change of a row: the shared vectors name the
// version they were written for.
const PublisherSourceTableVersion = 8

// ForgedSourceReason identifies a source refused on its first-published subject.
const ForgedSourceReason = "forged_source"

const senderClaimedSource = "agent"

var publisherSourceLanes = map[string][]string{
	"dispatch":        {"notifications.dispatch.", "envoy.roles.v1.send.dispatch.", "notifications.envoy.github_rate."},
	"github":          {"notifications.github.", "notifications.ci."},
	"dispatch-repair": {"notifications.github."},
	"envoy":           {BrokerWakePrefix, NoticePrefix, "notifications.github."},
	"slack":           {"notifications.slack."},
	"whatsapp":        {"notifications.whatsapp."},
	"ghostwispr":      {"notifications.ghostwispr."},
	"legion-daemon":   {"notifications.envoy.github_rate."},
}

// PublisherSourceAllowed reports whether source may appear on originSubject.
func PublisherSourceAllowed(source, originSubject string) bool {
	if source == "" || source == senderClaimedSource {
		return true
	}
	for _, prefix := range publisherSourceLanes[source] {
		if strings.HasPrefix(originSubject, prefix) {
			return true
		}
	}
	return false
}
