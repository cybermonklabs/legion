package presence

import (
	"context"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/kvpublish"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const serviceBreak = 90 * time.Second

// ServiceRecord is what the record that a writer of presences keeps of itself beside them comes to: the
// read service under native.ReadServiceKey, and all listeners of a stack together under native.ListenersKey.
// Since is from when it writes without a break, and StoredAt when the server stored its last one. A
// record that was stored more than 90 seconds after the one it rests on counts from its own stored time.
// So does one that was stored before it: the clock went back, as where another server came to lead the
// stream, and says nothing of the time between the two.
// Both times are zero for a record that the store does not hold. Revision is the version of the last write
// or removal of the record, 0 where there was none, and the condition of the next write.
type ServiceRecord struct {
	Since    time.Time
	StoredAt time.Time
	Revision uint64
}

// ReadServiceRecord reads the record under key from the presence stream's leader. A caller that gets an
// error knows of no session's absence.
func ReadServiceRecord(ctx context.Context, js jetstream.JetStream, key string) (ServiceRecord, error) {
	op := "read the record " + key
	ctx, cancel := withinDefault(ctx, js)
	defer cancel()
	conn := js.Conn()
	before := conn.LastError()
	messages, err := leaderMessages(ctx, js, []string{keyPrefix + key})
	if err != nil {
		return ServiceRecord{}, failure(op, err, conn, before, apiPrefix(js.Options())+"STREAM.MSG.GET."+presenceStream)
	}
	return serviceRecord(op, messages[0])
}

var (
	// ErrNoBucket says that no stream takes the writes of the presence bucket.
	ErrNoBucket = errors.New("no stream takes the writes of the bucket " + native.PresenceBucket + ": it does not exist, or has no leader")
	// ErrNoDirectGet says that the presence bucket is there and answers no direct get.
	ErrNoDirectGet = errors.New("the bucket " + native.PresenceBucket + " answers no direct get: its allow_direct is off")
)

// LastServiceRecord is ReadServiceRecord by a direct get of key. Any copy of the store answers it, and one
// that lags can answer an older record. A write on that record is refused, and then the caller reads
// again. A server that is deleting the stream can take the get and never answer it, so the caller bounds ctx.
//
// Where no server takes the get, the error is ErrNoBucket or ErrNoDirectGet. A write on a version that no
// record reaches tells the two apart at once, also where the stream has no leader. There a request for the
// stream's settings gets no answer for some seconds.
func LastServiceRecord(ctx context.Context, conn *nats.Conn, key string) (ServiceRecord, error) {
	op := "read the last record " + key
	before := conn.LastError()
	directGet := jetstream.DefaultAPIPrefix + "DIRECT.GET." + presenceStream + "." + keyPrefix + key
	message, err := directMessage(ctx, conn, directGet)
	eventline.APIError("LastServiceRecord", "DIRECT.GET", err)
	if errors.Is(err, nats.ErrNoResponders) {
		return ServiceRecord{}, &Outage{Op: op, Err: whatTheBucketLacks(ctx, conn, key)}
	}
	if err == nil {
		err = bus.RefuseOutside(keyPrefix+key, message.Subject)
	}
	if err != nil && !errors.Is(err, nats.ErrMsgNotFound) {
		return ServiceRecord{}, failure(op, err, conn, before, directGet)
	}
	return serviceRecord(op, message)
}

func directMessage(ctx context.Context, conn *nats.Conn, request string) (*jetstream.RawStreamMsg, error) {
	answer, err := conn.RequestWithContext(ctx, request, nil)
	if err != nil {
		return nil, err
	}
	if answer.Header.Get(jetstream.StreamHeader) != "" {
		return storedMessage(answer)
	}
	status := answer.Header.Get("Status")
	if status == "404" {
		return nil, nats.ErrMsgNotFound
	}
	return nil, fmt.Errorf("the direct get ended with the status %s %s", status, answer.Header.Get("Description"))
}

// WriteServiceRecord writes the record under key so that it rests on last, the record that a read gave,
// and returns its version. It leaves it to the reader to find a break between the two. It is refused with
// jetstream.ErrKeyRevisionMismatch where last is no longer the last one.
func WriteServiceRecord(ctx context.Context, conn *nats.Conn, key string, last ServiceRecord) (uint64, error) {
	op := "write the record " + key
	value, err := native.EncodeReadServiceRecord(native.ReadServiceRecord{Since: last.Since, Previous: last.StoredAt})
	if err != nil {
		return 0, &Refused{Op: op, Err: err}
	}
	revision, err := kvpublish.Update(ctx, conn, keyPrefix+key, value, last.Revision)
	if err != nil {
		return 0, writeFailure(op, err)
	}
	return revision, nil
}

func whatTheBucketLacks(ctx context.Context, conn *nats.Conn, key string) error {
	_, err := kvpublish.Update(ctx, conn, keyPrefix+key, nil, math.MaxInt64)
	switch {
	case errors.Is(err, jetstream.ErrKeyRevisionMismatch):
		return ErrNoDirectGet
	case errors.Is(err, nats.ErrNoResponders):
		return ErrNoBucket
	}
	return err
}

func serviceRecord(op string, message *jetstream.RawStreamMsg) (ServiceRecord, error) {
	if message == nil {
		return ServiceRecord{}, nil
	}
	if removed(message) {
		return ServiceRecord{Revision: message.Sequence}, nil
	}
	record, err := native.DecodeReadServiceRecord(message.Data)
	if err != nil {
		return ServiceRecord{}, &Refused{Op: op, Err: fmt.Errorf("the record stored at sequence %d: %w", message.Sequence, err)}
	}
	since := message.Time
	if apart := message.Time.Sub(record.Previous); apart >= 0 && apart <= serviceBreak {
		since = record.Since
	}
	return ServiceRecord{Since: since, StoredAt: message.Time, Revision: message.Sequence}, nil
}

// AbsenceKnown reports whether, at now, a missing or old presence of a session that this writer serves says
// that the session is away. Where it does not, the presence is unknown: the writer is away, or it has not been back for
// contracts.SessionLiveWindow, and then a session at work may have no newer presence either.
//
// An old presence is one of more than that window, 300 seconds, after which a session no longer counts as
// live; the bucket keeps it for longer. One of up to 180 seconds can be of a session at work even while
// this answers true: a session sends a heartbeat every 90 seconds, and the service can be away for 90
// before its record says so.
//
// The read service writes its record only once it has been subscribed to the heartbeats for 41 seconds without
// a break, in which each session that is due asks again. Otherwise a service that comes back only for a moment,
// again and again, would keep its record without a break and store no presence.
//
// A record that was stored more than 90 seconds after now says nothing either: the two clocks are too far
// apart, and it would count as new for as long as it lies ahead. A few seconds between them are normal.
//
// A caller reads this record first and the presence after it. The other way round, one that stood still
// between the two would judge an old presence by a new record.
func (r ServiceRecord) AbsenceKnown(now time.Time) bool {
	return !r.StoredAt.IsZero() && now.Sub(r.StoredAt).Abs() <= serviceBreak && now.Sub(r.Since) >= contracts.SessionLiveWindow
}
