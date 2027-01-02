package topology_test

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testwait"
	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/topology"
)

type afterWrite struct {
	reconcile.Requester
	prefix string
	change func()
}

func (a *afterWrite) RequestWithContext(ctx context.Context, subject string, data []byte) (*nats.Msg, error) {
	msg, err := a.Requester.RequestWithContext(ctx, subject, data)
	if err == nil && a.change != nil && strings.HasPrefix(subject, a.prefix) {
		change := a.change
		a.change = nil
		change()
	}
	return msg, err
}

// Apply reads each stream and consumer back after it wrote it, and a setting the hub then holds other
// than the run meant ends the run with an error that names both values, before the next row. Each case
// has another writer change the store between the write's answer and that read.
func TestApplyFailsWhereTheHubHoldsAnotherSettingThanItMeant(t *testing.T) {
	t.Parallel()
	const stream, durable, identity = "MEANT", "reader", "0123456789abcdef0123456789abcdef"
	asRow := func(*nats.StreamConfig) {}
	readerAsRow := func(*nats.ConsumerConfig) {}
	halfFull := func(c *nats.StreamConfig) { c.MaxBytes = 1 << 20 }
	for _, tc := range []struct {
		name, written string
		// row changes the plain row; held and heldReader change what the hub holds of it before the
		// apply, and nil is a hub that lacks it.
		row, held     func(*nats.StreamConfig)
		heldReader    func(*nats.ConsumerConfig)
		behind        func(*nats.StreamConfig)
		readersBehind func(*nats.ConsumerConfig)
		names         []string
		made          []changeKey
	}{
		{name: "a stream's create", written: "$JS.API.STREAM.CREATE.", row: asRow,
			behind: func(c *nats.StreamConfig) { c.MaxAge = time.Hour },
			names:  []string{"max_age", "1h0m0s", "0s"}, made: []changeKey{{stream, "", ""}}},
		{name: "a setting a stream's update set", written: "$JS.API.STREAM.UPDATE.", row: asRow, held: halfFull, heldReader: readerAsRow,
			behind: func(c *nats.StreamConfig) { c.MaxBytes = 3 << 20 },
			names:  []string{"max_bytes", "3145728", "2097152"}, made: []changeKey{{stream, "", "max_bytes"}}},
		{name: "a smaller setting a stream's update left", written: "$JS.API.STREAM.UPDATE.", row: func(c *nats.StreamConfig) { c.MaxMsgs = 45 },
			held: func(c *nats.StreamConfig) { c.MaxBytes, c.MaxMsgs = 1<<20, 50 }, heldReader: readerAsRow,
			behind: func(c *nats.StreamConfig) { c.MaxMsgs = 40 },
			names:  []string{"max_msgs", "40", "45"}, made: []changeKey{{stream, "", "max_bytes"}}},
		{name: "the identity a stream's update kept", written: "$JS.API.STREAM.UPDATE.", row: asRow,
			held: func(c *nats.StreamConfig) {
				c.MaxBytes, c.Metadata = 1<<20, map[string]string{topology.StreamIDMetadataKey: identity}
			}, heldReader: readerAsRow,
			behind: func(c *nats.StreamConfig) { delete(c.Metadata, topology.StreamIDMetadataKey) },
			names:  []string{topology.StreamIDMetadataKey, identity, "absent"}, made: []changeKey{{stream, "", "max_bytes"}}},
		{name: "a consumer's create", written: "$JS.API.CONSUMER.CREATE.", row: asRow, held: asRow,
			readersBehind: func(c *nats.ConsumerConfig) { c.AckWait = time.Minute },
			names:         []string{durable, "ack_wait", "1m0s", "30s"}, made: []changeKey{{stream, durable, ""}}},
		{name: "a consumer's update", written: "$JS.API.CONSUMER.CREATE.", row: asRow, held: asRow,
			heldReader:    func(c *nats.ConsumerConfig) { c.AckWait = 90 * time.Second },
			readersBehind: func(c *nats.ConsumerConfig) { c.AckWait = time.Minute },
			names:         []string{durable, "ack_wait", "1m0s", "30s"}, made: []changeKey{{stream, durable, "ack_wait"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := startServer(t, 1<<30)
			row := plainRow(stream, 2<<20)
			tc.row(row.Stream)
			row.Consumers = []topology.Consumer{{Config: nats.ConsumerConfig{Durable: durable, AckPolicy: nats.AckExplicitPolicy, AckWait: 30 * time.Second}}}
			if tc.held != nil {
				config := row.Config()
				tc.held(&config)
				var readers []nats.ConsumerConfig
				if tc.heldReader != nil {
					readers = append(readers, row.Consumers[0].Config)
					tc.heldReader(&readers[0])
				}
				s.make(t, config, readers...)
			}
			hub := &afterWrite{Requester: s.api, prefix: tc.written, change: func() {
				if tc.behind != nil {
					config, _ := s.streamConfig(t, stream)
					tc.behind(&config)
					if _, err := s.admin.UpdateStream(&config, nats.Context(testwait.Context(t))); err != nil {
						t.Errorf("change %s behind the apply: %v", stream, err)
					}
				}
				if tc.readersBehind != nil {
					config, _ := s.consumerConfig(t, stream, durable)
					tc.readersBehind(&config)
					if _, err := s.admin.UpdateConsumer(stream, &config, nats.Context(testwait.Context(t))); err != nil {
						t.Errorf("change %s behind the apply: %v", durable, err)
					}
				}
			}}
			changes, err := reconcile.Apply(testwait.Context(t), hub, []topology.Store{row, plainRow("NEXT", 1<<20)}, reconcile.Options{MakeMissing: true})
			if hub.change != nil {
				t.Fatalf("apply sent no %s", tc.written)
			}
			got := findingsOf(err)
			if len(got.other) != 1 || len(got.refused)+len(got.missing)+len(got.rooms) > 0 || reconcile.IsMomentary(err) {
				t.Fatalf("apply returned %v, want one error that is neither a refusal nor momentary", err)
			}
			for _, part := range append([]string{stream}, tc.names...) {
				if !strings.Contains(err.Error(), part) {
					t.Fatalf("apply's error %q does not name %s", err, part)
				}
			}
			if keys := changeKeys(changes); !slices.Equal(keys, tc.made) {
				t.Fatalf("apply returned the changes %v beside its error, want %v", keys, tc.made)
			}
			if _, there := s.streamConfig(t, "NEXT"); there {
				t.Fatal("apply went on to the next row")
			}
		})
	}
}
