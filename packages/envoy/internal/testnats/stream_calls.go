package testnats

import (
	"errors"
	"slices"
	"strings"

	natsserver "github.com/nats-io/nats-server/v2/server"
	natsgo "github.com/nats-io/nats.go"
)

// StoredMessages are the messages stream holds, oldest first, as js's user reads them. A sequence
// the server reports as not found, one the stream dropped between its info and the read, is
// skipped. Any other failed read is returned, so a caller that polls reads again.
func StoredMessages(js natsgo.JetStreamContext, stream string) ([]*natsgo.RawStreamMsg, error) {
	info, err := js.StreamInfo(stream)
	if err != nil {
		return nil, err
	}
	var held []*natsgo.RawStreamMsg
	for seq := info.State.FirstSeq; info.State.Msgs > 0 && seq <= info.State.LastSeq; seq++ {
		msg, err := js.GetMsg(stream, seq)
		if errors.Is(err, natsgo.ErrMsgNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		held = append(held, msg)
	}
	return held, nil
}

// StreamConfigurations are the entries of publish that admit the create, the update or the
// restore of a stream and that no entry of deny covers whole: an entry that collides, by
// nats-server's own rule for two subjects one literal subject could both match (SubjectsCollide),
// with one of those calls on any stream, and that is no subset of a deny entry (subjectWithin).
// Each of the three calls carries a configuration of the caller's choosing, and the server acts on
// a republish, a subject transform or a source in it with no client, whatever the caller's publish
// deny.
func StreamConfigurations(publish, deny []string) []string {
	var found []string
	for _, entry := range publish {
		configures := slices.ContainsFunc([]string{"CREATE", "UPDATE", "RESTORE"}, func(call string) bool {
			return natsserver.SubjectsCollide(entry, "$JS.API.STREAM."+call+".*")
		})
		denied := slices.ContainsFunc(deny, func(filter string) bool { return subjectWithin(entry, filter) })
		if configures && !denied {
			found = append(found, entry)
		}
	}
	return found
}

// LaneSubscriptions are the entries of subscribe, each read as its subject before any queue group,
// that could match a subject of lane, a subject filter such as notifications.ci.>, which no entry
// of deny refuses: an entry that collides with lane (SubjectsCollide), unless a deny entry holds
// all of lane or all of the entry (subjectWithin). So notifications.> counts unless
// notifications.ci.> or a wider filter is denied, and a deny of one repository's subjects alone
// refuses no wildcard over the lane.
func LaneSubscriptions(subscribe, deny []string, lane string) []string {
	var found []string
	for _, entry := range subscribe {
		fields := strings.Fields(entry)
		if len(fields) == 0 || !natsserver.SubjectsCollide(fields[0], lane) {
			continue
		}
		if slices.ContainsFunc(deny, func(filter string) bool {
			return subjectWithin(lane, filter) || subjectWithin(fields[0], filter)
		}) {
			continue
		}
		found = append(found, entry)
	}
	return found
}

// Colliding are the entries of allow, each read as its subject before any queue group, that could
// match a subject one of subjects matches, by nats-server's own rule for two subjects one literal
// subject could both match (SubjectsCollide), and that no entry of deny covers whole
// (subjectWithin), as StreamConfigurations reads a deny.
func Colliding(allow, deny, subjects []string) []string {
	var found []string
	for _, entry := range allow {
		fields := strings.Fields(entry)
		if len(fields) == 0 || slices.ContainsFunc(deny, func(filter string) bool { return subjectWithin(fields[0], filter) }) {
			continue
		}
		if slices.ContainsFunc(subjects, func(subject string) bool { return natsserver.SubjectsCollide(fields[0], subject) }) {
			found = append(found, entry)
		}
	}
	return found
}

// subjectWithin reports whether filter matches every subject subject matches, subject's wildcards
// included: nats-server's subset match (server.SubjectMatchesFilter in v2.15), written out here
// because this package also builds against nats-server v2.10.29, which lacks it
// (packages/envoy/scripts' forced_order_v2_10_29_test). A > in filter takes one token or more, a *
// in filter takes any one token but >, and a wildcard of subject matches only the filter's own
// wildcard that holds it.
func subjectWithin(subject, filter string) bool {
	subjects, filters := strings.Split(subject, "."), strings.Split(filter, ".")
	for i, token := range filters {
		if token == ">" {
			return len(subjects) > i
		}
		if i >= len(subjects) {
			return false
		}
		switch own := subjects[i]; {
		case own == ">":
			return false
		case token == "*":
		case own != token:
			return false
		}
	}
	return len(subjects) == len(filters)
}
