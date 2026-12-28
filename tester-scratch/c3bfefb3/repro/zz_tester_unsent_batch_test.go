package outbox

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestEventsABatchNeverHandedOffGoAsOneBatchAtTheNextPass(t *testing.T) {
	t.Parallel()
	scene := newLaneScene(t, bus.WithPublishAcknowledgementClock(laneAckWait(300*time.Millisecond)))
	if end := scene.outbox.readPriorSends(t.Context()); end != "" {
		t.Fatalf("the read of the events before the take ended %q", end)
	}
	written := scene.append(t, 20, 0, 0, 0)
	lost := scene.proxy.Withhold(laneSubjects()[0], "lane-event-001-only")
	defer lost.Drop()
	run := scene.scan(t)
	testwait.Receive(t, "the batch's first message lost on the way", lost.Held())
	run.await(t)
	calls, singles := scene.publisher.snapshot()
	if len(calls) != 1 || calls[0].outcome.Sent != 1 || calls[0].outcome.Stored != 0 || len(singles) != 0 {
		t.Fatalf("setup: the first pass made batches %+v and %d single publishes, want one batch that handed off its first message alone", calls, len(singles))
	}
	lost.Drop()
	scene.makeDue(t)
	scene.scan(t).await(t)
	calls, singles = scene.publisher.snapshot()
	t.Logf("the second pass made %d batches and %d single publishes", len(calls)-1, len(singles))
	scene.requireOneCoveredBatch(t, 1, written[1:])
	scene.assertStored(t, written, "")
}
