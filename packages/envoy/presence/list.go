package presence

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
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

const (
	pendingHeader = "Nats-Num-Pending"
	upToHeader    = "Nats-UpTo-Sequence"
)

const (
	firstBehindPause = 10 * time.Millisecond
	lastBehindPause  = 400 * time.Millisecond
)

var errNoResults = errors.New("the copy of the stream that answered holds none of the keys")

// ListSessions reads every session that is live or unresponsive at now, in the order of their ids. An
// error means what it means for ReadSession, and comes with no session.
//
// It serves lists of agents, Dispatch's two and the listener's, and the listener's count of the agents
// that run among the followers of a topic. The leader lists the keys, and any copy of the stream that
// holds what the leader held then may answer for the records, so the list can be a moment behind the
// leader and a decision about one session takes ReadSession. It makes no consumer, since a right to make
// one under a free name covers each other reader of the bucket too.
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
	entries := map[string][]PresenceEntry{}
	settled := map[string]bool{}
	// As readSession does for one session: where a key of a session was stopped or left after the keys
	// were listed, they are listed again and each key of that session is read again.
	for again := true; again; {
		subjects, listedTo, err := processSubjects(ctx, conn, info, keyPrefix+"*.*")
		if err != nil {
			return nil, failure(op+": read the keys from the stream's leader", err, conn, before, info)
		}
		subjects = slices.DeleteFunc(subjects, func(subject string) bool { return settled[sessionIDOf(subject)] })
		unsettled := map[string]int{}
		for _, subject := range subjects {
			unsettled[sessionIDOf(subject)]++
		}
		for batch := range slices.Chunk(subjects, keysPerDirectGet) {
			messages, err := caughtUpMessages(ctx, conn, info, directGet, batch, listedTo)
			if err != nil {
				return nil, failure(op+": read the records", err, conn, before, directGet, info)
			}
			for _, message := range messages {
				sid := sessionIDOf(message.Subject)
				entry, ok := entryOf(message)
				if ok {
					entries[sid] = append(entries[sid], entry)
				}
				if ok || message.Sequence <= listedTo {
					unsettled[sid]--
				}
			}
		}
		again = false
		for sid, keys := range unsettled {
			settled[sid] = keys == 0
			if keys > 0 {
				again = true
				delete(entries, sid)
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

func sessionIDOf(subject string) string {
	sid, _, _ := strings.Cut(strings.TrimPrefix(subject, keyPrefix), ".")
	return sid
}

// caughtUpMessages asks again while the copy that answers does not hold the stream up to listedTo, the
// leader's last sequence when it listed the keys: a copy serves direct gets before it has caught up. It
// asks again too while the leader lists a key that the copy holds no message of: each copy drops a
// record that is past the bucket's age on a timer of its own. So a key that has no message in what it
// returns has left the stream.
func caughtUpMessages(ctx context.Context, conn *nats.Conn, info, directGet string, subjects []string, listedTo uint64) ([]*nats.RawStreamMsg, error) {
	for pause := firstBehindPause; ; pause = min(2*pause, lastBehindPause) {
		messages, upTo, err := lastMessages(ctx, conn, directGet, subjects)
		var behind error
		switch {
		case err != nil && !errors.Is(err, errNoResults):
			return nil, err
		case err == nil && upTo < listedTo:
			behind = fmt.Errorf("the copy of the stream that answered holds it to sequence %d, behind the %d of the key list", upTo, listedTo)
		case len(messages) == len(subjects):
			return messages, nil
		default:
			still, _, err := processSubjects(ctx, conn, info, keyPrefix+"*.*")
			if err != nil {
				return nil, err
			}
			answered := make(map[string]bool, len(messages))
			for _, message := range messages {
				answered[message.Subject] = true
			}
			missing := slices.IndexFunc(subjects, func(subject string) bool {
				_, listed := slices.BinarySearch(still, subject)
				return listed && !answered[subject]
			})
			if missing < 0 {
				return messages, nil
			}
			behind = fmt.Errorf("the stream's leader lists %s and the copy that answered holds no message of it", strings.TrimPrefix(subjects[missing], keyPrefix))
		}
		select {
		case <-time.After(pause):
		case <-ctx.Done():
			return nil, fmt.Errorf("%w: %w", behind, ctx.Err())
		}
	}
}

// lastMessages reads one batch, whole or as an error. nats.go subscribes the inbox again on a new
// connection, so a connection that is replaced in the batch loses its middle and still receives its
// end. The end's count of pending messages is of those that the server did not send, so only the
// sequence that each answer names as the one before it shows a loss. A key that has left was never
// sent, and breaks no such chain.
func lastMessages(ctx context.Context, conn *nats.Conn, request string, subjects []string) (messages []*nats.RawStreamMsg, upTo uint64, err error) {
	body, err := json.Marshal(struct {
		MultiLast []string `json:"multi_last"`
	}{subjects})
	if err != nil {
		return nil, 0, err
	}
	answers := make(chan *nats.Msg, len(subjects)+1)
	inbox := conn.NewInbox()
	sub, err := conn.ChanSubscribe(inbox, answers)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = sub.Unsubscribe() }()
	if err := conn.PublishRequest(request, inbox, body); err != nil {
		return nil, 0, err
	}
	messages = make([]*nats.RawStreamMsg, 0, len(subjects))
	var last uint64
	for {
		var answer *nats.Msg
		select {
		case answer = <-answers:
		case <-ctx.Done():
			return nil, 0, fmt.Errorf("the batch had no end after %d messages: %w", len(messages), ctx.Err())
		}
		if answer.Header.Get(jetstream.StreamHeader) == "" {
			upTo, err := batchEnd(answer.Header, len(messages), last)
			if err != nil {
				return nil, 0, err
			}
			return messages, upTo, nil
		}
		if err := follows(answer.Header, last); err != nil {
			return nil, 0, err
		}
		message, err := storedMessage(answer)
		if err != nil {
			return nil, 0, err
		}
		messages = append(messages, message)
		last = message.Sequence
	}
}

func follows(header nats.Header, last uint64) error {
	previous, err := serverNumber(header, jetstream.LastSequenceHeader)
	if err != nil {
		return err
	}
	if previous != last {
		return fmt.Errorf("the batch lost messages: an answer follows sequence %d, and the last one received is %d", previous, last)
	}
	return nil
}

func batchEnd(header nats.Header, received int, last uint64) (upTo uint64, err error) {
	status, description, pending := header.Get("Status"), header.Get("Description"), header.Get(pendingHeader)
	switch {
	case status == "204" && pending == "0":
		if err := follows(header, last); err != nil {
			return 0, err
		}
		return serverNumber(header, upToHeader)
	case status == "204":
		return 0, fmt.Errorf("the batch ended after %d messages with %q unsent", received, pending)
	case status == "404" && description == "No Results" && received == 0:
		return 0, errNoResults
	case status == "503":
		return 0, nats.ErrNoResponders
	}
	return 0, fmt.Errorf("the batch ended after %d messages with the status %s %s", received, status, description)
}

func storedMessage(answer *nats.Msg) (*nats.RawStreamMsg, error) {
	sequence, err := serverNumber(answer.Header, jetstream.SequenceHeader)
	if err != nil {
		return nil, err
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

func serverNumber(header nats.Header, name string) (uint64, error) {
	number, err := strconv.ParseUint(appendedByServer(header, name), 10, 64)
	if err != nil {
		return 0, fmt.Errorf("read an answer's %s: %w", name, err)
	}
	return number, nil
}

func appendedByServer(header nats.Header, name string) string {
	values := header.Values(name)
	if len(values) == 0 {
		return ""
	}
	return values[len(values)-1]
}
