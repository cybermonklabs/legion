package natsconn

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"reflect"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestMain(m *testing.M) { os.Exit(testwait.Run(m)) }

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

func TestAReaderInAnotherAccountThanItsStreamOwnsItsMessages(t *testing.T) {
	t.Parallel()
	const stream, reader, subject = "ORDERS", "reader", "orders.new"
	for name, row := range map[string]struct{ domain, flags string }{
		"no domain":             {},
		"a domain":              {domain: "domain: hub"},
		"the longer reply form": {flags: "feature_flags { js_ack_fc_v2: true }"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, url := testnats.StartConfig(t, `jetstream { `+row.domain+` }
`+row.flags+`
accounts {
  HUB { jetstream: enabled, users: [ { user: hub, password: hub } ], exports: [ { service: "$JS.API.>", response_type: stream }, { service: "$JS.ACK.>" } ] }
  READER { users: [ { user: reader, password: reader } ], imports: [ { service: { account: HUB, subject: "$JS.API.>" } }, { service: { account: HUB, subject: "$JS.ACK.>" } } ] }
}
`, nil, false)
			ctx := testwait.Context(t)
			hub, err := jetstream.New(testnats.Connect(t, url, nats.UserInfo("hub", "hub")))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := hub.CreateStream(ctx, jetstream.StreamConfig{Name: stream, Subjects: []string{subject}, Storage: jetstream.MemoryStorage}); err != nil {
				t.Fatalf("make %s: %v", stream, err)
			}
			if _, err := hub.CreateConsumer(ctx, stream, jetstream.ConsumerConfig{Durable: reader, AckPolicy: jetstream.AckExplicitPolicy}); err != nil {
				t.Fatalf("make %s: %v", reader, err)
			}
			for range 2 {
				if _, err := hub.Publish(ctx, subject, []byte("order")); err != nil {
					t.Fatalf("publish: %v", err)
				}
			}
			recorder := &lineRecorder{}
			own := NewOwnDeliveries(stream, reader, slog.New(recorder), clocktest.New(time.Unix(0, 0)))
			conn := testnats.Connect(t, url, nats.UserInfo("reader", "reader"))
			across, err := jetstream.New(conn)
			if err != nil {
				t.Fatal(err)
			}
			consumer, err := across.Consumer(ctx, stream, reader)
			if err != nil {
				t.Fatalf("bind %s from the other account: %v", reader, err)
			}
			batch, err := consumer.Fetch(1, jetstream.FetchMaxWait(testwait.UntilGiveUp(t)))
			if err != nil {
				t.Fatal(err)
			}
			streamed := testwait.Receive(t, "the first order", batch.Messages())
			if metadata, delivered := own.OfJetStream(streamed); !delivered || metadata.Sequence.Stream != 1 {
				t.Errorf("a message with the reply %q answers %+v, %t; want the reader's first", streamed.Reply(), metadata, delivered)
			}
			old, err := conn.JetStream()
			if err != nil {
				t.Fatal(err)
			}
			pull, err := old.PullSubscribe("", reader, nats.Bind(stream, reader))
			if err != nil {
				t.Fatalf("bind %s with the old API: %v", reader, err)
			}
			fetched, err := pull.Fetch(1, nats.Context(ctx))
			if err != nil {
				t.Fatalf("fetch: %v", err)
			}
			if metadata, delivered := own.Of(fetched[0]); !delivered || metadata.Sequence.Stream != 2 {
				t.Errorf("a message with the reply %q answers %+v, %t; want the reader's second", fetched[0].Reply, metadata, delivered)
			}
			if len(recorder.lines) != 0 {
				t.Errorf("the reader logged %v, want no line", recorder.lines)
			}
		})
	}
}

func TestIgnoredDeliveriesAreLoggedOnceAMinute(t *testing.T) {
	t.Parallel()
	recorder, clock := &lineRecorder{}, clocktest.New(time.Time{})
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
