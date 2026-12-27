//go:build unix

package fanouttest

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/topology"
)

// The activations a test makes as an arm's acquisition makes them. The arm contends again after
// every failed attempt; a test makes the attempt again only after an unanswered open, fence write
// or authority write, and any other failure returns to the test at once, so a retry cannot hide it.

// Activate makes another acquisition attempt after an unanswered open, fence write or authority
// write, as an arm contends again after those failures. Other errors return at once so a retry
// cannot hide them.
// Each failed attempt must close its acquisition before returning, as the production activators do.
func Activate[T any](ctx context.Context, attempt func(context.Context) (T, error)) (T, error) {
	for {
		value, err := attempt(ctx)
		if !ContendsAgain(ctx, err) {
			return value, err
		}
	}
}

// ContendsAgain keeps stepwise acquisitions under the same retry rule as Activate. Open failures
// have no sentinel, so their wrapping messages distinguish them from unrelated request deadlines.
// Reader opens may join two failures: both must qualify, so one timeout cannot hide another error.
func ContendsAgain(ctx context.Context, err error) bool {
	return err != nil && ctx.Err() == nil && unansweredAcquisition(err)
}

func unansweredAcquisition(err error) bool {
	if !errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	// A stop that timed out is judged by its cause: partition 0's authority write with no answer,
	// which the next term writes again (store.ErrUnanswered).
	if stop, ok := err.(*store.StopError); ok {
		return stop.Cause == store.ErrUnanswered
	}
	text := err.Error()
	fence := strings.TrimPrefix(text, store.ErrCopyFenceStored.Error()+": ")
	if strings.HasPrefix(fence, "store: install partition ") &&
		errors.Is(err, store.ErrFenceWriteFailed) && errors.Is(err, bus.ErrUnacknowledged) {
		return true
	}
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		errs := joined.Unwrap()
		return len(errs) > 0 && !slices.ContainsFunc(errs, func(err error) bool { return !unansweredAcquisition(err) })
	}
	return strings.HasPrefix(text, "store: open ") || strings.HasPrefix(text, "store: reset ") ||
		strings.HasPrefix(text, "store: read ") && strings.Contains(text, "'s identity and last sequence: ") ||
		strings.HasPrefix(text, "scan: open partition ") ||
		strings.HasPrefix(text, "router: open its durable ")
}

// The takeover's reads of a key that a test answers as not found once, or as long as it chooses,
// while the key's stream lists it (store.ErrKeyUnavailable): the liveness bucket's direct gets,
// which a replica reads before it contends and its acquisition reads again; its STREAM.INFO with
// a subject filter and its leader-answered message get after a "no message" answer; a liveness key
// a test holds as a live owner would; and the record of the requests a takeover sends together.

// LivenessStream is envoy_fanout_liveness's stream.
const LivenessStream = "KV_" + topology.FanoutLivenessBucket

// LivenessSubject is key's subject in envoy_fanout_liveness.
func LivenessSubject(key string) string { return "$KV." + topology.FanoutLivenessBucket + "." + key }

// HoldLiveness writes slot's liveness key as the operator of the liveness bucket's account, naming
// holder as a live owner's renewal does, and answers a func that deletes the key, as an owner that
// drains does: a contender's read finds the slot held until then, and free after.
func HoldLiveness(t testing.TB, ops Operators, slot uint32, holder string) (release func()) {
	t.Helper()
	liveness, err := ops.JetStream(LivenessStream).KeyValue(testnats.Context(t), topology.FanoutLivenessBucket)
	if err != nil {
		t.Fatalf("open %s: %v", topology.FanoutLivenessBucket, err)
	}
	value, err := listenerwire.EncodeFanout(listenerwire.FanoutLiveness{Holder: holder, Term: 1})
	if err != nil {
		t.Fatalf("encode %s's liveness: %v", holder, err)
	}
	key := store.LivenessKey(slot)
	if _, err := liveness.Put(testnats.Context(t), key, value); err != nil {
		t.Fatalf("write the liveness key %s: %v", key, err)
	}
	return func() {
		t.Helper()
		if err := liveness.Delete(testnats.Context(t), key); err != nil {
			t.Fatalf("delete the liveness key %s: %v", key, err)
		}
	}
}

// RequireRenewal fails t unless slot's liveness key, read at its stream's leader as ops' operator,
// holds a renewal of holder at term. Read just before a writer hold's release, it shows that the
// release comes within the liveness bucket's age of the owner's last renewal, the bound within
// which an owner whose renewals run (store.Owner.Run) keeps its slot in place across the hold.
func RequireRenewal(t testing.TB, ops Operators, slot uint32, holder string, term uint64) {
	t.Helper()
	msg, err := ops.Leader(LivenessStream).LastBySubject(testnats.Context(t), LivenessStream, LivenessSubject(store.LivenessKey(slot)))
	if err != nil {
		t.Fatalf("read slot %d's liveness key at its leader just before the release: %v; want %s's renewal at term %d there", slot, err, holder, term)
	}
	renewal, err := listenerwire.DecodeFanout[listenerwire.FanoutLiveness](msg.Data)
	if err != nil || renewal.Holder != holder || renewal.Term != term {
		t.Fatalf("just before the release, slot %d's liveness key at its leader holds %+v (%v) at %d, want %s's renewal at term %d: the release is not within the liveness bucket's age of that owner's last renewal", slot, renewal, err, msg.Sequence, holder, term)
	}
}

// OwnerTerm is the term slot's owner key holds, read at envoy_fanout's leader as ops' operator.
func OwnerTerm(t testing.TB, ops Operators, slot uint32) uint64 {
	t.Helper()
	msg := LastOn(t, ops.Leader(StateStream), StateStream, StateSubject(store.OwnerKey(slot)))
	owner, err := listenerwire.DecodeFanout[listenerwire.FanoutOwner](msg.Data)
	if err != nil {
		t.Fatalf("decode slot %d's owner key at %d: %v", slot, msg.Sequence, err)
	}
	return owner.Term
}

// DirectLastGet is the subject of a direct get of the newest message on subject of stream, which a
// bucket handle sends for a key's read (jetstream.KeyValue.Get on a bucket that allows direct gets).
func DirectLastGet(stream, subject string) string {
	return "$JS.API.DIRECT.GET." + stream + "." + subject
}

// StreamInfo is the subject of a STREAM.INFO of stream.
func StreamInfo(stream string) string { return "$JS.API.STREAM.INFO." + stream }

// IndexRead is the body of fan-out's STREAM.INFO with filter as its subject filter, its first page
// (bus.Client.StreamStatus).
func IndexRead(filter string) string {
	return body(struct {
		SubjectsFilter string `json:"subjects_filter"`
	}{filter})
}

// UnavailableKeyAlert reports whether an Error record of records reports key of stream unavailable
// (store.ErrKeyUnavailable): a key its stream's index lists that a read again answered as not
// found.
func UnavailableKeyAlert(records []slog.Record, stream, key string) bool {
	for _, record := range records {
		if record.Level != slog.LevelError {
			continue
		}
		var gotStream, gotKey string
		var unavailable bool
		record.Attrs(func(attr slog.Attr) bool {
			switch attr.Key {
			case "stream":
				gotStream = attr.Value.String()
			case "key":
				gotKey = attr.Value.String()
			case "keys":
				if keys, ok := attr.Value.Any().([]string); ok && slices.Contains(keys, key) {
					gotKey = key
				}
			case "error":
				err, ok := attr.Value.Any().(error)
				unavailable = ok && errors.Is(err, store.ErrKeyUnavailable)
			}
			return true
		})
		if unavailable && gotStream == stream && gotKey == key {
			return true
		}
	}
	return false
}

// RequireTogether fails t unless the connection through proxy sends a request on each subject of
// sent while a request of its that the test holds back waits unanswered, and publishes on none of
// unsent by then: those requests went out together with the held one, not after its answer. It
// reads, and takes, the proxy's record of what the connection sent (testnats.Proxy.TakeSubjects)
// since the test last took it.
func RequireTogether(t testing.TB, proxy *testnats.Proxy, sent []string, unsent ...string) {
	t.Helper()
	var seen []string
	testwait.Until(t, fmt.Sprintf("the requests on %v to go out while the held request waits", sent), func() ([]string, bool) {
		seen = append(seen, proxy.TakeSubjects(t)...)
		return seen, !slices.ContainsFunc(sent, func(subject string) bool { return !slices.Contains(seen, subject) })
	})
	for _, subject := range unsent {
		if slices.Contains(seen, subject) {
			t.Fatalf("a publish on %s went out while the held request waits: %v", subject, seen)
		}
	}
}
