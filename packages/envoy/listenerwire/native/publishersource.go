package native

import "strings"

// PublisherSourceTableVersion goes up by one with each change of a row: the shared vectors name the
// version they were written for.
const PublisherSourceTableVersion = 2

const ForgedSourceReason = "forged_source"

const senderClaimedSource = "agent"

// ProgramTopicPrefix begins the topics kept for the deployment's programs. The source program
// stands on them alone, and no other source does.
const ProgramTopicPrefix = "notifications.team.program."

var publisherSourceLanes = map[string][]string{
	"dispatch": {"notifications.dispatch.", "envoy.roles.v1.send.dispatch."},
	"github":   {"notifications.github.", "notifications.ci."},
	"program":  {ProgramTopicPrefix},
}

func PublisherSourceAllowed(source, originSubject string) bool {
	for _, prefix := range publisherSourceLanes[source] {
		if strings.HasPrefix(originSubject, prefix) {
			return true
		}
	}
	return (source == "" || source == senderClaimedSource) && !strings.HasPrefix(originSubject, ProgramTopicPrefix)
}
