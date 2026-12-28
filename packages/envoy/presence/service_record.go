package presence

import (
	"context"
	"fmt"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const serviceBreak = 90 * time.Second

// ServiceRecord is what the record that the read service keeps of itself beside the presences comes to:
// Since, from when it writes them without a break, and StoredAt, when the server stored its last one. A
// record that was stored more than 90 seconds after the one it rests on counts from its own stored time.
// So does one that was stored before it: the clock went back, as where another server came to lead the
// stream, and says nothing of the time between the two.
// The zero ServiceRecord is a record that the store does not hold.
type ServiceRecord struct {
	Since    time.Time
	StoredAt time.Time
}

// ReadServiceRecord reads the read service's record from the presence stream's leader. A caller that gets
// an error knows of no session's absence.
func ReadServiceRecord(ctx context.Context, js jetstream.JetStream) (ServiceRecord, error) {
	const op = "read the read service's record"
	ctx, cancel := withinDefault(ctx, js)
	defer cancel()
	conn := js.Conn()
	before := conn.LastError()
	prefix := apiPrefix(js.Options())
	legacy, err := conn.JetStream(nats.APIPrefix(prefix))
	if err != nil {
		return ServiceRecord{}, failure(op, err, nil, nil)
	}
	messages, err := leaderMessages(ctx, legacy, []string{keyPrefix + native.ReadServiceKey})
	if err != nil {
		return ServiceRecord{}, failure(op, err, conn, before, prefix+"STREAM.MSG.GET."+presenceStream)
	}
	message := messages[0]
	if message == nil || removed(message) {
		return ServiceRecord{}, nil
	}
	record, err := native.DecodeReadServiceRecord(message.Data)
	if err != nil {
		return ServiceRecord{}, &Refused{Op: op, Err: fmt.Errorf("the record stored at sequence %d: %w", message.Sequence, err)}
	}
	since := message.Time
	if apart := message.Time.Sub(record.Previous); apart >= 0 && apart <= serviceBreak {
		since = record.Since
	}
	return ServiceRecord{Since: since, StoredAt: message.Time}, nil
}

// AbsenceKnown reports whether, at now, a missing or old presence of a session says that the session is
// away. Where it does not, the presence is unknown: the read service is away, or it has not been back for
// contracts.SessionLiveWindow, and then a session at work may have no newer presence either.
//
// An old presence is one of more than that window, 300 seconds, after which a session no longer counts as
// live; the bucket keeps it for longer. One of up to 180 seconds can be of a session at work even while
// this answers true: a session sends a heartbeat every 90 seconds, and the service can be away for 90
// before its record says so.
//
// A caller reads this record first and the presence after it. The other way round, one that stood still
// between the two would judge an old presence by a new record.
func (r ServiceRecord) AbsenceKnown(now time.Time) bool {
	return !r.StoredAt.IsZero() && now.Sub(r.StoredAt) <= serviceBreak && now.Sub(r.Since) >= contracts.SessionLiveWindow
}
