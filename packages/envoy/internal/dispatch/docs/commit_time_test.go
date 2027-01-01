package docs

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
)

func TestADocumentWritesEventsAreTimedBeforeItsRoomIsReleased(t *testing.T) {
	t.Parallel()
	alice := model.Actor{Kind: "user", ID: "alice"}
	for _, row := range []struct {
		name  string
		write func(t *testing.T, service *Service, artifactID string)
	}{
		{"a joined write", func(t *testing.T, service *Service, artifactID string) {
			token := liveDocumentToken(t, service, artifactID)
			if err := joinedWrite(service, func(ctx context.Context) error {
				eventSink(ctx)(model.Event{ID: 1 << 40, Type: "ask.opened"})
				_, err := service.ReplaceText(ctx, artifactID, "First, again.\n", alice, token)
				return err
			}); err != nil {
				t.Fatalf("write the document: %v", err)
			}
		}},
		{"a settlement", func(t *testing.T, service *Service, artifactID string) {
			editAsConnectedPeer(t, service, artifactID, 1, alice, appendBlocks(t, ":::ask{#transport urgency=\"high\" multiple=\"false\"}\nWhich transport?\n:::\n"))
			settleCurrentGeneration(t, service, artifactID)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			service, artifactID := newTestService(t)
			service.settle = time.Hour
			seedServiceText(t, service, artifactID, "First.\n")
			settleCurrentGeneration(t, service, artifactID)
			if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
				t.Fatalf("load the room: %v", err)
			}
			state := service.lockExistingState(artifactID)
			if state == nil {
				t.Fatal("the loaded room has no state")
			}
			service.unlockState(artifactID, state)

			var mu sync.Mutex
			reading := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
			locked := map[time.Time]bool{}
			delivery := events.NewLiveDelivery(metrics.New(), clocktest.WithNow(clocktest.New(reading), func() time.Time {
				mu.Lock()
				defer mu.Unlock()
				reading = reading.Add(time.Second)
				free := state.mu.TryLock()
				if free {
					state.mu.Unlock()
				}
				locked[reading] = !free
				return reading
			}))
			service.events.TimeDeliveries(delivery)
			row.write(t, service, artifactID)
			times := storetest.CommitTimes{}
			delivery.SendLast(context.Background(), times)
			if len(times) == 0 {
				t.Fatal("the write sent no commit time, so nothing here is tested")
			}
			mu.Lock()
			defer mu.Unlock()
			for id, at := range times {
				if !locked[at] {
					t.Errorf("event %d is timed after its document's room was released, want at the commit that the room's lock covers", id)
				}
			}
		})
	}
}
