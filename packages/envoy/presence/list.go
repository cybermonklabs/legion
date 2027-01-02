package presence

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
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
	firstBehindPause = 10 * time.Millisecond
	lastBehindPause  = 400 * time.Millisecond
)

// ListSessions reads every session that is live or unresponsive at now, in the order of their ids. An
// error means what it means for ReadSession, and comes with no session.
//
// It serves Dispatch's two Agents lists alone. The leader lists the keys, and any copy of the stream
// that holds what the leader held then may answer for the records, so the list can be a moment behind
// the leader and a decision about one session takes ReadSession. It makes no consumer, since a right
// to make one under a free name covers each other reader of the bucket too.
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
		messages, upTo, err := bus.LastMessages(ctx, conn, directGet, subjects)
		var behind error
		switch {
		case err != nil && !errors.Is(err, bus.ErrNoneHeld):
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
