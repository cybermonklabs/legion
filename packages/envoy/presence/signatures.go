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
func ReadSeen(ctx context.Context, js jetstream.JetStream, sid string) (Seen, error) {
	panic("signature only")
}
