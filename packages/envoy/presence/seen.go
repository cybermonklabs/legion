package presence

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/listenerwire/native"
)

// Seen is a session's presence, and when it was last heard, the end of a process included.
type Seen struct {
	SessionPresence
	Last time.Time
}

// ReadSeen reads the presence of sid as ReadSession does, and takes the time of a stopped process's marker into Last.
// Last is zero where the bucket holds neither a record nor a marker of the session. It keeps each for an hour.
func ReadSeen(ctx context.Context, js jetstream.JetStream, sid string) (Seen, error) {
	op := "read when " + sid + " was last heard"
	if !native.ValidNativeSessionID(sid) {
		return Seen{}, &Refused{Op: op, Err: fmt.Errorf("%q is not a session id of the native path", sid)}
	}
	ctx, cancel := withinDefault(ctx, js)
	defer cancel()
	conn := js.Conn()
	before := conn.LastError()
	prefix := apiPrefix(js.Options())
	info := prefix + "STREAM.INFO." + presenceStream
	legacy, err := conn.JetStream(nats.APIPrefix(prefix))
	if err != nil {
		return Seen{}, failure(op, err, nil, nil)
	}
	var unread []string
	for {
		subjects, listedTo, err := processSubjects(ctx, conn, info, keyPrefix+sid+".*")
		if err != nil {
			return Seen{}, failure(op+": read the session's keys from the stream's leader", err, conn, before, info)
		}
		for _, subject := range unread {
			if slices.Contains(subjects, subject) {
				return Seen{}, &Outage{Op: op, Err: fmt.Errorf("the stream's leader lists %s and reads no message of it: %w", strings.TrimPrefix(subject, keyPrefix), nats.ErrMsgNotFound)}
			}
		}
		messages, err := leaderMessages(ctx, legacy, subjects)
		if err != nil {
			return Seen{}, failure(op, err, conn, before, prefix+"STREAM.MSG.GET."+presenceStream)
		}
		// As in readSession, a key that was stopped or left after the listing calls for a new one.
		entries, last, again := []PresenceEntry{}, time.Time{}, false
		unread = nil
		for i, message := range messages {
			if message == nil {
				unread, again = append(unread, subjects[i]), true
				continue
			}
			if message.Time.After(last) {
				last = message.Time
			}
			if entry, ok := entryOf(message); ok {
				entries = append(entries, entry)
			} else if message.Sequence > listedTo {
				again = true
			}
		}
		if !again {
			return Seen{SessionPresence: sessionOf(sid, entries), Last: last}, nil
		}
	}
}
