package outbox

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/attempts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// TestAnOwnerWaitsForTheRelaysLaunchedAheadBeforeItsLaneGoesBack: a batch gives an owner's lane
// back once the last chain of that owner has finished (settleOwners), and a chain held
// behind a send that will be retried finishes at once, while the relays it launched ahead of that
// send may still be running: their turn stops them before their listener sends, but they may
// still be claiming, resolving, or taking back what they wrote. Were the lane given back then,
// the scan's next batch could relay those same pending intents beside them, both relays carrying
// the intent's own claim, and the stale relay's undo could clear the pin the new one wrote
// (dispatch://INFRA-7343, R2, Decision 1). Three comments mentioning s-ahead, whose sends the
// stand-in answers 503 (a transport failure the relay retries), are on the issue's chain to
// s-ahead, and one batch (scanBatch) sends them on lanes whose wake the test counts. The first
// comment's relay starts once the second's and the third's are launched ahead of it, and those
// two are held until the first comment's try is recorded. The issue's lane is still the batch's
// as each of them answers, and the batch wakes the scan for no owner, as an owner given back
// while it was still sending would (lanes.releaseEarly). Once the batch returns, the lane is
// free, the first comment's event is backed off once - the batch's end settled the owner - and
// the two later intents are pending with no try counted.
func TestAnOwnerWaitsForTheRelaysLaunchedAheadBeforeItsLaneGoesBack(t *testing.T) {
	t.Parallel()
	const session = "s-ahead"
	listener := newStandInListener(t, map[string]string{session: answersOutage}, nil)
	rig := newRelayRig(t, listener)
	comments := make([]string, 3)
	intents := make([]model.DeliveryIntent, len(comments))
	for index := range comments {
		comments[index] = rig.mention(t, fmt.Sprintf("s-ahead, mention %d.", index+1), nil, "session:"+session)
		intents[index] = requireCommittedIntents(t, rig.database, comments[index], 1)[0]
	}

	deps := rig.deps(t)
	// The lanes of a scan of one batch, whose wake is the scan's own: an owner given back while
	// its batch is still sending gives it (lanes.releaseEarly), and one given back at the batch's
	// end does not (lanes.release).
	var wakes atomic.Int64
	deps.lanes = newLanes(func() { wakes.Add(1) })
	laneHeld := func() bool {
		deps.lanes.mu.Lock()
		defer deps.lanes.mu.Unlock()
		_, held := deps.lanes.inFlight[relayIssue]
		return held
	}
	launched := make(chan struct{}, len(intents)-1)
	gate := make(chan struct{})
	var mu sync.Mutex
	var givenBack []string
	relay := rig.relay
	deps.Intents = func(
		ctx context.Context, intent model.DeliveryIntent, turn *model.SendTurn, fence model.Fence,
	) (model.IntentOutcome, error) {
		if attempts.KeyOf(intent) == attempts.KeyOf(intents[0]) {
			// The first comment's relay starts once the two behind it are launched ahead of it,
			// so its answer finds them still running.
			for range len(intents) - 1 {
				select {
				case <-launched:
				case <-ctx.Done():
					return model.IntentOutcome{}, ctx.Err()
				}
			}
			return relay(ctx, intent, turn, fence)
		}
		launched <- struct{}{}
		select {
		case <-gate:
		case <-ctx.Done():
			return model.IntentOutcome{}, ctx.Err()
		}
		outcome, err := relay(ctx, intent, turn, fence)
		if !laneHeld() {
			mu.Lock()
			givenBack = append(givenBack, intent.ID)
			mu.Unlock()
		}
		return outcome, err
	}
	holder := holding(t, deps).instance

	var scanErr error
	scanned := make(chan struct{})
	go func() {
		defer close(scanned)
		_, scanErr = scanBatch(t.Context(), deps, unfenced{}, holder)
	}()
	open := sync.OnceFunc(func() { close(gate) })
	t.Cleanup(func() {
		open()
		<-scanned
	})

	awaitFailedTry(t, rig.database, intents[0].ID, 1)
	open()
	waitFor(t, "the batch to return", func() bool {
		select {
		case <-scanned:
			return true
		default:
			return false
		}
	})
	if scanErr != nil {
		t.Fatalf("the batch: %v", scanErr)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(givenBack) > 0 {
		t.Fatalf("the issue's lane was given back while the relays of the intents %v, launched ahead of the first comment's "+
			"retried send, were still running, want it held until they answered: a batch reading the issue then could relay "+
			"those intents beside them", givenBack)
	}
	if woke := wakes.Load(); woke != 0 {
		t.Fatalf("the batch woke the scan %d times, want none: it gave the issue's lane back while it was still sending, "+
			"with relays launched ahead on its chain to %s still running", woke, session)
	}
	if laneHeld() {
		t.Fatal("the issue's lane is still taken after the batch returned, want it given back at the batch's end")
	}
	first := eventOfPost(t, rig.database, "comment.created", comments[0])
	if row := readEventRow(t, rig.database, first); row.attempts != 1 || row.nextAttempt == nil || row.publishedAt != nil {
		t.Fatalf("the first comment's event %d reads attempt_count %d, next_attempt_at %v and published_at %v after the batch, "+
			"want it backed off once: the batch's end settles the owner whose relays launched ahead held it",
			first, row.attempts, row.nextAttempt, row.publishedAt)
	}
	for index, intent := range intents[1:] {
		if held := intentByID(t, rig.database, intent.ID); held.State != model.IntentPending || held.AttemptCount != 0 ||
			held.LastError != nil || held.NextAttemptAt != nil {
			t.Fatalf("comment %d's intent reads %+v after the batch, want it pending with no try counted: its relay's turn "+
				"stopped it behind the first comment's retried send", index+2, held)
		}
	}
}
