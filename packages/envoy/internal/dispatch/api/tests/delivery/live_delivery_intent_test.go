//go:build testhooks

package delivery_test

import (
	"context"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/rolesend"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

type acknowledgingOutboxPublisher struct {
	*apitest.RecordingOutboxPublisher
}

func (p acknowledgingOutboxPublisher) WindowUntil(func() time.Time) bus.Sender { return p }

func (acknowledgingOutboxPublisher) AcknowledgedAt(<-chan error) time.Time { return time.Now() }

func TestAMessageSentThroughTheRoleServiceHasNoBusTime(t *testing.T) {
	t.Parallel()
	for _, outcome := range []rolesend.Outcome{rolesend.Delivered, rolesend.Stored} {
		t.Run("the role service answers "+string(outcome), func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			rig := newRoleSendRig(t)
			if _, err := rig.database.Pool.Exec(ctx, `update event_delivery_state set published_at = now() where published_at is null`); err != nil {
				t.Fatalf("record the issue's own events as published: %v", err)
			}
			rig.sender.tell(rolesend.Answer{Outcome: outcome})
			registry := metrics.New()
			api.ServerDepsForTest(rig.server).Events.TimeDeliveries(events.NewLiveDelivery(registry, clock.Real()))
			publisher := acknowledgingOutboxPublisher{&apitest.RecordingOutboxPublisher{}}
			var stops []func()
			testserver.RunRelayBesideUntil(t, rig.server, publisher, func(end func()) {
				stop := sync.OnceFunc(end)
				stops = append(stops, stop)
				testcleanup.Add(t, stop)
			})

			response := apitest.DispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+rig.issue+"/messages",
				map[string]any{"body": "For the role.", "target": "role:" + servedRole, "delivery": "steer"}, "alice")
			if response.Code != http.StatusCreated {
				t.Fatalf("write the message: status=%d body=%s", response.Code, response.Body.String())
			}
			message := apitest.DecodeBody[struct {
				ID string `json:"id"`
			}](t, response)
			testwait.Until(t, "every event to be published", func() (int, bool) {
				var owed int
				if err := rig.database.Pool.QueryRow(ctx, `select count(*) from event_delivery where published_at is null`).Scan(&owed); err != nil {
					t.Fatalf("count the unpublished events: %v", err)
				}
				return owed, owed == 0
			})
			for _, stop := range slices.Backward(stops) {
				stop()
			}

			if asked, copies := len(rig.sender.requests()), publisher.CopiesOf(t, "message.created", message.ID); asked != 1 || len(copies) == 0 {
				t.Fatalf("the role service got %d sends of the message and the bus acknowledged it on the topics %v, want one and at least one topic", asked, slices.Sorted(maps.Keys(copies)))
			}
			text := string(registry.Text(events.LiveDeliveryUntimedMetric))
			if want := events.LiveDeliveryUntimedMetric + `{path="bus",reason="no_bus_answer"} 1`; !slices.Contains(strings.Split(text, "\n"), want) {
				t.Errorf("the untimed deliveries are\n%s\nwant %s: the message's event alone", text, want)
			}
		})
	}
}
