//go:build testhooks

package docs

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestTheSettleTimerFiresOnDepsClockOnlyOnceTheClockReachesIt(t *testing.T) {
	t.Parallel()
	const settle = time.Hour
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "# First")
	fake := clocktest.New(time.Date(2026, 11, 28, 9, 0, 0, 0, time.UTC))
	deps := testServiceDeps(database)
	deps.Settle, deps.Clock = settle, fake
	service := newSeamService(t, deps)
	service.SetFormGate(formKept)
	seedServiceText(t, service, artifactID, "Before.\n")
	settleCurrentGeneration(t, service, artifactID)
	started := make(chan struct{}, 1)
	service.settleSeams.beforeSettleStart = func(room string) {
		if room != artifactID {
			return
		}
		select {
		case started <- struct{}{}:
		default:
		}
	}

	editLiveTree(t, service, artifactID, replaceRun("Before.", "After."))
	requireDueAt(t, fake, "the room's settlement after the write", fake.Now().Add(settle))
	select {
	case <-started:
		t.Fatal("the room's settlement started before the fake reached its timer")
	default:
	}
	fake.Advance(time.Nanosecond)
	testwait.Receive(t, "the room's settlement to start once the fake reached its timer", started)
}
