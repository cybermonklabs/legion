package outbox

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func requireOutboxUnresolved(t *testing.T, logs *logtest.Recorder, subject, msgID string, want int) {
	t.Helper()
	var got int
	for _, record := range logs.Records() {
		if record.Message != "envoy logical publish ownership unresolved" {
			continue
		}
		fields := make(map[string]string)
		record.Attrs(func(attr slog.Attr) bool { fields[attr.Key] = attr.Value.String(); return true })
		if fields["producer"] != bus.ProducerDispatchOutbox || fields["subject"] != subject {
			continue
		}
		got++
		if record.Level != slog.LevelWarn || fields["message_id"] != msgID || fields["cause"] != "no_readback" {
			t.Errorf("unresolved WARN fields = %v at %s, want message_id=%s cause=no_readback", fields, record.Level, msgID)
		}
	}
	if got != want {
		t.Fatalf("outbox unresolved WARN count on %s = %d, want %d", subject, got, want)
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
			projectSubject := contracts.DispatchIssueSubject("TT", "T-1", "message.created")
			_, uri := testnats.Start(t)
			relay := testnats.StartReplyHoldRelay(t, uri, subject)
			client, err := bus.ConnectOwningStream([]string{relay.URL()}, bus.WithReplicas(1))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { bustest.Close(t, client) })
			rig := newRoleRigOn(t, uri, client, testnats.Connect(t, uri))
			event := logicalEvent(t, rig, nil)
			o, met := logicalOutbox(t, rig)
			start := func() <-chan struct{} {
				done := make(chan struct{})
				go func() { defer close(done); o.scan(context.Background(), unfenced{}) }()
				return done
			}
			baseline := 0
			copies := map[string]uint64{subject: 1, projectSubject: 0}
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
				requireOutboxPublishes(t, met, "jetstream", 0, 2, 0)
				copies[projectSubject] = 1
				requireOutboxStoredCopies(t, client, copies)
				if _, err := rig.database.Pool.Exec(context.Background(), `drop trigger refuse_seed_record on events`); err != nil {
					t.Fatal(err)
				}
				o.deps.publications.endHold()
				baseline = 2
			}
			done := start()
			awaitOutboxReply(t, relay)
			relay.Drop()
			if err := client.Connection().ForceReconnect(); err != nil {
				t.Fatal(err)
			}
			testwait.Receive(t, "the scan whose native reply was lost", done)
			requireOutboxPublishes(t, met, "jetstream", 0, baseline, 0)
			dueNow(t, rig.database, event.ID)
			testwait.Until(t, "the outbox client reconnected", func() (bool, bool) { connected := client.Connected(); return connected, connected })
			requireOutboxStoredCopies(t, client, copies)
			done = start()
			awaitOutboxReply(t, relay)
			if err := relay.Release(); err != nil {
				t.Fatal(err)
			}
			testwait.Receive(t, "the scan committed after its native Duplicate", done)
			if publishedAt(t, rig.database, event.ID) == nil {
				t.Fatal("native Duplicate handling did not commit publication")
			}
			records, retries := 1, 1
			if seeded {
				records, retries = 2, 2
			}
			requireOutboxPublishes(t, met, "jetstream", 1, records, retries)
			copies[projectSubject] = 1
			requireOutboxStoredCopies(t, client, copies)
			msgID := bus.ForwardMsgID(fmt.Sprintf("dispatch-%d", event.ID), subject)
			requireOutboxUnresolved(t, &logs, subject, msgID, 1)
			for _, destination := range []string{subject, projectSubject} {
				stored, err := client.NextStoredMessage(testwait.Context(t), destination, 1)
				wantID := bus.ForwardMsgID(fmt.Sprintf("dispatch-%d", event.ID), destination)
				if err != nil || stored.MsgID != wantID {
					t.Fatalf("native outbox message id on %s = %q (%v), want %q", destination, stored.MsgID, err, wantID)
				}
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
	event := logicalEvent(t, rig, new("session:s1"))
	met := metrics.New()
	deps := rig.deps()
	deps.Publishes = bus.NewPublishes(met)
	o := New(deps)
	turn := func(during func()) {
		t.Helper()
		ctx, cancel := context.WithCancel(store.WithTransactionTracking(context.Background()))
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
		testwait.Until(t, "both owner copies acknowledged before losing the session reply", func() (string, bool) {
			rr := httptest.NewRecorder()
			met.Handler().ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/metrics", nil))
			body := rr.Body.String()
			return body, strings.Contains(body, `envoy_logical_publish_records_total{producer="dispatch_outbox"} 2`+"\n")
		})
		relay.Drop()
		if err := client.Connection().ForceReconnect(); err != nil {
			t.Fatal(err)
		}
	})
	requireOutboxPublishes(t, met, "jetstream", 0, 2, 0)
	copies := map[string]uint64{
		contracts.LegacyDispatchIssueSubject("T-1", "message.created"): 1,
		contracts.DispatchIssueSubject("TT", "T-1", "message.created"): 1,
		subject: 1,
	}
	msgID := bus.ForwardMsgID(fmt.Sprintf("dispatch-%d", event.ID), subject)
	requireOutboxUnresolved(t, &logs, subject, msgID, 1)
	dueNow(t, rig.database, event.ID)
	testwait.Until(t, "the client reconnected for a later hold", func() (bool, bool) { connected := client.Connected(); return connected, connected })
	requireOutboxStoredCopies(t, client, copies)
	turn(func() {
		awaitOutboxReply(t, relay)
		if err := relay.Release(); err != nil {
			t.Fatal(err)
		}
	})
	if publishedAt(t, rig.database, event.ID) == nil {
		t.Fatal("later hold did not commit publication")
	}
	requireOutboxPublishes(t, met, "jetstream", 1, 2, 1)
	requireOutboxStoredCopies(t, client, copies)
	requireOutboxUnresolved(t, &logs, subject, msgID, 1)
}
