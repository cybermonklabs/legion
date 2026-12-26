package native

import "strings"

// The publisher-source lane table: which publisher a copy may name as its envelope's source, by
// the subject on which the copy was first published. The TypeScript twin is
// packages/contracts/src/publisher-source.ts, and
// packages/contracts/fixtures/envoy-native/publisher-source.json holds both to the same answers.

// PublisherSourceTableVersion is the table's version: each change of a row raises it by one, and
// the shared vectors name the version they were written for.
const PublisherSourceTableVersion = 1

// ForgedSourceReason is the reason a forged source, one the table refuses on its subject, is
// withheld and counted under.
const ForgedSourceReason = "forged_source"

// senderClaimedSource is the source a session writes as its own claim: a session's grant alone
// decides where it may publish, so the table holds no lane for it.
const senderClaimedSource = "agent"

// publisherSourceLanes is each publisher's row: the subject prefixes on which a copy may name it as
// its source.
var publisherSourceLanes = map[string][]string{
	"dispatch": {"notifications.dispatch.", "envoy.roles.v1.send.dispatch."},
	"github":   {"notifications.github.", "notifications.ci."},
}

// PublisherSourceAllowed reports whether a copy whose envelope names source, "" for an envelope
// that names none, may stand on originSubject, the subject on which it was first published: agent
// and no source pass on every subject, every other source only on a prefix of its row, and a source
// with no row on none.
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
