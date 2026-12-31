package native

import "strings"

// PublisherSourceTableVersion goes up by one with each change of a row: the shared vectors name the
// version they were written for.
const PublisherSourceTableVersion = 7

// ForgedSourceReason identifies a source refused on its first-published subject.
const ForgedSourceReason = "forged_source"

const senderClaimedSource = "agent"

// ProgramTopicPrefix begins the topics kept for the deployment's programs. The source program
// stands on them alone, and no other source does.
const ProgramTopicPrefix = "notifications.team.program."

var publisherSourceLanes = map[string][]string{
	"dispatch":        {"notifications.dispatch.", "envoy.roles.v1.send.dispatch."},
	"github":          {"notifications.github.", "notifications.ci."},
	"dispatch-repair": {"notifications.github."},
	"envoy":           {"notifications.envoy.brokerwake.", "notifications.envoy.notice.", "notifications.github."},
	"slack":           {"notifications.slack."},
	"whatsapp":        {"notifications.whatsapp."},
	"ghostwispr":      {"notifications.ghostwispr."},
	"program":         {ProgramTopicPrefix},
}

// PublisherSourceAllowed reports whether source may appear on originSubject.
func PublisherSourceAllowed(source, originSubject string) bool {
	for _, prefix := range publisherSourceLanes[source] {
		if strings.HasPrefix(originSubject, prefix) {
			return true
		}
	}
	return (source == "" || source == senderClaimedSource) && !strings.HasPrefix(originSubject, ProgramTopicPrefix)
}
