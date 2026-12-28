package markstore

import (
	"time"

	"github.com/nats-io/nats.go/jetstream"
)

func (s *Store) SetEndTTL(ttl time.Duration) { s.endTTL = ttl }

// BeforeFetch runs hook in each full reading, once the reader was set back, before each fetch from it.
func (o *Owner) BeforeFetch(hook func(number int)) { o.beforeFetch = hook }

// IsShared judges a full reading by its deliveries and by what the server said of the reader after them.
func IsShared(came []*jetstream.MsgMetadata, info *jetstream.ConsumerInfo) bool {
	var seen deliveries
	for _, meta := range came {
		seen.take(meta)
	}
	return seen.isShared(info)
}

// SetStoppedWait sets how long the reader of o waits for a value once it has stopped.
func (o *Owner) SetStoppedWait(wait time.Duration) { o.reader.stoppedWait = wait }
