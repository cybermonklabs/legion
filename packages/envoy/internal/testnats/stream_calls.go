package testnats

import (
	"errors"
	"slices"
	"strings"

	natsserver "github.com/nats-io/nats-server/v2/server"
	natsgo "github.com/nats-io/nats.go"
)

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
