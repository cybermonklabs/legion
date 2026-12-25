//envoyboundary:allow import github.com/sjawhar/envoy/internal/bus dispatch://INFRA-7349
package outbox

import (
	"context"
	"errors"
	"log/slog"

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
// fast batch of the window (laneRun, Deps.LaneWindow) and answers the run, which sendChains waits
// for before it returns, so no batch of a lane outlives the pass that sent it; it answers nil where
// c's next send goes alone. A lane sends its next run only once every send of the run before it is
// answered: one batch in flight per lane. The sends the batch's answers cover settle as reached, in
// the chain's order. Where the batch stopped (bus.ErrBatchStopped), the rest goes again at once,
// one at a time, before the lane's next run (chain.alone, chain.stopRun), and the stop counts
// nothing; any other outcome settles the first send it does not cover as a single send's answer
// settles. An event an earlier pass or holder may have sent goes one publish at a time (laneRun).
// A run's outcome reaches its sends through a goroutine of its own, which holds no lane and writes
// no state of the batch's (launchRun). A chain takes on a later send of a run only once it has read
// an earlier answer of it, so the run's outcome is in by then, and a stop still reads every answer
// the batch gave (issue).
//
// A send the bus refuses before it is sent (bus.ErrRefused) goes in the batch in its own place as
// its stand-in (standInEnvelope), so the batch has no gap. Any other refusal, or a stand-in refused
// in its turn, cuts the run there, and the sends from the cut on go one at a time. A batch refused
// before it sent anything, answered as PublishBatchAsync returns, sends its run one at a time at
// once: read in its turn instead, another chain's lost connection could stop the pass first and
// leave the run unsent.
func issueRun(ctx context.Context, deps Deps, sender bus.Sender, c *chain, window int) *batchRun {
	if c.next < c.alone {
		return nil
	}
	run := laneRun(c, window)
	if len(run) < minLaneBatch {
		return nil
	}
	items := make([]bus.BatchItem, len(run))
	for i, send := range run {
		items[i] = runItem(send)
	}
	cut := len(run)
	var standIns []int
	for i, err := range batchRefusals(sender, items) {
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
		for j, err := range batchRefusals(sender, checked) {
			if err != nil {
				cut = min(cut, standIns[j])
			}
		}
	}
	if cut < len(run) {
		c.alone = c.next + cut + 1
	}
	if cut < minLaneBatch {
		return nil
	}
	outcome := sender.PublishBatchAsync(ctx, items[:cut]).Outcome
	var completed bus.BatchOutcome
	available := false
	select {
	case completed = <-outcome:
		if completed.Sent == 0 && errors.Is(completed.Err, bus.ErrBatchStopped) {
			deps.countWindow(completed)
			deps.noteBatches(completed.Err)
			c.alone = max(c.alone, c.next+cut)
			return nil
		}
		available = true
	default:
	}
	return launchRun(run[:cut], func() (int, error) {
		answered := completed
		if !available {
			answered = <-outcome
		}
		deps.countWindow(answered)
		deps.noteBatches(answered.Err)
		return answered.Stored, answered.Err
	})
}

func batchRefusals(sender bus.Sender, items []bus.BatchItem) []error {
	refusals, window := sender.BatchRefusals(items)
	if window == nil {
		return refusals
	}
	refusals = make([]error, len(items))
	for i := range refusals {
		refusals[i] = window
	}
	return refusals
}

func (c *chain) stopRun() {
	run, end := c.sends[c.next].run, c.next
	for end < len(c.sends) && c.sends[end].run == run {
		c.sends[end].run = nil
		end++
	}
	c.alone = max(c.alone, end)
}

type batchRun struct {
	done chan struct{}
}

// Buffered answers let a held-back chain leave them unread without leaking the batch's goroutine.
func launchRun(sends []*chainSend, outcome func() (covered int, err error)) *batchRun {
	run := &batchRun{done: make(chan struct{})}
	answers := make([]chan error, len(sends))
	for i, send := range sends {
		answers[i] = make(chan error, 1)
		send.answer, send.run = answers[i], run
	}
	go func() {
		defer close(run.done)
		covered, err := outcome()
		for i, answer := range answers {
			if i < covered {
				answer <- nil
			} else {
				answer <- err
			}
		}
	}()
	return run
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

// The refusal is for logging only: a later window must ask the bus again.
func (d Deps) noteBatches(err error) {
	if d.batchesRefused == nil {
		return
	}
	var stop *bus.BatchStopError
	switch {
	case errors.As(err, &stop) && stop.BatchesNotAllowed():
		if d.batchesRefused.CompareAndSwap(false, true) {
			slog.Warn("dispatch outbox: the stream takes no fast batch, so each lane sends one publish at a time")
		}
	case err == nil:
		if d.batchesRefused.CompareAndSwap(true, false) {
			slog.Warn("dispatch outbox: the stream takes fast batches again")
		}
	}
}
