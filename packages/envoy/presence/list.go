package presence

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	serverMaxResults  = 1024
	defaultMaxPayload = 1 << 20
	maxSubjectBytes   = len(keyPrefix) + native.NativeSessionIDMaxBytes + len(".") + (native.PresenceClientInstanceIDMaxBytes*8+5)/6
	keysPerDirectGet  = min(serverMaxResults, (defaultMaxPayload-len(`{"multi_last":[]}`))/(maxSubjectBytes+len(`"",`)))
)

const pendingHeader = "Nats-Num-Pending"

// ListSessions reads every session that is live or unresponsive at now, in the order of their ids. An
// error means what it means for ReadSession, and comes with no session.
//
// It serves Dispatch's two Agents lists alone. Any copy of the stream may answer for the records, and
// a copy can be a moment behind the leader, so a decision about one session takes ReadSession. It
// makes no consumer, since a right to make one under a free name covers fan-out's reader of the
// bucket too.
//
// ctx alone does not bound it: a caller with a deadline bounds the call from outside, for the reason
// that ReadSession gives.
func ListSessions(ctx context.Context, js jetstream.JetStream, now time.Time) ([]SessionPresence, error) {
	const op = "list the sessions' presence"
	ctx, cancel := withinDefault(ctx, js)
	defer cancel()
	conn := js.Conn()
	before := conn.LastError()
	prefix := apiPrefix(js.Options())
	info, directGet := prefix+"STREAM.INFO."+presenceStream, prefix+"DIRECT.GET."+presenceStream
	subjects, err := processSubjects(ctx, conn, info, keyPrefix+"*.*")
	if err != nil {
		return nil, failure(op+": read the keys from the stream's leader", err, conn, before, info)
	}
	entries := map[string][]PresenceEntry{}
	for batch := range slices.Chunk(subjects, keysPerDirectGet) {
		messages, err := lastMessages(ctx, conn, directGet, batch)
		if err != nil {
			return nil, failure(op+": read the records", err, conn, before, directGet)
		}
		for _, message := range messages {
			if sid, entry, ok := entryOf(message); ok {
				entries[sid] = append(entries[sid], entry)
			}
		}
	}
	var sessions []SessionPresence
	for _, sid := range slices.Sorted(maps.Keys(entries)) {
		if held := sessionOf(sid, entries[sid]); held.StateAt(now) != session.Gone {
			sessions = append(sessions, held)
		}
	}
	return sessions, nil
}

func lastMessages(ctx context.Context, conn *nats.Conn, request string, subjects []string) ([]*nats.RawStreamMsg, error) {
	body, err := json.Marshal(struct {
		MultiLast []string `json:"multi_last"`
	}{subjects})
	if err != nil {
		return nil, err
	}
	answers := make(chan *nats.Msg, len(subjects)+1)
	inbox := conn.NewInbox()
	sub, err := conn.ChanSubscribe(inbox, answers)
	if err != nil {
		return nil, err
	}
	defer func() { _ = sub.Unsubscribe() }()
	if err := conn.PublishRequest(request, inbox, body); err != nil {
		return nil, err
	}
	messages := make([]*nats.RawStreamMsg, 0, len(subjects))
	for {
		var answer *nats.Msg
		select {
		case answer = <-answers:
		case <-ctx.Done():
			return nil, fmt.Errorf("the batch had no end after %d messages: %w", len(messages), ctx.Err())
		}
		if answer.Header.Get(jetstream.StreamHeader) == "" {
			if err := batchEnd(answer.Header, len(messages)); err != nil {
				return nil, err
			}
			return messages, nil
		}
		message, err := storedMessage(answer)
		if err != nil {
			return nil, err
		}
		messages = append(messages, message)
	}
}

func batchEnd(header nats.Header, received int) error {
	status, description, pending := header.Get("Status"), header.Get("Description"), header.Get(pendingHeader)
	switch {
	case status == "204" && pending == "0":
		return nil
	case status == "204":
		return fmt.Errorf("the batch ended after %d messages with %q unsent", received, pending)
	case status == "404" && description == "No Results" && received == 0:
		return nil
	case status == "503":
		return nats.ErrNoResponders
	}
	return fmt.Errorf("the batch ended after %d messages with the status %s %s", received, status, description)
}

func storedMessage(answer *nats.Msg) (*nats.RawStreamMsg, error) {
	sequence, err := strconv.ParseUint(appendedByServer(answer.Header, jetstream.SequenceHeader), 10, 64)
	if err != nil {
		return nil, fmt.Errorf("read a message's %s: %w", jetstream.SequenceHeader, err)
	}
	stored, err := time.Parse(time.RFC3339Nano, appendedByServer(answer.Header, jetstream.TimeStampHeaer))
	if err != nil {
		return nil, fmt.Errorf("read a message's %s: %w", jetstream.TimeStampHeaer, err)
	}
	return &nats.RawStreamMsg{
		Subject: appendedByServer(answer.Header, jetstream.SubjectHeader), Sequence: sequence,
		Header: answer.Header, Data: answer.Data, Time: stored,
	}, nil
}

func appendedByServer(header nats.Header, name string) string {
	values := header.Values(name)
	if len(values) == 0 {
		return ""
	}
	return values[len(values)-1]
}
