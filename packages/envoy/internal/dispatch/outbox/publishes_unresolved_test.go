package outbox

import (
	"context"
	"fmt"
	"log/slog"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/poolguard"
)

// requireOutboxUnresolved counts every unresolved-ownership WARN of the outbox in logs, whatever its
// subject, and requires want of them, each naming subject, msgID and cause no_readback: a WARN on
// another copy of the event is one more, not one left out.
func requireOutboxUnresolved(t *testing.T, logs *logtest.Recorder, subject, msgID string, want int) {
	t.Helper()
	var got int
	for _, record := range logs.Records() {
		if record.Message != "envoy logical publish ownership unresolved" {
			continue
		}
		fields := make(map[string]string)
		record.Attrs(func(attr slog.Attr) bool { fields[attr.Key] = attr.Value.String(); return true })
		if fields["producer"] != bus.ProducerDispatchOutbox {
			continue
		}
		got++
		if record.Level != slog.LevelWarn || fields["subject"] != subject || fields["message_id"] != msgID || fields["cause"] != "no_readback" {
			t.Errorf("unresolved WARN fields = %v at %s, want subject=%s message_id=%s cause=no_readback", fields, record.Level, subject, msgID)
		}
	}
	if got != want {
		t.Fatalf("outbox unresolved WARN count = %d, want %d, on %s", got, want, subject)
	}
}

func awaitOutboxReply(t *testing.T, relay *testnats.ReplyHoldRelay) {
	t.Helper()
	testwait.Until(t, "the native outbox acknowledgement held at the relay", func() (bool, bool) { held := relay.Held(); return held, held })
}

func TestOutboxNativeDuplicateLeavesLostAcknowledgementUnresolved(t *testing.T) {
	// Not parallel: captures the default logger.
	for _, seeded := range []bool{false, true} {
		t.Run(fmt.Sprintf("seeded=%t", seeded), func(t *testing.T) {
			var logs logtest.Recorder
			logtest.SetDefault(t, &logs)
			const subject = "notifications.dispatch.issue.T-1.message.created"
			_, uri := testnats.Start(t)
			relay := testnats.StartReplyHoldRelay(t, uri, subject)
			client, err := bus.ConnectOwningStream([]string{relay.URL()}, bus.WithReplicas(1))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { bustest.Close(t, client) })
			rig := newRoleRigOn(t, uri, client, testnats.Connect(t, uri))
			copies := watchIssueCopies(t, rig)
			event := logicalEvent(t, rig, nil)
			o, met := logicalOutbox(t, rig)
			start := func() <-chan struct{} {
				done := make(chan struct{})
				go func() { defer close(done); o.scan(context.Background(), unfenced{}) }()
				return done
			}
			baseline := 0
			if seeded {
				if _, err := rig.database.Pool.Exec(context.Background(), `
					create function refuse_seed_record() returns trigger language plpgsql as $$
					begin raise exception 'seed publication record refused'; end $$;
					create trigger refuse_seed_record before update of published_destinations on events
					for each row execute function refuse_seed_record();`); err != nil {
					t.Fatal(err)
				}
				done := start()
				awaitOutboxReply(t, relay)
				if err := relay.Release(); err != nil {
					t.Fatal(err)
				}
				testwait.Receive(t, "the earlier holder's native record", done)
				requireOutboxPublishes(t, met, copies, "jetstream", 0, 1, 0)
				if _, err := rig.database.Pool.Exec(context.Background(), `drop trigger refuse_seed_record on events`); err != nil {
					t.Fatal(err)
				}
				o.deps.publications.endHold()
				baseline = 1
			}
			done := start()
			awaitOutboxReply(t, relay)
			relay.Drop()
			if err := client.Connection().ForceReconnect(); err != nil {
				t.Fatal(err)
			}
			testwait.Receive(t, "the scan whose native reply was lost", done)
			requireOutboxPublishes(t, met, copies, "jetstream", 0, baseline, 0)
			dueNow(t, rig.database, event.ID)
			testwait.Until(t, "the outbox client reconnected", func() (bool, bool) { connected := client.Connected(); return connected, connected })
			done = start()
			awaitOutboxReply(t, relay)
			if err := relay.Release(); err != nil {
				t.Fatal(err)
			}
			testwait.Receive(t, "the scan committed after its native Duplicate", done)
			if publishedAt(t, rig.database, event.ID) == nil {
				t.Fatal("native Duplicate handling did not commit publication")
			}
			requireOutboxPublishes(t, met, copies, "jetstream", 1, baseline, 1)
			msgID := bus.ForwardMsgID(fmt.Sprintf("dispatch-%d", event.ID), subject)
			requireOutboxUnresolved(t, &logs, subject, msgID, 1)
			stored, err := client.NextStoredMessage(testwait.Context(t), subject, 1)
			if err != nil || stored.MsgID != msgID {
				t.Fatalf("native outbox message id = %q (%v), want %q", stored.MsgID, err, msgID)
			}
			o.deps.publications.endHold()
			requireOutboxUnresolved(t, &logs, subject, msgID, 1)
		})
	}
}

func TestOutboxPartialEventUnresolvedAtEndHoldIsNotRecoveredByLaterHold(t *testing.T) {
	// Not parallel: captures the default logger.
	var logs logtest.Recorder
	logtest.SetDefault(t, &logs)
	_, uri := testnats.Start(t)
	subject := contracts.LegacyAgentSubject("s1")
	relay := testnats.StartReplyHoldRelay(t, uri, subject)
	client, err := bus.ConnectOwningStream([]string{relay.URL()}, bus.WithReplicas(1))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { bustest.Close(t, client) })
	rig := newRoleRigOn(t, uri, client, testnats.Connect(t, uri))
	copies := watchIssueCopies(t, rig)
	event := logicalEvent(t, rig, new("session:s1"))
	met := metrics.New()
	deps := rig.deps()
	deps.Publishes = bus.NewPublishes(met)
	o := New(deps)
	turn := func(during func()) {
		t.Helper()
		ctx, cancel := context.WithCancel(poolguard.WithTransactionTracking(context.Background()))
		defer cancel()
		hold, _ := o.tryHold(ctx)
		if hold == nil {
			t.Fatal("outbox did not take its publisher hold")
		}
		o.afterServeWait = cancel
		ended := make(chan holdEnd, 1)
		go func() { ended <- o.publish(ctx, hold) }()
		during()
		testwait.Receive(t, "the publisher hold ended", ended)
	}
	turn(func() {
		awaitOutboxReply(t, relay)
		awaitOutboxRecords(t, met, copies)
		relay.Drop()
		if err := client.Connection().ForceReconnect(); err != nil {
			t.Fatal(err)
		}
	})
	requireOutboxPublishes(t, met, copies, "jetstream", 0, 1, 0)
	msgID := bus.ForwardMsgID(fmt.Sprintf("dispatch-%d", event.ID), subject)
	requireOutboxUnresolved(t, &logs, subject, msgID, 1)
	dueNow(t, rig.database, event.ID)
	testwait.Until(t, "the client reconnected for a later hold", func() (bool, bool) { connected := client.Connected(); return connected, connected })
	turn(func() {
		awaitOutboxReply(t, relay)
		if err := relay.Release(); err != nil {
			t.Fatal(err)
		}
	})
	if publishedAt(t, rig.database, event.ID) == nil {
		t.Fatal("later hold did not commit publication")
	}
	requireOutboxPublishes(t, met, copies, "jetstream", 1, 1, 1)
	requireOutboxUnresolved(t, &logs, subject, msgID, 1)
}
