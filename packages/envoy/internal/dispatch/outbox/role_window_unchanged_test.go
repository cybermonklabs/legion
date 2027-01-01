package outbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/subjectnames/subjectnamestest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/relaywire"
	"github.com/cybermonklabs/legion/packages/envoy/roleresolution"
	"github.com/cybermonklabs/legion/packages/envoy/roleresolution/roleresolutiontest"
	"github.com/cybermonklabs/legion/packages/envoy/sessiontiming"
)

func (r *roleRig) countingDepsJudgedBy(windows roleresolution.Windows) (Deps, *metrics.Registry) {
	registry := metrics.New()
	deps := r.depsJudgedBy(windows)
	deps.PublishFailures = registry.NewCounter("envoy_dispatch_outbox_publish_failures_total",
		"Destinations of an outbox publish attempt that were not reached")
	deps.RoleForwardsHeld = registry.NewCounter("envoy_dispatch_outbox_role_forwards_held_total",
		"Role forwards a holder's resolution held pending with nothing sent")
	return deps, registry
}

func probeRelaySubject(ctx context.Context, conn *natsgo.Conn, sessionID string) error {
	msg := natsgo.NewMsg(relaywire.DeliverSubject(sessionID))
	msg.Header.Set(relaywire.ConnectionProbeHeader, "1")
	_, err := conn.RequestMsgWithContext(ctx, msg)
	return err
}

func awaitNoRelayResponder(t *testing.T, conn *natsgo.Conn, sessionID string) {
	t.Helper()
	testnats.AwaitNoSubscription(t, conn, relaywire.DeliverSubject(sessionID))
	if err := probeRelaySubject(testwait.Context(t), conn, sessionID); !errors.Is(err, natsgo.ErrNoResponders) {
		t.Fatalf("probe %s's relay subject after its subscription closed: %v, want no responders", sessionID, err)
	}
}

func TestTheOutboxForwardsToARoleHolderInsideTheLiveWindow(t *testing.T) {
	t.Parallel()
	rig := newRoleRig(t)
	const role, holder = "window-holder", "ses_window_outbox_holder"
	alice := model.Actor{Kind: "user", ID: "alice"}
	roleTopic, holderSubject := subjectnamestest.RoleTopic(role), contracts.LegacyAgentSubject(holder)

	relay := testnats.Connect(t, rig.url)
	if _, err := relay.Subscribe(relaywire.DeliverSubject(holder), func(msg *natsgo.Msg) {
		_ = msg.Respond([]byte("done"))
	}); err != nil {
		t.Fatalf("subscribe the holder's relay subject: %v", err)
	}
	flushSubscriber(t, relay)
	rig.claim(t, role, holder, roleresolution.SessionEntry{MachineID: "test-machine", SelfSubscribed: true, Delivery: roleresolutiontest.DeliveryConsumer})
	if err := probeRelaySubject(testwait.Context(t), rig.conn, holder); err != nil {
		t.Fatalf("a probe of %s's relay subject while its subscriber holds it answered %v, want the subscriber's answer", holder, err)
	}
	relay.Close()
	awaitNoRelayResponder(t, rig.conn, holder)
	record, err := rig.sessions.Refresh(context.Background(), holder)
	if err != nil {
		t.Fatalf("read the holder's record: %v", err)
	}
	if record.Delivery != roleresolutiontest.DeliveryConsumer {
		t.Fatalf("the holder's record states delivery %q, want %q: the record a relay probe is asked about", record.Delivery, roleresolutiontest.DeliveryConsumer)
	}
	if record.UpdatedAt == 0 {
		t.Fatal("the holder's record carries no registration stamp")
	}
	registered := time.UnixMilli(record.UpdatedAt)
	live := roleresolution.Windows{Now: func() time.Time { return registered.Add(time.Second) }}
	if age := live.Now().Sub(registered); age >= sessiontiming.LiveWindow {
		t.Fatalf("the holder's last registration is %s old, want less than %s", age, sessiontiming.LiveWindow)
	}
	rig.silent(t, roleTopic)

	t.Run("the outbox forwards an event routed to the role to the holder's own subject and publishes it", func(t *testing.T) {
		deps, registry := rig.countingDepsJudgedBy(live)
		event := rig.routedEvent(t, "T-1", role, alice)

		holding(t, deps).scan(context.Background(), unfenced{})

		attempts, failure, destinations := eventState(t, rig.database, event.ID)
		if publishedAt(t, rig.database, event.ID) == nil {
			t.Fatalf("the event routed to %s was not published: attempt_count %d, publish_error %s; want it forwarded to %s, live inside its window",
				role, attempts, publishFailure(failure), holder)
		}
		if attempts != 0 || failure != nil || !slices.Contains(destinations, roleTopic) {
			t.Fatalf("attempt_count %d, publish_error %s, published_destinations %v: want no attempt, no error and the role route recorded",
				attempts, publishFailure(failure), destinations)
		}
		if copies := storedCopies(t, rig.client, holderSubject); copies != 1 {
			t.Fatalf("the stream holds %d messages on %s, want the one forward", copies, holderSubject)
		}
		ctx := testwait.Context(t)
		stored, err := rig.client.LastStoredMessage(ctx, holderSubject)
		if err != nil {
			t.Fatalf("read the forward on %s: %v", holderSubject, err)
		}
		var forward contracts.Envelope
		if err := json.Unmarshal(stored.Data, &forward); err != nil {
			t.Fatalf("decode the forward on %s: %v", holderSubject, err)
		}
		if forward.EventID != fmt.Sprintf("dispatch-%d", event.ID) || forward.Topic != roleTopic {
			t.Fatalf("the forward on %s carries event id %q on topic %q, want the role forward of event %d",
				holderSubject, forward.EventID, forward.Topic, event.ID)
		}
		if body := failureReasons(t, registry); strings.Contains(body, "envoy_dispatch_outbox_role_forwards_held_total{") {
			t.Errorf("/metrics body = %q counts a hold, want the forward sent", body)
		}
	})

	t.Run("past the live window the outbox holds the event pending for the holder as unresponsive", func(t *testing.T) {
		past := roleresolution.Windows{Now: func() time.Time { return registered.Add(sessiontiming.LiveWindow + 30*time.Second) }}
		if age := past.Now().Sub(registered); age <= sessiontiming.LiveWindow || age >= roleresolution.GoneHorizon {
			t.Fatalf("the holder's last registration is %s old at the moved clock, want more than %s and less than %s", age, sessiontiming.LiveWindow, roleresolution.GoneHorizon)
		}
		deps, registry := rig.countingDepsJudgedBy(past)
		event := rig.routedEvent(t, "T-2", role, alice)
		before := storedCopies(t, rig.client, holderSubject)

		holding(t, deps).scan(context.Background(), unfenced{})

		if published := publishedAt(t, rig.database, event.ID); published != nil {
			t.Fatalf("the event routed to %s was published at %s, want it pending for its unresponsive holder", role, published)
		}
		attempts, failure, destinations := eventState(t, rig.database, event.ID)
		if attempts != 1 || failure == nil || !strings.Contains(*failure, "is unresponsive") ||
			strings.Contains(strings.Join(destinations, ","), contracts.RoleTopicPrefix) {
			t.Fatalf("attempt_count %d, publish_error %s, published_destinations %v: want it backed off naming the unresponsive holder with the role route still pending",
				attempts, publishFailure(failure), destinations)
		}
		if body := failureReasons(t, registry); !strings.Contains(body, `envoy_dispatch_outbox_role_forwards_held_total{holder_state="unresponsive"} 1`) {
			t.Errorf("/metrics body = %q, want the forward counted held under unresponsive", body)
		}
		if copies := storedCopies(t, rig.client, holderSubject); copies != before {
			t.Errorf("the stream holds %d messages on %s after the scan, want the %d before it: nothing is sent to an unresponsive holder", copies, holderSubject, before)
		}
		if claimed, err := rig.registry.RoleHolder(role); err != nil || claimed != holder {
			t.Errorf("the claim after the scan names %q (%v), want the unresponsive holder's kept", claimed, err)
		}
	})
}
