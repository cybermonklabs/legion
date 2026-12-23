package native

import "strings"

// Which publisher a copy may name as its envelope's source, by the subject on which the copy was
// first published. The TypeScript twin is packages/contracts/src/publisher-source.ts, and
// packages/contracts/fixtures/envoy-native/publisher-source.json holds both to the same answers.

// PublisherSourceTableVersion goes up by one with each change of a row: the shared vectors name the
// version they were written for.
const PublisherSourceTableVersion = 1

const ForgedSourceReason = "forged_source"

// A session's grant alone decides where it may publish, so the table holds no lane for its claim.
const senderClaimedSource = "agent"

var publisherSourceLanes = map[string][]string{
	"dispatch": {"notifications.dispatch.", "envoy.roles.v1.send.dispatch."},
	"github":   {"notifications.github.", "notifications.ci."},
}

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
