package natsconn

import (
	"context"
	"errors"
	"log/slog"
	"reflect"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock/clocktest"
)

type deliveredMsg struct {
	jetstream.Msg
	reply string
}

func (m deliveredMsg) Reply() string { return m.reply }

func (m deliveredMsg) Metadata() (*jetstream.MsgMetadata, error) {
	metadata, err := (&nats.Msg{Reply: m.reply, Sub: &nats.Subscription{}}).Metadata()
	if err != nil {
		return nil, errors.New("not a JetStream message")
	}
	return &jetstream.MsgMetadata{Stream: metadata.Stream, Consumer: metadata.Consumer, NumDelivered: metadata.NumDelivered}, nil
}

type lineRecorder struct {
	slog.Handler
	lines []map[string]any
}

func (r *lineRecorder) Enabled(context.Context, slog.Level) bool { return true }

func (r *lineRecorder) Handle(_ context.Context, record slog.Record) error {
	line := map[string]any{"level": record.Level, "line": record.Message}
	record.Attrs(func(attr slog.Attr) bool { line[attr.Key] = attr.Value.Any(); return true })
	r.lines = append(r.lines, line)
	return nil
}

func TestAReaderOwnsOnlyWhatItsConsumerOnItsStreamDelivered(t *testing.T) {
	t.Parallel()
	own := NewOwnDeliveries("ORDERS", "dispatch-ci", slog.New(&lineRecorder{}), clocktest.New(time.Unix(0, 0)))
	for reply, want := range map[string]bool{
		"$JS.ACK.ORDERS.dispatch-ci.2.7.3.1767225600000000000.0":                  true,
		"$JS.ACK.hub.ACCHASH.ORDERS.dispatch-ci.2.7.3.1767225600000000000.0.rand": true,
		"$JS.ACK.COPIES.dispatch-ci.2.7.3.1767225600000000000.0":                  false,
		"$JS.ACK.ORDERS.dispatch-ci-2.2.7.3.1767225600000000000.0":                false,
		"_INBOX.plain": false,
		"":             false,
	} {
		metadata, got := own.Of(&nats.Msg{Reply: reply, Sub: &nats.Subscription{}})
		streamed, gotStreamed := own.OfJetStream(deliveredMsg{reply: reply})
		if got != want || gotStreamed != want {
			t.Errorf("a message with the reply %q is the reader's own: %t and, as a jetstream message, %t; want %t", reply, got, gotStreamed, want)
		}
		if want && (metadata.NumDelivered != 2 || streamed.NumDelivered != 2) || !want && (metadata != nil || streamed != nil) {
			t.Errorf("a message with the reply %q answers the metadata %+v and %+v, want its own only for the reader's", reply, metadata, streamed)
		}
	}
}

func TestIgnoredDeliveriesAreLoggedOnceAMinute(t *testing.T) {
	t.Parallel()
	recorder, clock := &lineRecorder{}, clocktest.New(time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC))
	own := NewOwnDeliveries("ORDERS", "reader", slog.New(recorder), clock)
	ignore := func(reply string) { own.Of(&nats.Msg{Reply: reply, Sub: &nats.Subscription{}}) }
	ignore("_INBOX.first")
	ignore("_INBOX.second")
	clock.Advance(time.Minute - time.Nanosecond)
	ignore("_INBOX.third")
	clock.Advance(time.Nanosecond)
	ignore("_INBOX.fourth")
	line := func(reply string, held int64) map[string]any {
		return map[string]any{"level": slog.LevelWarn, "line": ForeignDeliveryLine, "stream": "ORDERS", "consumer": "reader", "reply": reply, "held": held}
	}
	if want := []map[string]any{line("_INBOX.first", 0), line("_INBOX.fourth", 2)}; !reflect.DeepEqual(recorder.lines, want) {
		t.Fatalf("four ignored messages, the last a minute after the first, gave the lines %v, want %v", recorder.lines, want)
	}
}
