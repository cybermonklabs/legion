package outbox

import (
	"context"
	"errors"
	"log/slog"
	"sync"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/subjectnames"
)

const (
	// DefaultLaneWindow is the lane window of a Deps whose LaneWindow is 0.
	DefaultLaneWindow = 2 * batchSize
	// MaxLaneWindow is the largest lane window: the most messages the bus sends as one fast batch.
	MaxLaneWindow = bus.MaxBatchMessages
	// A fast batch costs two round trips, its first message's answer and its commit's, so a shorter
	// run goes one at a time.
	minLaneBatch        = 3
	maxGuardedLaneBatch = 200
)

func (d Deps) laneWindow() int {
	if d.LaneWindow == 0 {
		return DefaultLaneWindow
	}
	return d.LaneWindow
}

// batchable reports whether s may go in a fast batch: a plain publish - no role forward, no delivery
<<<<<<< HEAD
// intent, no copy decided behind a mention, no copy that nobody could judge (unjudged) - that waits
// for no send of another chain still open (chainSend.awaited).
=======
// intent, no copy decided behind a mention, no copy that nobody could judge (unjudged), none that Envoy
// is asked for first (askedSession) - that waits for no topic send still open (after).
>>>>>>> 0db96eb6b7ed7064f11f4664698cc65ca2ea9993
//
// A send whose event an earlier pass or holder may have sent when the pass read it (priorSends) goes
// alone: on a stream with more than one copy a fast batch counts as stored a message whose earlier
// copy the stream has not committed yet, where a single publish answers that the message is still in
// process.
func (s *chainSend) batchable() bool {
<<<<<<< HEAD
	if s.dest.forward != nil || s.dest.intent != nil || s.dest.postIntentComment != "" || s.dest.unjudged != nil ||
		s.dest.messageReplyID != "" || s.dest.controllerReplySession != "" || s.dest.architectReoffer != nil ||
		s.awaited() != nil || s.event.mayBeSent {
		return false
	}
	item := s.envelope()
	if !bus.RequiresControllerDeliveryClass(s.dest.subject, item) {
		return true
	}
	switch classifyPlannedSessionCopy(s, item).ControllerDelivery {
	case contracts.ControllerDeliveryDeliberate, contracts.ControllerDeliveryRoutine, contracts.ControllerDeliverySearch:
		return true
	default:
		return false
	}
}

func (s *chainSend) batchNeedsReservation() bool {
	item := s.envelope()
	return bus.RequiresControllerDeliveryClass(s.dest.subject, item) && ordinaryOutboxDelivery(classifyPlannedSessionCopy(s, item))
=======
	return s.dest.forward == nil && s.dest.intent == nil && s.dest.postIntentComment == "" && s.dest.unjudged == nil &&
		s.askedSession() == "" && (s.after == nil || s.after.passed()) && !s.event.mayBeSent
>>>>>>> 0db96eb6b7ed7064f11f4664698cc65ca2ea9993
}

// laneRun is the run of c's sends from its next that may go as one fast batch: up to window sends,
// ending before the first that is not batchable.
func laneRun(c *chain, window int) []*chainSend {
	if c.next == len(c.sends) {
		return nil
	}
	guarded := c.sends[c.next].batchNeedsReservation()
	if guarded {
		window = min(window, maxGuardedLaneBatch)
	}
	end := c.next
	for end < len(c.sends) && end-c.next < window && c.sends[end].batchable() && c.sends[end].batchNeedsReservation() == guarded {
		end++
	}
	return c.sends[c.next:end]
}

// issueRun sends the run of plain publishes from c's next send as one fast batch of the window
// (laneRun, Deps.LaneWindow), each send of the run taking the batch's own answer for it
// (bus.BatchSends.Answers), and reports whether c's next send is in flight, false where it goes
// alone. Where the batch's outcome is not in as PublishBatchAsync returns, it answers that outcome
// too, which sendChains counts once the window has stopped (countWindow, noteBatches). A chain sends
// its next run only once every send of the run before it is answered: one batch in flight per chain,
// beside those of the owner's other chains. Each send the stream's answers cover settles reached, in
// the chain's order, as the bus reads the acknowledgement that covers it. Past what the stream's
// answers cover, each send's own answer says whether the bus handed it to NATS (bus.ErrUnsent answers
// one it did not).
// Where the batch stopped (bus.ErrBatchStopped), the rest goes again at once, one at a time, before
// the chain's next run (chain.alone, chain.stopRun), and the stop counts nothing; any other answer
// settles the first send the batch did not cover as a single send's answer settles.
//
// A send the bus refuses before it is sent (bus.ErrRefused) goes in the batch in its own place as
// its stand-in (standInEnvelope), so the batch has no gap. Any other refusal of a send - among them
// bus.ErrBatchSubjectTooLong, a subject a single publish takes and a batch message's longer reply
// leaves no room for - or a stand-in refused in its turn, cuts the run before that send, which goes
// alone, as it is, before the chain's next run. A refusal of the window itself, BatchRefusals'
// second answer (the hold's deadline, a failed pin, the window's stop or its fence), is c's next
// send's answer, and no send of the run goes, in a batch or alone. A batch refused before it sent
// anything, answered as PublishBatchAsync returns, sends its run one at a time at once: read in its
// turn instead, another chain's lost connection could stop the pass first and leave the run unsent.
func issueRun(ctx context.Context, deps Deps, sender bus.Sender, c *chain, window int) (bool, <-chan bus.BatchOutcome) {
	if c.next < c.alone {
		return false, nil
	}
	run := laneRun(c, window)
	if len(run) < minLaneBatch {
		return false, nil
	}
	guarded := run[0].batchNeedsReservation()
	if guarded && !deps.ControllerDeliveryGate {
		return false, nil
	}
	items := make([]bus.BatchItem, len(run))
	for i, send := range run {
		items[i] = storedCopy(send.dest.subject, routedEnvelope(send))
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
		items[i] = storedCopy(run[i].dest.subject, routedEnvelope(run[i]))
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
		return true, nil
	}
	if cut < len(run) {
		c.alone = c.next + cut + 1
	}
	if cut < minLaneBatch {
		return false, nil
	}
	var sends bus.BatchSends
	if guarded {
		batch := make([]bus.AutomaticDeliveryBatchItem, cut)
		for i, item := range items[:cut] {
			sessionID, ok := subjectnames.AgentSession(item.Subject)
			if !ok {
				return false, nil
			}
			batch[i] = bus.AutomaticDeliveryBatchItem{SessionID: sessionID, Subject: item.Subject, Envelope: item.Item, MessageID: item.MsgID}
		}
		sends = sender.PublishAutomaticBatch(ctx, batch)
	} else {
		sends = sender.PublishBatchAsync(ctx, items[:cut])
	}
	pending := sends.Outcome
	select {
	case completed := <-sends.Outcome:
		deps.countWindow(completed)
		deps.noteBatches(completed)
		if completed.Sent == 0 && errors.Is(completed.Err, bus.ErrBatchStopped) {
			c.alone = max(c.alone, c.next+cut)
			return false, nil
		}
		pending = nil
	default:
	}
	for i, send := range run[:cut] {
		send.answer, send.batched, send.published = sends.Answers[i], true, plainSendKind(send.dest.subject)
		send.busAnswer = send.answer
	}
	return true, pending
}

func (c *chain) stopRun() {
	end := c.next
	for end < len(c.sends) && c.sends[end].batched {
		if end > c.next {
			c.sends[end].handedOff = busHandedOff(<-c.sends[end].answer)
		}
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
	noted   uint64
	refused bool
}

// The refusal is for logging only: a later window must ask the bus again.
func (d Deps) noteBatches(outcome bus.BatchOutcome) {
	if d.batches == nil {
		return
	}
	var stop *bus.BatchStopError
	refused := errors.As(outcome.Err, &stop) && stop.BatchesNotAllowed()
	if outcome.Err != nil && !refused {
		return
	}
	d.batches.mu.Lock()
	defer d.batches.mu.Unlock()
	if outcome.Gate <= d.batches.noted {
		return
	}
	d.batches.noted = outcome.Gate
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
