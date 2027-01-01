package presence

import (
	"context"
	"time"

	"github.com/nats-io/nats.go/jetstream"
)

// Seen is a session's presence, and when it was last heard, the end of a process included.
type Seen struct {
	SessionPresence
	Last time.Time
}

// ReadSeen reads the presence of sid as ReadSession does, and takes the time of a stopped process's marker into Last.
// Last is zero where the bucket holds neither a record nor a marker of the session. It keeps each for an hour.
func ReadSeen(ctx context.Context, js jetstream.JetStream, sid string) (Seen, error) {
	entries, last, err := readSession(ctx, js, sid, "read when "+sid+" was last heard")
	if err != nil {
		return Seen{}, err
	}
	return Seen{SessionPresence: sessionOf(sid, entries), Last: last}, nil
}
