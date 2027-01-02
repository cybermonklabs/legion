package outbox

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/subjectnames"
)

// destination is one subject an event is sent to, named by label and id in what a failure reports
// (`publish route "role:reviewer": …`), since a subject alone does not say which of the event's
// destinations it was. subject is also what published_destinations records once it is reached. A
// role route's subject is its role topic and role its role; forward is how the batch reaches the
// role's holder (resolveRoleHolders), nil for every other destination, which is published to subject
// itself.
type destination struct {
	subject                string
	topic                  string
	unnamed                error
	unjudged               error
	label                  string
	id                     string
	role                   string
	forward                *roleForward
	envelope               *contracts.Envelope
	coalescedSubject       string
	routineSession         string
	architectNotice        bool
	architectReoffer       *architectReoffer
	controllerDelivery     string
	controllerReplySession string
	// intent is non-nil for a delivery intent destination of this event (attempt 1, pending, its
	// place taken by no later attempt). intentHolder is the resolved role holder when the
	// intent targets a role (resolveRoleHolders), empty otherwise.
	intent       *model.DeliveryIntent
	intentHolder string
	// postIntentComment is non-empty on a non-intent copy of a comment event that has delivery
	// intents (D4): when this copy reaches its turn on the chain behind the intent, sendChains
	// evaluates decidePostIntentCopy, which skips it where a mention of postIntentTargets - the
	// mentions this event carries intents of - ended sent or queued for the session, keys it
	// under the failed mention's key where the newest ended failed, and holds it where one is
	// still pending. A copy that decision skips settles in sendState skipped, which sends nothing
	// and records nothing. An undecided copy, one kept only for an earlier mention of an edited
	// comment that had not reached the session as the edit's write recorded it (recipients.Statement)
	// or as the batch read it (destinations.keepsForMention), names the comment too, and the
	// attempts to reach the session up to the edit's own decide it (decideUndecidedCopy): the copy is
	// skipped where one was taken, held while one can still reach the session, and sent where none did:
	// under the key of the edit's own mention, whose answer was lost or which failed, else under the edit's.
	postIntentComment string
	postIntentTargets []string
	undecided         bool
	// postIntentLost are the ids of those of these intents whose answer was lost before the batch
	// read them (eventIntent.answerLost).
	postIntentLost        []string
	mentionCopyDeliberate *bool
	messageReplyID        string
	// Owner subjects and relay intents carry no reason.
	reason string
	// followsThread is whether this copy of a comment event goes to a session because it follows
	// the comment's thread, which the copy says (followerFrame).
	followsThread bool
	// wakes is the project of the issue that this copy wakes, where that is another one than the event's own issue
	// (taskDependentDestination).
	wakes string
}

const ownerTopicKey = "owner"

// destinationKey names the family a subject belongs to (planChains). The outbox keeps an owner's
// events in order within each family. Each notifications.agent.<session> subject is one family,
// whichever route reaches it: the issue's session route, an author or follower route, a previous
// claimant's notice. Every other form of that subject (subjectnames.OldForm), Dispatch's form
// included, is that session's family too, read before the owner's topic family, so it joins its
// session's chain and holds back no owner's chain. Every other subject under
// notifications.dispatch. belongs to that owner's topic family, including the form of an issue's
// subject without its project, which an event an older build sent has recorded, except a task
// dependency wake, which goes to an issue that does not own the event and so is a family of its
// own. A role route's key is its holder's (destination.key). The
// topic family is the one key that reaches sessions the outbox does not name, every session that
// follows the owner, so a send to it that has not gone holds back the owner's later events on
// every key, where a send to any other key holds back that key alone (planChains,
// chainSend.after).
func destinationKey(subject string) string {
	return recordedKeyLane(subjectnames.OldForm(subject))
}

func recordedKeyLane(key string) string {
	if strings.HasPrefix(key, dispatchTopicPrefix) && !strings.HasSuffix(key, "."+report.TaskDependencyChangedEvent) {
		return ownerTopicKey
	}
	return key
}

// key is the destination's key (destinationKey). A role route's forward goes to its holder, so its
// key is the holder's agent subject, the key of every other route to the same session: a role
// forward and a session, author or follower route to one session share one chain, and an earlier
// event whose role route has not reached the holder holds the holder's later events back. What the
// role route records once reached is its role topic, not the holder's subject: a role route reached
// is reached for good, so a retry of its event skips the forward even when the role has moved to
// another holder since, and the role topic is the one subject every later read of the event knows
// that route by (planChains, resolveRoleHolders). A role route with no holder known - its claim
// could not be read, or churned - is keyed on the old form of its role topic, which names no project.
func (d destination) key() string {
	if d.intent != nil {
		return intentKey(*d.intent, d.intentHolder)
	}
	if d.forward != nil && d.forward.holder != "" {
		return contracts.LegacyAgentSubject(d.forward.holder)
	}
	return destinationKey(d.subject)
}

func (d destination) orderKey(event *batchEvent) string {
	key := d.key()
	if d.mentionCopyDeliberate != nil && *d.mentionCopyDeliberate {
		return key
	}
	if d.intent == nil && guardedDestination(event, d) {
		return routineOutboxKey(key)
	}
	return key
}

type batchEvent struct {
	pendingEvent
	copyForm         subjectnames.SessionCopyForm
	fullCountPayload bool
	asksSessions     bool
	item             contracts.Envelope
	// delivered is the set of the event's published_destinations and of its refused_destinations
	// (recordedSet): every subject the event sends nothing to again.
	// destinationsOf are every destination the event has; resolveErr is why the list ends short,
	// when it does, and resolveLost that the error is the batch's context ending (a
	// recipient read the process's stop cancelled), which releases the event rather than backing
	// it off.
	delivered         recordedSet
	destinationsOf    []destination
	resolveErr        error
	resolveLost       bool
	directRefusals    map[string]struct{}
	awaitingArchitect architectWait
	// incomplete is that the list ends at a recipient read that failed (unansweredRecipients): the
	// sessions that read would add are unknown, so the event holds its owner's later events back
	// from every session key its list neither names nor it already reached or had refused
	// (planChains).
	incomplete bool
	unread     bool
	intents    []eventIntent
	sends      []*chainSend
	// held are the earlier events of the owner that held a destination of this one back without a
	// send of this batch: one that is not due, or one whose list is incomplete (planChains).
	held             []blocker
	outcome          outcome
	accountedIntents []string
}

func newBatchEvent(pending pendingEvent, copyForm subjectnames.SessionCopyForm) *batchEvent {
	delivered := recordedSetOf(pending.destinations)
	for subject := range pending.refused {
		delivered.add(subject)
	}
	return &batchEvent{pendingEvent: pending, delivered: delivered, copyForm: copyForm}
}

// skippedSubject reports whether the batch made no send at all to subject for this event
// (sendState skipped): the copy of a comment whose mention's own intent delivered it to that
// session (decidePostIntentCopy, D4). Nothing went there, so the event owes it nothing, as a role
// route reached with nothing to send owes nothing (owedKeys).
func (e *batchEvent) skippedSubject(subject string) bool {
	for _, send := range e.sends {
		if send.state == skipped && send.dest.subject == subject {
			return true
		}
	}
	return false
}

// blocker is what held an event's send to a destination back: an earlier event of its owner that
// had that destination unreached, or, on any key, the owner's topic family neither reached nor
// refused for good, or, on a routine key, the deliberate key of the same session unreached; or
// whose list is incomplete and neither names nor reached it. It is either an event of the batch,
// whose outcome then says when the held one is tried again - its send to the destination failed or
// waits on a mention, or its send that this one waited for (chainSend.after,
// chainSend.afterDeliberate) failed or waits on a mention, or its recipient read failed - or one
// that is not due, until its nextAttempt. It is never the held event itself: the copies of one
// event have no order among themselves, so the batch reads a blocker only for the owner's later
// events, and the outcome read of one is always an outcome the batch has settled already
// (planChains, holdBack).
type blocker struct {
	event *batchEvent
	until *time.Time
}

type sendState int

const (
	// unsent: the send was never made: the batch stopped first (NATS unreachable, the publisher
	// hold's deadline passed, the process stopping), the bus refused it before its write for a cause
	// of the window's own (its stop, the hold's deadline, a connection it could not use, the reply
	// path's fence) or the fast batch it was in ended before the bus handed it to NATS
	// (bus.ErrUnsent), or, behind an unsent or lost send of its chain, its relay answered that it
	// made no send, or that the role service made none (model.ErrRelayUnsent, relayIntentDestination).
	unsent sendState = iota
	reached
	// refused: NATS refused the envelope in a way no retry changes (bus.ErrRefused), and then
	// refused its stand-in too, or Envoy said that the session may not have the copy
	// (privateCopyRefused). The chain goes on past it, and the event records the subject in
	// refused_destinations, not in published_destinations, so it never sends it again
	// (settleEvent, recordBatch).
	refused
	// failed: NATS answered the send with a failure of the envelope: a denial, no acknowledgement
	// on a connection still current, or another error; or nats.go refused it before its write for a
	// cause of its own (bus.ErrUnsent wrapping none of the window's causes), such as a server that
	// takes no headers, which can come again on every scan.
	failed
	// lost: the send met a lost connection, a reply path the fence found shut, the hold's deadline
	// or the pass's stop before its answer, so whether it landed is unknown, or it never went, and
	// it is no fault of the event. A refused send whose stand-in the batch stopped before it went is
	// lost too: the next scan sends the event again, and its stand-in. So is a send that went out
	// behind an unsent or lost send of its chain and was not acknowledged before the stop, and a
	// send a fast batch handed to NATS that the pass stopped before it went again alone
	// (sendChains).
	lost
	// held: an earlier send of the chain failed, or the earlier event's send this one waited for
	// (chainSend.after, chainSend.afterDeliberate) failed or was held back itself, so this one was
	// not made.
	held
	// skipped: the batch decided to make no send to this destination at all - the copy of a
	// comment whose mention's own intent delivered it to that session (decidePostIntentCopy, D4).
	// Nothing was offered to NATS, so the event records the subject in neither
	// published_destinations nor refused_destinations and owes it nothing (settleEvent,
	// owedKeys): that record is what says a session was sent the event (deliveryaudit,
	// deliveredGraph), and this copy was sent to nobody. The chain goes on past
	// it (chainSend.passed).
	skipped
	waiting
)

// chainSend is one send of a chain: event's envelope to dest. Its answer is classified once, as it
// settles (sendChains): state, and the facts the batch reads back - fenced, the send refused for
// the publisher hold's deadline (bus.ErrWindowDeadline), connection, the send failed for the
// connection, lost to it (bus.ErrUnavailable) or not acknowledged on it (bus.ErrNotAcknowledged),
// and handedOff, the send went or may have gone though its state does not say so: a fast batch of the
// pass handed it to NATS, which the send's own answer from that batch says (busHandedOff), or its
// relay, launched ahead of a chain that was then held back, answered so (answerSaysSent).
type chainSend struct {
	event              *batchEvent
	dest               destination
	answer             <-chan error
	busAnswer          <-chan error
	relayedAt          time.Time
	state              sendState
	err                error
	fenced, connection bool
	// heldBy is the event whose failed or waiting send held this one back: an earlier send of this
	// chain, of an earlier event or of this very one (settleEvent), or the topic send this one
	// waited for (after), or the send that held that one back.
	heldBy *batchEvent
	// after is, on a send to any key but the owner's topic family, the last send to that family
	// the batch makes for an earlier event of the owner, nil when there is none: this send is made
	// only once that one reached the topic family or was refused for good, and is held back when
	// that one failed or was held back itself (planChains, sendChains).
	after *chainSend
	// afterDeliberate is, on a routine send (routineOutboxKey), the last send the batch makes for
	// an earlier event of the owner on the deliberate key of the same session, nil when there is
	// none: this send is made only once that one reached the session, was refused for good or was
	// skipped, and is held back when that one failed, waits on a mention or was held back itself,
	// so a routine copy never overtakes the owner's earlier deliberate mail to a session. No
	// deliberate send waits for a routine one (planChains).
	afterDeliberate *chainSend
	// standIn is the envelope this send carries once NATS refused the event's own
	// (standInEnvelope): the same event with its payload left out. It is set once, so a
	// stand-in NATS refuses too settles the send refused.
	standIn *contracts.Envelope
	// intentDecided is that D4's rule has been evaluated for this copy (decidePostIntentCopy),
	// and intentKey the dedupe key it gave it, "" where it gave none. The decision is read once
	// and kept, so a stand-in of a copy NATS refused carries the key the copy itself carried -
	// the failed mention's, which a host that holds that mention drops it by - rather than the
	// event's own.
	intentDecided bool
	intentKey     string
	// turn is the turn an intent's send was launched with (model.SendTurn), nil for every other
	// send: its relay sends only once the intent before it on the chain handed its turn on.
	// launchedAhead is that the send was launched before it was the chain's next (sendChains,
	// chainRelayWindow) and its answer has not been read yet: its relay may still be running, so
	// its owner is settled at the batch's end and not before (settleOwners, in publishBatch).
	turn          *model.SendTurn
	launchedAhead bool
	batched       bool
	handedOff     bool
	published     string
	triedAt       time.Time
	// tryOpened is that the batch wrote before its sends that this one's try begins (openRoleTries).
	tryOpened bool
}

func busHandedOff(err error) bool {
	return !errors.Is(err, bus.ErrUnsent) && !errors.Is(err, bus.ErrAutomaticDeliveryNotStarted) &&
		!errors.Is(err, bus.ErrAutomaticDeliveryIneligible)
}

// awaited is the send of another chain that this one waits for and that has not passed yet (after,
// then afterDeliberate), nil when it waits for none.
func (s *chainSend) awaited() *chainSend {
	for _, earlier := range [...]*chainSend{s.after, s.afterDeliberate} {
		if earlier != nil && !earlier.passed() {
			return earlier
		}
	}
	return nil
}

func (s *chainSend) envelope() contracts.Envelope {
	if s.dest.envelope != nil {
		return *s.dest.envelope
	}
	return s.event.item
}

func (s *chainSend) useStandIn(item contracts.Envelope) error {
	if s.event.event.Type == model.ControllerFeedEventType {
		manifest, feed, err := contracts.DispatchControllerFeedManifest(item)
		if err != nil {
			return err
		}
		if !feed {
			return fmt.Errorf("event %q does not carry its controller feed", item.EventID)
		}
		s.standIn = &manifest
		return nil
	}
	standIn := standInEnvelope(item)
	s.standIn = &standIn
	return nil
}

func controllerFeedNeedsManifest(publisher Publisher, form subjectnames.SessionCopyForm, project, holder string, item contracts.Envelope) bool {
	sizer, ok := publisher.(interface {
		RelayFrameTooLarge(string, contracts.Envelope, string, bus.Keep) error
	})
	if !ok {
		return false
	}
	placed, _ := form.Place(project, holder)
	item.DedupeKey = contracts.RoleForwardDedupeKey(item, holder)
	return sizer.RelayFrameTooLarge(placed.Subject, item, bus.ForwardMsgID(item.DedupeKey, contracts.LegacyAgentSubject(holder)), bus.Keep{}) != nil
}

// chainRelayWindow is how many intents of one chain relay at once, in a batch's chain of one
// (owner, destination key) (sendChains) and in the intent pass's lane of one (relayIntentLane).
// Each relay waits for its turn (model.SendTurn) before its listener send, so the sends still go
// one after another, in the chain's order, while each intent's reads, claim, resolution and
// settle overlap the sends beside it. Four, the size of the relay's own pool (store.relayPoolSize,
// unexported there): a relay holds a connection of that pool only for one statement or one short
// transaction at a time, and never while it waits for its turn.
const chainRelayWindow = 4

func answerSaysSent(err error) bool {
	return busHandedOff(err) && !errors.Is(err, errIntentSettledUnsent) && !errors.Is(err, model.ErrRelayUnsent)
}

func (s *chainSend) sent() bool {
	if s.handedOff {
		return true
	}
	if !answerSaysSent(s.err) {
		return false
	}
	if s.dest.forward != nil && s.dest.forward.skip != "" || s.heldByHolder() != nil || s.dest.unjudged != nil || errors.Is(s.err, errPastRoleLimit) {
		return false
	}
	switch s.state {
	case unsent, held, skipped, waiting:
		return false
	}
	return !s.fenced
}

// passed reports whether the chain goes on past this send: its destination was reached, NATS
// refused it for good, or the batch made no send to it at all (skipped). Every other state -
// unsent, held, failed, lost - stops the chain where it is: no later send of it is made, and behind
// an unsent or lost one only the sends that went out already are still settled (sendChains).
func (s *chainSend) passed() bool {
	if s.state == waiting {
		_, orderChanged := errors.AsType[*model.IntentOrderChanged](s.err)
		return orderChanged || errors.Is(s.err, errMentionCopyOrderChanged)
	}
	return s.state == reached || s.state == refused || s.state == skipped
}

// heldByHolder is the hold behind a send that sent nothing and failed nothing: a role forward its
// holder's resolution held pending (roleForward.err), which never left this process, so it is a
// wait for the holder to answer rather than a publish failure (Deps.RoleForwardsHeld,
// waitForHolders). Every other send reports nil, a role forward NATS answered among them.
func (s *chainSend) heldByHolder() *roleForward {
	if forward := s.dest.forward; forward != nil && forward.err != nil {
		return forward
	}
	return nil
}

func (s *chainSend) awaitsRoleService() bool {
	var wait roleServiceWait
	return errors.As(s.err, &wait)
}

// chain is the sends of one owner's events to one destination key, in id order. Its next send is
// made only once the one before it reached its destination or was refused for good - a run of plain
// publishes goes as one fast batch, which the stream stores in order and never past a missing
// message (laneRun) - and once the earlier event's topic send it waits for
// (chainSend.after) reached the topic family or was refused for good; an intent's relay may start
// before that, launched ahead, and makes its listener send only once the intent before it handed
// its turn on (chainRelayWindow, sendChains). next is the send the loop reads next. owner is whose
// lane the chain runs in: a batch settles and releases an owner once every chain of that owner has
// finished (sendChains, publishBatch). Up to alone the chain's sends go one at a time: a stopped
// batch's rest, which goes again before the chain's next run, and a run its refusals cut short.
// afterLost is that a send of the chain settled unsent or lost: the loop then settles only the
// sends that went out behind it, each by its own answer (settledBehindLoss, in sendChains).
type chain struct {
	owner     string
	sends     []*chainSend
	next      int
	alone     int
	afterLost bool
}

func planMentionCopyOrder(ctx context.Context, deps Deps, events []*batchEvent) {
	for _, event := range events {
		if !deliberateMentionActor(event.event.Actor.Kind) {
			continue
		}
		for index := range event.destinationsOf {
			dest := &event.destinationsOf[index]
			if dest.postIntentComment == "" || dest.forward != nil || event.delivered.has(dest.subject) ||
				!guardedDestination(event, *dest) {
				continue
			}
			session, ok := subjectnames.AgentSession(dest.subject)
			if !ok {
				continue
			}
			copy, _ := readPostIntentCopyDecision(ctx, deps, dest.postIntentComment, event.event.ID, session, dest.postIntentTargets, dest.postIntentLost)
			dest.mentionCopyDeliberate = new(copy.deliberate(event.event))
		}
	}
}

// sendChains runs chains through sender, one window: the first send of every chain at once, in the
// order the chains were planned, and each chain's next send as soon as the answer to the one before
// it came back as reached or refused, so the chains proceed side by side and each one in order. A
// role route is forwarded to its holder with a Request (roleForward.send), or answered at once with
// why it stays pending. A failed send holds back the rest of its chain. A send that waits for an
// earlier event's topic send of its owner (chainSend.after) is made only once that send reached the
// topic family or was refused for good (a refused topic send is never made again, so nothing is
// left for the session to see first), its chain parked until then, and when the topic send failed
// or was held back itself, the waiting send and the rest of its chain are held back by the same
// event, as a failed send holds back the rest of its own chain. A routine send waits the same way
// for the owner's earlier deliberate send to its session (chainSend.afterDeliberate), and is held
// back also when that one waits on a mention. A topic send waits for no other chain, and a send on a
// deliberate key waits for none but the topic send, so every such wait ends at an answer on the
// owner's topic chain or on a deliberate chain, or when the batch stops.
// A send that meets a lost connection, a reply path the fence found shut or a passed deadline
// (bus.ErrUnavailable, which bus.ErrReplyPathShut wraps; bus.ErrWindowDeadline, the window
// refusing a send past the publisher hold's deadline) stops the batch: no further send of any
// chain is made, and every send already in flight, one launched ahead before the stop (below)
// among them, is still read and settled in its chain's order.
//
// Each send that did not reach its destination is counted once as it settles, under the reason it
// came to (deps.countPublishFailure), and a role forward its holder's resolution held pending under
// that holder's state instead (deps.countRoleForwardHeld), being a wait and no publish failure; a
// send the hold's deadline fenced, one the reply path's fence refused, one the stop left without an
// answer and one settled behind an unsent or lost send count nothing, none of them being an outcome
// NATS gave. A send the bus never handed to NATS counts nothing either, but for one it refused for
// NATS unreachable (bus.ErrUnavailable), which counts a failure as a send that met NATS unreachable
// does, so a pass that meets an outage still counts it, and one nats.go refused for a cause of its
// own, which counts a failure as a failed send does.
//
// A send NATS refuses (bus.ErrRefused) is made once more with the event's payload left out
// (standInEnvelope), on the same chain and in the same place, so a reader hears which event it
// is and reads the item itself. A stand-in refused in its turn settles the send refused: the
// chain goes on past it, and the event records the subject as refused, not reached. A batch
// that stops before the stand-in goes leaves the send lost, so the next scan sends the event
// again, and its stand-in after it.
//
// A chain sends its runs of plain publishes as fast batches, one batch in flight per chain
// (issueRun).
//
// The intent sends of a chain relay side by side, up to chainRelayWindow of them, and their
// listener sends still go one at a time and in the chain's order. Behind a chain's intent send in
// flight, each following send of the chain is launched ahead while it is an intent's, its after
// has passed and the batch has not stopped (launchAhead), with the turn of the send before it
// (model.SendTurn): its relay reads, claims, resolves and prepares at once, and waits for that
// turn before its listener send, so what overlaps is each intent's work before and after its
// send. Its answer is read once it is the chain's next, so the rest of the state machine reads it
// as any other send's, the batch having stopped or not: a chain whose next send was launched ahead
// takes it on as it is, its answer read at the pass's stop if ctx ended first (issue). A send that
// will be retried, an error, or a claim another sender holds releases its turn as not sent, which
// stops the turns behind it: the relays launched ahead of it then make no send and leave their
// intents pending, as the chain held behind it leaves them. A send launched ahead that the loop
// never read, its chain held back, is read before sendChains returns, so no relay it launched ahead
// outlives the batch.
//
// settled is called with each owner once, after the last chain of that owner has finished - its
// sends all answered, or the rest of them held back or never made - so the batch can settle,
// record and release that owner while the other owners' chains are still sending (publishBatch).
// The loop takes every answer that is in before it calls settled, so one call names every owner
// whose last answer was in by then: an owner that finishes alone is named at once, and the owners
// that finish while a call runs are named together in the next.
// A chain held back may leave relays it launched ahead still running, their answers unread: the
// batch then settles that owner at its end instead, after the read above (settleOwners).
//
// The keeps this batch makes share one record of what their own handovers delivered to a role's
// holder (keptHandovers, handOverKept), made here because it is this batch's: a handover writes
// no cursor, and keptHandovers' doc holds what the record is for.
func sendChains(ctx context.Context, deps Deps, hold fence, holder uuid.UUID, sender bus.Sender, chains []*chain, settled func(owners []string)) {
	if hold != nil {
		deps.holdDeadline = hold.Deadline
	}
	handed := newKeptHandovers()
	stopped := false
	var inflight []*chain
	// parked are the chains whose next send waits for a send of another chain that has no answer yet
	// (chainSend.awaited).
	var parked []*chain
	var outcomes []<-chan bus.BatchOutcome
	window := deps.laneWindow()
	left := map[string]int{}
	for _, c := range chains {
		left[c.owner]++
	}
	var ended []string
	finish := func(c *chain) {
		left[c.owner]--
		if left[c.owner] == 0 {
			ended = append(ended, c.owner)
		}
	}
	settleEnded := func() {
		owners := ended
		ended = nil
		settled(owners)
	}
	holdRest := func(c *chain, by *batchEvent) {
		for _, rest := range c.sends[c.next:] {
			if rest.batched {
				rest.handedOff = busHandedOff(<-rest.answer)
			}
			rest.state, rest.heldBy = held, by
		}
		c.next = len(c.sends)
		finish(c)
	}
	cut := func(c *chain) {
		for _, rest := range c.sends[c.next:] {
			if rest.handedOff {
				rest.state = lost
			}
		}
		c.next = len(c.sends)
		finish(c)
	}
	goOnBehind := func(c *chain) {
		if c.next < len(c.sends) && (c.sends[c.next].batched || c.sends[c.next].launchedAhead) {
			inflight = append(inflight, c)
			return
		}
		cut(c)
	}
	// launchAhead launches, behind c's intent send in flight at c.next, the intent sends that
	// follow it on c, in order, each with the turn of the send before it (model.SendTurn), so its
	// relay makes its listener send only once that one handed its turn on. It launches a send
	// while fewer than chainRelayWindow sends from c.next on are launched, the send is an intent's,
	// the sends of other chains it waits for (chainSend.awaited) have passed, and the batch has not
	// stopped, and stops at the first send that fails one of those. The loop reads each send it
	// launched once it is its chain's next, and the end of sendChains reads each the loop left unread.
	launchAhead := func(c *chain) {
		if c.next >= len(c.sends) || c.sends[c.next].dest.intent == nil {
			return
		}
		for k := c.next + 1; k < len(c.sends) && k-c.next < chainRelayWindow; k++ {
			send := c.sends[k]
			if send.launchedAhead {
				continue
			}
			if send.dest.intent == nil || send.awaited() != nil || stopped || ctx.Err() != nil {
				return
			}
			send.turn = model.NewIntentSendTurn(c.sends[k-1].turn, send.dest.intent.ID)
			send.answer = relayIntentDestination(ctx, deps, hold, holder, *send.dest.intent, send.turn, &send.relayedAt)
			send.launchedAhead = true
		}
	}
	issue := func(c *chain) {
		send := c.sends[c.next]
		// A later send of a run, and a send launched ahead, was issued before any stop: the chain
		// takes it on as its next as it is, so the loop settles its answer as any other send's,
		// read at the pass's stop if ctx ended first.
		if send.batched || send.launchedAhead {
			inflight = append(inflight, c)
			launchAhead(c)
			return
		}
		if stopped || ctx.Err() != nil {
			cut(c)
			return
		}
		if send.awaited() != nil {
			parked = append(parked, c)
			return
		}
		if send.dest.intent != nil {
			send.turn = model.NewIntentSendTurn(nil, send.dest.intent.ID)
			send.answer = relayIntentDestination(ctx, deps, hold, holder, *send.dest.intent, send.turn, &send.relayedAt)
			inflight = append(inflight, c)
			launchAhead(c)
			return
		}
		if issued, outcome := issueRun(ctx, deps, sender, c, window); issued {
			if outcome != nil {
				outcomes = append(outcomes, outcome)
			}
			inflight = append(inflight, c)
			return
		}
		// D4: for a copy of an event whose comment has delivery intents, evaluate the comment's
		// mention attempts right now, after any mention intent ahead of it on this chain settled.
		// The decision is made once and kept (chainSend.intentDecided), so the stand-in of a copy
		// NATS refused carries the key the copy carried and asks the attempts no second time.
		var copyDecision sendState
		var copyErr error
		if (send.dest.postIntentComment != "" || send.dest.messageReplyID != "") && !send.intentDecided {
			copyDecision, copyErr = decideIntentCopy(ctx, deps, send)
		}
		if sessionID := send.dest.controllerReplySession; sessionID != "" && copyDecision != skipped {
			controllers := readControllerRecipients(ctx, deps)
			if controllers.unread != nil {
				copyErr = controllers.unread
			} else if _, controller := controllers.holders[sessionID]; !controller {
				copyDecision, copyErr = skipped, nil
			}
		}
		switch {
		case copyErr != nil:
			send.answer = failedAnswer(copyErr)
			inflight = append(inflight, c)
			return
		case copyDecision != unsent:
			send.state = copyDecision
			send.answer = failedAnswer(nil)
			inflight = append(inflight, c)
			return
		}
		routed := routedEnvelope(send)
		if forward := send.dest.forward; forward != nil && forward.skip == "" {
			now := deps.now()
			if send.event.pastRoleLimit(send.dest.role, now) {
				send.answer = failedAnswer(errPastRoleLimit)
				inflight = append(inflight, c)
				return
			}
			if send.triedAt.IsZero() {
				send.triedAt = now
			}
		}
		switch forward := send.dest.forward; {
		case send.dest.unjudged != nil:
			send.answer = failedAnswer(send.dest.unjudged)
		case forward == nil:
<<<<<<< HEAD
			subject := send.dest.subject
			if bus.RequiresControllerDeliveryClass(subject, routed) {
				if !validOutboxDeliveryClass(routed.ControllerDelivery) {
					send.answer = failedAnswer(bus.ControllerDeliveryClassError(subject, routed))
					break
				}
				if ordinaryOutboxDelivery(routed) {
					sessionID, _ := subjectnames.AgentSession(subject)
					controllers := readControllerRecipients(ctx, deps)
					if controllers.unread != nil {
						send.answer = failedAnswer(controllers.unread)
						break
					}
					if _, controller := controllers.holders[sessionID]; controller {
						if routed.ControllerDelivery == contracts.ControllerDeliveryArchitect {
							send.event.awaitingArchitect = architectControllerPending
						}
						send.state, send.answer = skipped, failedAnswer(nil)
						break
					}
					old := routed
					old.Topic = subjectnames.OldForm(subject)
					messageID := bus.StoredMsgID(old)
					if copy := send.dest.architectReoffer; copy != nil {
						messageID = fmt.Sprintf("%s:returned:%s:%d", messageID, copy.StreamID, copy.Sequence)
					}
					send.answer, send.published = publishAutomaticCopy(ctx, deps, sessionID, subject, routed, messageID, nil), plainSendKind(subject)
					break
				}
			}
			send.answer, send.published = publishCopy(sender, subject, routed), plainSendKind(subject)
			send.busAnswer = send.answer
=======
			send.published = plainSendKind(send.dest.subject)
			if session := send.askedSession(); session != "" && send.standIn == nil {
				send.answer = askThenPublish(ctx, deps, sender, session, send.event.project(), send.dest.subject, routed, &send.busAnswer)
			} else {
				send.answer = publishCopy(sender, send.dest.subject, routed)
				send.busAnswer = send.answer
			}
>>>>>>> 0db96eb6b7ed7064f11f4664698cc65ca2ea9993
		case forward.err != nil:
			send.answer = failedAnswer(forward.err)
		default:
			var suppressed bool
			var err error
			routed = classifyOutboxRoleCopy(routed, send.event.event, send.dest.role)
			if forward.service == nil {
				suppressed, err = routineRoleCopyToController(ctx, deps, forward.holder, routed)
			}
			switch {
			case err != nil:
				send.answer = failedAnswer(err)
			case suppressed:
				send.state, send.answer = skipped, failedAnswer(nil)
			default:
				if send.event.event.Type == model.ControllerFeedEventType && send.standIn == nil &&
					controllerFeedNeedsManifest(deps.Publisher, deps.SessionCopyForm, forward.project, forward.holder, routed) {
					if err := send.useStandIn(routed); err != nil {
						send.answer = failedAnswer(err)
						break
					}
					routed = *send.standIn
				}
				send.answer = forward.send(ctx, deps, sender, routed, handed)
			}
		}
		inflight = append(inflight, c)
	}
	// unpark takes on each parked chain whose awaited send (chainSend.awaited: the topic send, then
	// on a routine key the earlier deliberate send to the session) has its answer: on to its send
	// when both reached their destination, were refused for good or skipped, and to its end when one
	// failed, waits on a mention or was held back, its sends held back by the event whose send
	// stopped it, the awaited send's own or the one that held it back. A batch that stopped makes no
	// further send, so a parked chain then ends with its sends unsent: its next send waits for
	// another send, so it was never launched ahead (launchAhead). The answer that ran it may also be
	// the send an intent send behind a chain's next waits for, so each chain in flight then launches
	// ahead what it now can.
	unpark := func() {
		taken := parked
		parked = parked[:0]
		for _, c := range taken {
			after := c.sends[c.next].awaited()
			switch {
			case stopped || ctx.Err() != nil:
				finish(c)
			case after == nil:
				issue(c)
			case after.state == failed, after.state == waiting:
				holdRest(c, after.event)
			case after.state == held:
				holdRest(c, after.heldBy)
			default:
				parked = append(parked, c)
			}
		}
		for _, c := range inflight {
			launchAhead(c)
		}
	}
	settledBehindLoss := func(c *chain, send *chainSend, err error) bool {
		if !c.afterLost {
			return false
		}
		switch {
		case err == nil, errors.Is(err, errIntentSettledUnsent):
			send.state = reached
		case !busHandedOff(err), errors.Is(err, model.ErrRelayUnsent):
			send.state = unsent
		default:
			send.state = lost
		}
		c.next++
		goOnBehind(c)
		return true
	}
	settle := func(index int, err error) {
		// Every answer may be the one a parked chain waits for, or the one that stopped the batch.
		defer unpark()
		c := inflight[index]
		inflight = append(inflight[:index], inflight[index+1:]...)
		send := c.sends[c.next]
		send.err = err
		send.fenced = errors.Is(err, bus.ErrWindowDeadline) || errors.Is(err, errIntentFenced)
		orderChange, orderChanged := errors.AsType[*model.IntentOrderChanged](err)
		if send.batched {
			send.handedOff = busHandedOff(err)
		}
		if settledBehindLoss(c, send, err) {
			return
		}
		if errors.Is(err, errIntentSettledUnsent) {
			err = nil
		}
		if send.batched && errors.Is(err, bus.ErrBatchStopped) {
			c.stopRun()
			issue(c)
			return
		}
		// NATS unreachable is the outage the publish-failure metric exists for, so the send that met
		// it, or that the bus refused for it before its write, is counted a failure, once; a send the
		// hold's deadline refused never left this process and is not, nor is one the reply path's
		// fence refused.
		unreachable := errors.Is(err, bus.ErrUnavailable) && !send.fenced && !errors.Is(err, bus.ErrReplyPathShut)
		windowCause := errors.Is(err, bus.ErrWindowStopped) || errors.Is(err, bus.ErrWindowDeadline) ||
			errors.Is(err, bus.ErrUnavailable)
		switch {
		case !busHandedOff(err) && windowCause:
			if unreachable {
				deps.countPublishFailure("failed")
			}
			send.state = unsent
			send.connection = errors.Is(err, bus.ErrUnavailable)
			stopped = stopped || send.fenced || send.connection
		case errors.Is(err, bus.ErrWindowStopped), lostToContextEnd(ctx, err):
			send.state = lost
		case send.state == skipped, send.state == waiting:
<<<<<<< HEAD
		case errors.Is(err, bus.ErrAutomaticDeliveryIneligible):
			if classifyPlannedSessionCopy(send, send.envelope()).ControllerDelivery == contracts.ControllerDeliveryArchitect {
				send.event.awaitingArchitect = architectControllerPending
			}
			send.state = skipped
		case errors.Is(err, bus.ErrAutomaticDeliveryNotStarted) && errors.Is(err, bus.ErrDeliveryPermitLost):
			send.state = waiting
		case send.dest.intent != nil && orderChanged:
			send.dest.intent.ControllerDelivery = orderChange.Class
			send.state = waiting
		case errors.Is(err, model.ErrEarlierDeliberateIntent), errors.Is(err, errMentionCopyOrderChanged),
			errors.Is(err, errIntentLeftToLaterRelease):
			send.state = waiting
=======
			// D4 decided this copy before any send was made: skipped, the mention having
			// delivered the comment to that session, or waiting for a mention still being sent
			// (issue, decidePostIntentCopy). There is no answer to read, the state is settled
			// already, and the chain is taken on from there.
>>>>>>> 0db96eb6b7ed7064f11f4664698cc65ca2ea9993
		case err == nil:
			if send.standIn != nil {
				// Logged here, where the stand-in is answered, rather than where it was made:
				// only now has it reached NATS.
				if send.event.event.Type == model.ControllerFeedEventType {
					slog.Info("dispatch outbox: sent a controller feed by reference",
						"event_id", send.event.event.ID, "topic", send.dest.subject)
				} else {
					slog.Warn("dispatch outbox: a stand-in went out with the payload left out",
						"event_id", send.event.event.ID, "topic", send.dest.subject)
				}
			}
			send.state = reached
		case errors.As(err, new(privateCopyRefused)):
			deps.log().Info("dispatch outbox: a session gets no copy of a private project's event",
				"event_id", send.event.event.ID, "topic", send.dest.subject, "reason", err)
			send.state = refused
		case errors.Is(err, errPastRoleLimit):
			send.state = refused
		case errors.Is(err, bus.ErrRefused):
			// Refused the same way however often it is retried (the envelope is past the server's
			// max payload, or its subject past NATS's limit or holding whitespace, as an unbounded
			// document slug or a bearer's session id can make it). It did not reach NATS, so it is
			// counted a refusal and logged. A stand-in refused in its turn is the same refusal,
			// already counted when NATS refused the payload it was made of, and counting it again
			// would count one event twice. A batch that stops before the stand-in goes counts and
			// logs the refusal again on the next scan, which sends the event again.
			if send.standIn != nil {
				slog.Error("dispatch outbox: the stand-in was refused too",
					"event_id", send.event.event.ID, "topic", send.dest.subject, "error", err)
				send.state = refused
				if send.event.event.Type == model.ControllerFeedEventType && (send.dest.forward == nil || send.dest.forward.service == nil) {
					send.state = failed
				}
				break
			}
			if _, final := endedForGood(err); final {
				deps.countPublishFailure("refused")
				send.state = refused
				break
			}
			deps.replaceRefused(send, err)
			if stopped || ctx.Err() != nil {
				send.state = lost
				break
			}
			if send.event.event.Type == model.ControllerFeedEventType {
				item := send.envelope()
				item.Topic = send.dest.subject
				if manifestErr := send.useStandIn(item); manifestErr != nil {
					send.state, send.err = failed, errors.Join(err, manifestErr)
					break
				}
			}
			issue(c)
			return
		case send.fenced, errors.Is(err, bus.ErrUnavailable):
			if unreachable {
				deps.countPublishFailure("failed")
			}
			send.state = lost
			send.connection = errors.Is(err, bus.ErrUnavailable)
			stopped = true
		case errors.Is(err, errNoRunningController):
			send.state = waiting
		default:
			// Counted under the reason the send came to (countPublishFailure): a send the server
			// refused under this connection's own publish permissions is a denial; a forward NATS
			// took whose stored copy the stream did not acknowledge is unanswered, which the
			// request reports as not acknowledged with its publish confirmed; every other failure
			// is a failure, an unconfirmed publish among them and a forward the stream refused
			// the copy of (a full stream's bus.ErrStreamFull), which is no copy that might yet
			// exist: the stream answered, that it stored nothing. A role forward its holder's
			// resolution held pending is none of them: it sent nothing and nothing failed, so it
			// is counted a hold under that holder's state (countRoleForwardHeld) and is no
			// publish failure.
			switch hold := send.heldByHolder(); {
			case errors.Is(err, bus.ErrPublishDenied):
				deps.countPublishFailure("denied")
			case hold != nil:
				deps.countRoleForwardHeld(hold.heldState)
			case errors.As(err, new(sendWindowWait)):
				deps.countPublishFailure("send_window")
			case send.awaitsRoleService():
				deps.countPublishFailure("role_service")
			case forwardUnanswered(send.dest.forward != nil, err):
				deps.countPublishFailure("unanswered")
			default:
				deps.countPublishFailure("failed")
			}
			send.state = failed
			send.connection = errors.Is(err, bus.ErrNotAcknowledged)
		}
		c.next++
		switch {
		case send.state == failed, send.state == waiting && !send.passed():
			holdRest(c, send.event)
		case !send.passed():
			c.afterLost = true
			goOnBehind(c)
		case c.next < len(c.sends):
			issue(c)
		default:
			finish(c)
		}
	}
	// received settles the answer the loop took from inflight[index]'s send, which is read now
	// if it was launched ahead.
	received := func(index int, err error) {
		c := inflight[index]
		send := c.sends[c.next]
		send.launchedAhead = false
		if err == nil && send.published != "" {
			deps.observeSend(send.published, eventCreatedAt(send.event.item), deps.now())
			if send.dest.unnamed != nil {
				warnNoForm(send.event.item.EventID, send.dest.subject, send.dest.unnamed)
			}
		}
		settle(index, err)
	}
	for _, c := range chains {
		issue(c)
	}
	// The loop reads one send of each chain at a time, its next, so the select's cases are at most
	// every chain's and ctx's.
	cases := make([]reflect.SelectCase, 0, len(chains)+1)
	for len(inflight) > 0 {
		// An answer already in is taken first, in the order the chains were planned, so a batch
		// whose answers are all in proceeds the same way every time.
		if index, err, ok := firstAnswered(inflight); ok {
			received(index, err)
			continue
		}
		if len(ended) != 0 {
			settleEnded()
			continue
		}
		if ctx.Err() != nil {
			stopPass(chains, inflight, sender)
			for len(inflight) > 0 {
				received(0, answerAtStop(inflight[0]))
			}
			break
		}
		cases = cases[:0]
		for _, c := range inflight {
			cases = append(cases, reflect.SelectCase{Dir: reflect.SelectRecv, Chan: reflect.ValueOf(c.sends[c.next].answer)})
		}
		cases = append(cases, reflect.SelectCase{Dir: reflect.SelectRecv, Chan: reflect.ValueOf(ctx.Done())})
		chosen, value, _ := reflect.Select(cases)
		if chosen == len(inflight) {
			continue
		}
		var err error
		if !value.IsNil() {
			err = value.Interface().(error)
		}
		received(chosen, err)
	}
	if len(ended) != 0 {
		settleEnded()
	}
	// A send launched ahead that the loop never read - its chain held back behind a send that did
	// not reach its destination - is still relaying, or has answered: its turn stops it before its
	// send, or it sends and settles, or ctx's end ends it. One the stop found still running was
	// waited for there. Each is read here, so no relay launched ahead outlives the batch, and the
	// owner whose early settle it held off (settleOwners, in publishBatch) is settled at the batch's
	// end, after it. Its answer is kept on the send (err), as settle keeps each answer, with whether
	// it went (handedOff), and changes no state: its chain was held back, so the loop settles nothing
	// from it.
	for _, c := range chains {
		for _, send := range c.sends {
			if send.launchedAhead {
				send.err = <-send.answer
				send.handedOff = answerSaysSent(send.err)
				send.launchedAhead = false
			}
		}
	}
	sender.Stop()
	for _, outcome := range outcomes {
		answered := <-outcome
		deps.countWindow(answered)
		deps.noteBatches(answered)
	}
}

// forwardUnanswered reports whether a role forward NATS took is left unanswered rather than
// failed: it was a forward, its publish was confirmed, and the stream gave no answer to the copy
// it took (bus.ErrNotAcknowledged), so a copy may yet stand for the holder's consumer. An error
// that carries bus.ErrPublishUnconfirmed beside that one says the publish itself was never
// confirmed, so nothing is known to stand and it counts a failure, as every send that is no
// forward does. One rule for the two switches that count a send that did not reach a session,
// the batch's (sendChains) and the expiry pass's (judgeSend), so the two cannot drift apart.
func forwardUnanswered(forward bool, err error) bool {
	return forward && errors.Is(err, bus.ErrNotAcknowledged) && !errors.Is(err, bus.ErrPublishUnconfirmed)
}

func publishCopy(sender bus.Sender, subject string, item contracts.Envelope) <-chan error {
	if subjectnames.OldForm(subject) == subject {
		return sender.PublishAsync(item)
	}
	stored := storedCopy(subject, item)
	return sender.PublishStoredAsync(stored.Subject, stored.Item, stored.MsgID, nil)
}

func storedCopy(subject string, item contracts.Envelope) bus.BatchItem {
	old := item
	old.Topic = subjectnames.OldForm(subject)
	return bus.BatchItem{Subject: subject, Item: item, MsgID: bus.StoredMsgID(old)}
}

func warnNoForm(eventID, subject string, err error) {
	slog.Warn("dispatch outbox: a copy stays on the session's agent subject, since Dispatch's form cannot name it",
		"event_id", eventID, "subject", subject, "error", err)
}
