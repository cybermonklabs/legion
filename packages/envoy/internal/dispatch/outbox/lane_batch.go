//envoyboundary:allow import github.com/sjawhar/envoy/internal/bus dispatch://INFRA-7349
package outbox

import (
	"context"
	"errors"
	"log/slog"
	"sync"

	"github.com/sjawhar/envoy/internal/bus"
)

const (
	// DefaultLaneWindow is the lane window of a Deps whose LaneWindow is 0.
	DefaultLaneWindow = 2 * batchSize
	// MaxLaneWindow is the largest lane window: the most messages the bus sends as one fast batch.
	MaxLaneWindow = bus.MaxBatchMessages
	// A fast batch costs two round trips, its first message's answer and its commit's, so a shorter
	// run goes one at a time.
	minLaneBatch = 3
)

func (d Deps) laneWindow() int {
	if d.LaneWindow == 0 {
		return DefaultLaneWindow
	}
	return d.LaneWindow
}

// laneRun is the run of c's sends from its next that may go as one fast batch: up to window sends
// of the owner's topic family, ending before the first whose event already held a recorded form
// when the pass read it. An earlier pass or holder may have sent such an event, and on a stream
// with more than one copy a fast batch counts as stored a message whose earlier copy the stream has
// not committed yet, where a single publish answers that the message is still in process. Every
// send of a chain shares its key, so the chain's next send says whether it is the topic family's.
func laneRun(c *chain, window int) []*chainSend {
	if !ownerTopicSend(c.sends[c.next].dest) {
		return nil
	}
	end := c.next
	for end < len(c.sends) && end-c.next < window && !c.sends[end].event.formedAtRead {
		end++
	}
	return c.sends[c.next:end]
}

// issueRun sends the run of plain publishes of the owner's topic family from c's next send as one
// fast batch of the window (laneRun, Deps.LaneWindow), each send of the run taking the batch's own
// answer for it (bus.BatchSends.Answers), and reports whether c's next send is in flight, false
// where it goes alone. Where the batch's outcome is not in as PublishBatchAsync returns, it answers
// that outcome too, with the batch's place among the batches this process started
// (Deps.startBatch), which sendChains counts once the window has stopped (countWindow,
// noteBatches).
// A lane sends its next run only once every send of the run before it is answered: one batch in
// flight per lane. Each send the stream's answers cover settles reached, in the chain's order, as
// the bus reads the acknowledgement that covers it. Where the batch stopped (bus.ErrBatchStopped),
// the rest goes again at once, one at a time, before the lane's next run (chain.alone,
// chain.stopRun), and the stop counts nothing; any other answer settles the first send the batch
// did not cover as a single send's answer settles. An event an earlier pass or holder may have sent
// goes one publish at a time (laneRun).
//
// A send the bus refuses before it is sent (bus.ErrRefused) goes in the batch in its own place as
// its stand-in (standInEnvelope), so the batch has no gap. Any other refusal of a send - among them
// bus.ErrBatchSubjectTooLong, a subject a single publish takes and a batch message's longer reply
// leaves no room for - or a stand-in refused in its turn, cuts the run before that send, which goes
// alone, as it is, before the lane's next run. A refusal of the window itself, BatchRefusals'
// second answer (the hold's deadline, a failed pin, the window's stop or its fence), is c's next
// send's answer, and no send of the run goes, in a batch or alone. A batch refused before it sent
// anything, answered as PublishBatchAsync returns, sends its run one at a time at once: read in its
// turn instead, another chain's lost connection could stop the pass first and leave the run unsent.
func issueRun(ctx context.Context, deps Deps, sender bus.Sender, c *chain, window int) (bool, runOutcome) {
	if c.next < c.alone {
		return false, runOutcome{}
	}
	run := laneRun(c, window)
	if len(run) < minLaneBatch {
		return false, runOutcome{}
	}
	items := make([]bus.BatchItem, len(run))
	for i, send := range run {
		items[i] = runItem(send)
	}
	refusals, refused := sender.BatchRefusals(items)
	cut := len(run)
	var standIns []int
	for i, err := range refusals {
		if err == nil {
			continue
		}
		if !errors.Is(err, bus.ErrRefused) || run[i].standIn != nil {
			cut = i
			break
		}
		deps.replaceRefused(run[i], err)
		items[i].Item = routedEnvelope(run[i])
		standIns = append(standIns, i)
	}
	if len(standIns) > 0 {
		checked := make([]bus.BatchItem, len(standIns))
		for j, i := range standIns {
			checked[j] = items[i]
		}
		var again []error
		again, refused = sender.BatchRefusals(checked)
		for j, err := range again {
			if err != nil {
				cut = min(cut, standIns[j])
			}
		}
	}
	if refused != nil {
		run[0].answer = failedAnswer(refused)
		return true, runOutcome{}
	}
	if cut < len(run) {
		c.alone = c.next + cut + 1
	}
	if cut < minLaneBatch {
		return false, runOutcome{}
	}
	started := deps.startBatch()
	sends := sender.PublishBatchAsync(ctx, items[:cut])
	pending := runOutcome{started: started, answer: sends.Outcome}
	select {
	case completed := <-sends.Outcome:
		deps.countWindow(completed)
		deps.noteBatches(started, completed.Err)
		if completed.Sent == 0 && errors.Is(completed.Err, bus.ErrBatchStopped) {
			c.alone = max(c.alone, c.next+cut)
			return false, runOutcome{}
		}
		pending = runOutcome{}
	default:
	}
	for i, send := range run[:cut] {
		send.answer, send.batched = sends.Answers[i], true
	}
	return true, pending
}

type runOutcome struct {
	started uint64
	answer  <-chan bus.BatchOutcome
}

func (c *chain) stopRun() {
	end := c.next
	for end < len(c.sends) && c.sends[end].batched {
		c.sends[end].batched = false
		end++
	}
	c.alone = max(c.alone, end)
}

func (d Deps) countWindow(outcome bus.BatchOutcome) {
	switch {
	case outcome.Err == nil:
		d.Windows.Inc([2]string{"outcome", "batch"})
	case outcome.Sent > 0:
		d.Windows.Inc([2]string{"outcome", "stopped"})
	default:
		d.Windows.Inc([2]string{"outcome", "one_at_a_time"})
	}
}

type batchCapability struct {
	mu      sync.Mutex
	started uint64
	noted   uint64
	refused bool
}

func (d Deps) startBatch() uint64 {
	if d.batches == nil {
		return 0
	}
	d.batches.mu.Lock()
	defer d.batches.mu.Unlock()
	d.batches.started++
	return d.batches.started
}

// The refusal is for logging only: a later window must ask the bus again.
func (d Deps) noteBatches(started uint64, err error) {
	if d.batches == nil {
		return
	}
	var stop *bus.BatchStopError
	refused := errors.As(err, &stop) && stop.BatchesNotAllowed()
	if err != nil && !refused {
		return
	}
	d.batches.mu.Lock()
	defer d.batches.mu.Unlock()
	if started < d.batches.noted {
		return
	}
	d.batches.noted = started
	if refused == d.batches.refused {
		return
	}
	d.batches.refused = refused
	if refused {
		slog.Warn("dispatch outbox: the stream takes no fast batch, so each lane sends one publish at a time")
	} else {
		slog.Warn("dispatch outbox: the stream takes fast batches again")
	}
}
