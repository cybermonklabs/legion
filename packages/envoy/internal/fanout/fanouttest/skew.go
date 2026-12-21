//go:build unix

package fanouttest

import (
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// SkewedStreams are the streams of a rig whose STREAM.INFO a replica reads at their leaders:
// ENVOY_NOTIFICATIONS, ENVOY_MAILBOXES and the stream of each bucket it reads or writes.
var SkewedStreams = []string{
	bus.Stream, native.MailboxStream, StateStream, LivenessStream,
	"KV_" + native.PresenceBucket, "KV_" + native.PositionsBucket, "KV_" + native.TransfersBucket,
	store.ContextRecordsStream,
}

// SkewLatency is the round trip a skew test has its proxy add (testnats.Proxy.SetLatency) while it
// reads the replica's skew: half of it on each way, so the leader builds its answer at the
// midpoint of the request but for the rest of the round trip, and a skew taken against the send
// alone is off by half of it.
const SkewLatency = time.Second

// skewSlack is what a reading may stray past the bound AwaitSkew holds it to: the replica's clock
// is the process's wall clock and its round trip the monotonic clock, which a step of the wall
// clock can set apart.
const skewSlack = 5 * time.Millisecond

// ServerClock moves the time of every STREAM.INFO answer a connection through a proxy gets, the
// answer's ts, by a skew the test sets, as a NATS server whose clock runs that far from the
// connection's answers: each reading of a replica's ClockSkew takes the moved time.
type ServerClock struct {
	skew atomic.Int64
}

// SkewServerClock moves the ts of each answer to a STREAM.INFO of each of SkewedStreams sent
// through proxy by the skew Set sets, 0 until then, until the test ends.
func SkewServerClock(t testing.TB, proxy *testnats.Proxy) *ServerClock {
	t.Helper()
	c := &ServerClock{}
	for _, stream := range SkewedStreams {
		rewrite := proxy.RewriteAnswers(StreamInfo(stream), "", func(a testnats.Answer) testnats.Answer {
			a.Data = c.moved(t, a.Data)
			return a
		})
		t.Cleanup(rewrite.Release)
	}
	return c
}

// Set moves every later answer's ts by skew.
func (c *ServerClock) Set(skew time.Duration) { c.skew.Store(int64(skew)) }

// moved is data, a STREAM.INFO answer's payload, with its ts moved by the skew, or data as it is
// for an answer with no ts, an error's. It runs on the proxy's relay, so it reports a payload it
// cannot read with t.Errorf and passes it on.
func (c *ServerClock) moved(t testing.TB, data []byte) []byte {
	var fields map[string]json.RawMessage
	var answer struct {
		TS time.Time `json:"ts"`
	}
	if err := errors.Join(json.Unmarshal(data, &fields), json.Unmarshal(data, &answer)); err != nil {
		t.Errorf("read the STREAM.INFO answer %s: %v", data, err)
		return data
	}
	if answer.TS.IsZero() {
		return data
	}
	ts, err := json.Marshal(answer.TS.Add(time.Duration(c.skew.Load())))
	if err != nil {
		t.Errorf("encode the moved ts: %v", err)
		return data
	}
	fields["ts"] = ts
	moved, err := json.Marshal(fields)
	if err != nil {
		t.Errorf("encode the STREAM.INFO answer with its ts moved: %v", err)
		return data
	}
	return moved
}

// AwaitSkew waits until skew's newest reading took a round trip of at least SkewLatency, one the
// proxy delayed both ways, and fails t unless it is want within half of what of the round trip the
// delay leaves: the leader built its answer no sooner than half the delay after the send, nor
// later than half of it before the answer came.
func AwaitSkew(t testing.TB, skew *store.ClockSkew, want time.Duration) store.SkewReading {
	t.Helper()
	reading := testwait.Until(t, "a reading of the replica's skew through the proxy's delay both ways", func() (store.SkewReading, bool) {
		r, ok := skew.Reading()
		return r, ok && r.RoundTrip >= SkewLatency
	})
	if off, bound := (reading.Skew - want).Abs(), (reading.RoundTrip-SkewLatency)/2+skewSlack; off > bound {
		t.Fatalf("the replica's skew read %s on %s, %s from the %s its leader's answers carry, past the %s its round trip of %s leaves",
			reading.Skew, reading.Stream, off, want, bound, reading.RoundTrip)
	}
	return reading
}

// ClockSkewAlerts are the readings of the Error records of records that report the replica's
// clock past half the skew bound (store.ErrClockSkewed), in order, each its stream and skew.
func ClockSkewAlerts(records []slog.Record) []store.SkewReading {
	return skewRecords(records, store.ErrClockSkewed)
}

// ClockSkewHolds are the readings of the Error records of records that report the replica holding
// its writes past the skew bound (store.ErrClockSkewHold), in order, each its stream and skew.
func ClockSkewHolds(records []slog.Record) []store.SkewReading {
	return skewRecords(records, store.ErrClockSkewHold)
}

func skewRecords(records []slog.Record, cause error) []store.SkewReading {
	var readings []store.SkewReading
	for _, record := range records {
		if record.Level != slog.LevelError {
			continue
		}
		var reading store.SkewReading
		var reports bool
		record.Attrs(func(attr slog.Attr) bool {
			switch attr.Key {
			case "stream":
				reading.Stream = attr.Value.String()
			case "skew":
				reading.Skew = attr.Value.Duration()
			case "error":
				err, ok := attr.Value.Any().(error)
				reports = ok && errors.Is(err, cause)
			}
			return true
		})
		if reports {
			readings = append(readings, reading)
		}
	}
	return readings
}

// HeldWrites are the subjects of subjects, the publishes a replica's connection sent
// (testnats.Proxy.TakeSubjects), that store or delete a message: every one but a read of the
// JetStream API, an acknowledgement, a liveness renewal and a publish on a subject under one of
// reads, such as the router's routes and their answers, which store nothing.
func HeldWrites(subjects []string, reads ...string) []string {
	reads = append([]string{"$JS.API.", "$JS.ACK.", LivenessSubject("")}, reads...)
	return slices.DeleteFunc(slices.Clone(subjects), func(subject string) bool {
		if strings.HasPrefix(subject, "$JS.API.STREAM.MSG.DELETE.") {
			return false
		}
		return slices.ContainsFunc(reads, func(read string) bool { return strings.HasPrefix(subject, read) })
	})
}

// AwaitWritesHeld waits, for at most bound, until a second goes by in which the connection through
// proxy publishes no write (HeldWrites, with reads), as the writes made before a hold began end,
// and fails t otherwise, naming the writes it saw last.
func AwaitWritesHeld(t testing.TB, proxy *testnats.Proxy, bound time.Duration, reads ...string) {
	t.Helper()
	const quiet = time.Second
	deadline := time.Now().Add(bound)
	quietSince := time.Now()
	var last []string
	for {
		if writes := HeldWrites(proxy.TakeSubjects(t), reads...); len(writes) > 0 {
			last, quietSince = writes, time.Now()
		}
		if time.Since(quietSince) >= quiet {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the replica's writes went on for %s after it held them: %v", bound, last)
		}
		testwait.Pause(100 * time.Millisecond)
	}
}
