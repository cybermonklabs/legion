package outbox

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestEventsHeldBackBehindAFailedSingleSendGoAsOneBatch(t *testing.T) {
	t.Parallel()
	scene := newLaneScene(t, bus.WithPublishAcknowledgementClock(laneAckWait(300*time.Millisecond)))
	held := scene.proxy.WithholdPublishAck(bus.Stream, 1)
	defer held.Drop()
	first := scene.append(t, 1, 0, 0, 0)
	if end := scene.outbox.readPriorSends(t.Context()); end != "" {
		t.Fatalf("the read of the events before the take ended %q", end)
	}
	behind := scene.append(t, 20, 1, 0, 0)
	run := scene.scan(t)
	testwait.Receive(t, "the first event's publish stored with its answer withheld", held.Held())
	run.await(t)
	calls, singles := scene.publisher.snapshot()
	if len(calls) != 0 || len(singles) != 1 {
		t.Fatalf("setup: the first pass made %d batches and %d single publishes, want the first event's publish alone", len(calls), len(singles))
	}
	held.Drop()
	scene.makeDue(t)
	scene.scan(t).await(t)
	calls, singles = scene.publisher.snapshot()
	t.Logf("the second pass made %d batches and %d single publishes", len(calls), len(singles)-1)
	scene.requireSentAlone(t, 0, first)
	scene.requireOneCoveredBatch(t, 0, behind)
	scene.assertStored(t, append(first, behind...), "")
}
