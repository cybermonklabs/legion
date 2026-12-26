package holdrecord_test

import (
	"context"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/holdrecord"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/topology"
)

func TestHeldWritesCarryNoNegativeTTL(t *testing.T) {
	_, uri := testnats.Start(t)
	conn := testnats.Connect(t, uri)
	t.Cleanup(conn.Close)
	legacy, err := conn.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()

	for _, tc := range []struct {
		name    string
		config  natsgo.StreamConfig
		subject string
		ttl     time.Duration
	}{
		{
			name:    "bucket_barrier",
			config:  natsgo.StreamConfig{Name: "KV_filled", Subjects: []string{"$KV.filled.>"}, MaxMsgsPerSubject: 1},
			subject: "$KV.filled.hold.barrier",
		},
		{
			name:    "notifications_barrier",
			config:  natsgo.StreamConfig{Name: topology.Stream, Subjects: []string{"notifications.team.>", topology.NotificationsBarrier}},
			subject: topology.NotificationsBarrier,
		},
		{
			name:    "mailboxes_barrier_keeps_positive_ttl",
			config:  natsgo.StreamConfig{Name: topology.MailboxStream, Subjects: []string{"notifications.envoy.mailbox.>"}, AllowMsgTTL: true},
			subject: topology.MailboxesBarrier,
			ttl:     72 * time.Hour,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := legacy.AddStream(&tc.config); err != nil {
				t.Fatalf("make %s: %v", tc.config.Name, err)
			}
			const holdID = "h-1"
			var seq uint64
			var err error
			if tc.config.Name == "KV_filled" {
				seq, err = holdrecord.Barrier(ctx, js, "filled", holdID)
			} else {
				seq, err = holdrecord.StreamBarrier(ctx, js, tc.config.Name, holdID)
			}
			if err != nil || seq == 0 {
				t.Fatalf("the barrier on %s answered sequence %d, %v", tc.config.Name, seq, err)
			}
			stored, err := legacy.GetMsg(tc.config.Name, seq)
			if err != nil {
				t.Fatalf("read %s at its acknowledged barrier %d: %v", tc.config.Name, seq, err)
			}
			if stored.Sequence != seq || stored.Subject != tc.subject || string(stored.Data) != holdID {
				t.Fatalf("%s holds %+v at its acknowledged barrier %d, want %s holding %q", tc.config.Name, stored, seq, tc.subject, holdID)
			}
			ttlValues := 0
			for name, values := range stored.Header {
				if !strings.EqualFold(name, "Nats-TTL") {
					continue
				}
				ttlValues += len(values)
				for _, value := range values {
					ttl, err := time.ParseDuration(value)
					if err != nil || ttl <= 0 || ttl != tc.ttl {
						t.Fatalf("%s's barrier carries Nats-TTL %q, want %s", tc.config.Name, value, tc.ttl)
					}
				}
			}
			wantTTLValues := 0
			if tc.ttl > 0 {
				wantTTLValues = 1
			}
			if ttlValues != wantTTLValues {
				t.Fatalf("%s's barrier carries %d Nats-TTL values, want %d: %v", tc.config.Name, ttlValues, wantTTLValues, stored.Header)
			}
		})
	}
}
