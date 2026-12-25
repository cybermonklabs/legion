//envoyboundary:allow import github.com/sjawhar/envoy/internal/bus dispatch://INFRA-7349
package outbox

import (
	"context"
	"errors"
	"log/slog"
	"reflect"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// destination is one subject an event is sent to, named by label and id in what a failure reports
// (`publish route "role:reviewer": …`), since a subject alone does not say which of the event's
// destinations it was. subject is also what published_destinations records once it is reached. A
// role route's subject is its role topic and role its role; forward is how the batch reaches the
// role's holder (resolveRoleHolders), nil for every other destination, which is published to
// subject itself. dedupeKey is the dedupe key this copy carries in place of the event's own
// (envelope), "" for every destination that carries the event's: the copy of a new comment sent
// to a session whose mention failed sets it, to that mention's send's key
// (destinations.addSession), and so does a role route's copy of a comment the holder it reaches
// is mentioned in, to that holder's own settled mention, once the holder is known
// (resolveRoleHolders, roleFallbackKey). mentionKeys is what that choice was
// made from before a delivered mention counted in it: the dedupe keys of the failed mentions of
// the comment the event is of, by session (mentionDeliveries.fallbackKeys), carried by a role
// route alone and nil for every other destination and every other event. settledKeys is carried
// beside it, by a role route alone as well: the dedupe key of every mentioned session's own
// settled mention, a delivered one included (mentionDeliveries.settledKeys), which is what the
// holder's own key is chosen from and what a copy kept for a role no live holder can take
// carries for whoever forwards it on (roleForward.keep). liveMention is read beside them, by a
// role route alone again: an attempt of one of the comment's mentions was still live when the
// batch read them (mentionDeliveries.anyLive), so the settled ones are not all of them yet and a
// keep of this copy waits for the attempt's lease to end one way or the other
// (resolveRoleHolders). mentionStates is read beside those two, by a role route alone as well:
// what each session's copies of the comment wait on (mentionDeliveries.holds) - the states of
// that session's own attempts, the attempts that name no session yet whose role it holds, and
// the sessions a mention of the comment delivered to - which is asked of the holder a forward
// names: a forward to a holder a mention of the comment is still being sent to waits for that
// one holder's mentions, as the keep waits for any of them, and one whose holder a mention of
// the comment delivered to carries that mention's key and waits for no unnamed mention at all
// (mentionHolds.live, mentionHolds.keyedByADeliveredMention, roleCopyWaitsForAMention).
//
// waiting is that wait, written once the role's holder is known (resolveRoleHolders), and the
// same mark a copy bound for a session the owner's own work names carries while an attempt of
// the comment that names no session yet, and whose role the batch could name no holder for, may
// yet be pinned to that session (destinations.addWorkingSession): the destination makes no send
// this read and holds its key against the owner's later events instead, the way an event that is
// not due holds a key it has not reached, and against no copy of its own event (planChains), and
// the event is marked mentionPending so that it is read again.
//
// heldAsARow is the end of that wait for the one copy whose wait has no bound of its own: a
// role route's forward held for an attempt of the comment that names no session yet and that
// no one key stands for, once that attempt is unnamedForwardBound old
// (holdsTheForwardAsARow). The copy is a comment_fallback_copies row of the role's topic from
// then on, so this destination sends nothing, is recorded reached by nothing, and holds no
// later event of the owner back: the row is the fallback pass's to publish, after the owner's
// earlier events and in that pass's own time, so the owner's later events can reach the holder
// before it (planChains, publishFallbackCopies, copyHolder).
type destination struct {
	subject       string
	label         string
	id            string
	role          string
	dedupeKey     string
	mentionKeys   map[string]string
	settledKeys   map[string]string
	mentionStates mentionHolds
	liveMention   bool
	waiting       bool
	heldAsARow    bool
	forward       *roleForward
	// intent is non-nil for a delivery intent destination of this event (attempt 1, pending,
	// not waiting under D2's newest rule). intentHolder is the resolved role holder when the
	// intent targets a role (resolveRoleHolders), empty otherwise.
	intent       *model.DeliveryIntent
	intentHolder string
	// postIntentComment is non-empty on a non-intent copy of a comment event that has delivery
	// intents (D4): when this copy reaches its turn on the chain behind the intent, sendChains
	// evaluates decidePostIntentCopy, which skips it where a mention of postIntentTargets - the
	// mentions this event carries intents of - ended sent or queued for the session, keys it
	// under the failed mention's key where the newest ended failed, and holds it where one is
	// still pending. A copy that decision skips settles in sendState skipped, which sends nothing
	// and records nothing.
	postIntentComment string
	postIntentTargets []string
}

const ownerTopicKey = "owner"

// destinationKey names the family a subject belongs to (planChains). The outbox keeps an owner's
// events in order within each family. All subjects under notifications.dispatch. belong to that
// owner's topic family, including both forms of an issue's subject and every event type.
// Each notifications.agent.<session> subject is one family, whichever
// route reaches it: the issue's session route, an author or follower route, a previous claimant's
// notice. A role route's key is its holder's (destination.key). The topic family is the one key
// that reaches sessions the outbox does not name, every session that follows the owner, so a send
// to it that has not gone holds back the owner's later events on every key, where a send to any
// other key holds back that key alone (planChains, chainSend.after).
func destinationKey(subject string) string {
	if strings.HasPrefix(subject, dispatchTopicPrefix) {
		return ownerTopicKey
	}
	return subject
}

// key is the destination's key (destinationKey). A role route's forward goes to its holder's agent
// subject, so its key is that subject, the key of every other route to the same session: a role
// forward and a session, author or follower route to one session share one chain, and an earlier
// event whose role route has not reached the holder holds the holder's later events back. What the
// role route records once reached is its role topic, not the holder's subject: a role route reached
// is reached for good, so a retry of its event skips the forward even when the role has moved to
// another holder since, and the role topic is the one subject every later read of the event knows
// that route by (planChains, resolveRoleHolders). A role route with no holder known - its claim
// could not be read, or churned - is keyed on its role topic.
func (d destination) key() string {
	if d.intent != nil {
		return intentKey(*d.intent, d.intentHolder)
	}
	if d.forward != nil && d.forward.holder != "" {
		return contracts.LegacyAgentSubject(d.forward.holder)
	}
	return destinationKey(d.subject)
}

type batchEvent struct {
	pendingEvent
	item contracts.Envelope
	// delivered is the set of the event's published_destinations (publishedDestinationSet) and
	// of its refused_destinations: every subject the event sends nothing to again.
	// destinationsOf are every destination the event has; resolveErr is why the list ends short,
	// when it does, and resolveLost that the error is the batch's context ending (a
	// recipient read the process's stop cancelled), which releases the event rather than backing
	// it off; mentionPending is a copy of the event a mention still being sent holds back, which
	// blocks the event (eventDestinations, settleEvent): a mentioned session's own copy, left out
	// of the list by the mention rule (destinations.leftTo), or a copy that stays in the list
	// marked waiting - a role route's (destination.waiting, resolveRoleHolders), and the copy of
	// a session the owner's own work names while an attempt that names no session yet may yet be
	// pinned to it (destinations.addWorkingSession).
	//
	// The two differ because what else delivers the comment differs. A mentioned session's copy
	// is left out and holds none of the owner's later events back: the mention is on its way to
	// that very session - its own attempt names it, or an unpinned attempt this read resolved to
	// it does - so the session has the comment before the owner's later events reach it,
	// whichever way the send ends. A role copy is nobody else's to deliver - a keep waits up to
	// its hour for the role's next live holder, and a forward is the holder's one copy - and a
	// copy waiting on an attempt whose holder could not be named is nobody else's either, that
	// mention being as likely to be pinned elsewhere, so leaving either out would let the
	// owner's next event overtake it at that session, and it stays in the list holding its key
	// instead (planChains).
	delivered      map[string]struct{}
	destinationsOf []destination
	resolveErr     error
	resolveLost    bool
	mentionPending bool
	directRefusals map[string]struct{}
	// incomplete is that the list ends at a recipient read that failed (unansweredRecipients): the
	// sessions that read would add are unknown, so the event holds its owner's later events back
	// from every session key its list neither names nor it already reached or had refused
	// (planChains).
	incomplete bool
	sends      []*chainSend
	// held are the earlier events of the owner that held a destination of this one back without a
	// send of this batch: one that is not due, one whose list is incomplete, or one whose own
	// copy for that destination waits on a mention. A waiting copy of this event is none of them:
	// the copies of one event have no order among themselves (planChains).
	held    []blocker
	outcome outcome
	// formsUnrecorded is that the batch's forms' write left a row of this event's owner unset:
	// another process recorded it meanwhile, so none of the owner's sends goes out in this batch,
	// and the next one reads the recorded form (recordChainForms).
	formsUnrecorded bool
}

// skippedSubject reports whether the batch made no send at all to subject for this event
// (sendState skipped): the copy of a comment whose mention's own intent delivered it to that
// session (decidePostIntentCopy, D4). Nothing went there, so the event owes it nothing, as a role
// route reached with nothing to send and a copy a comment_fallback_copies row owns owe nothing
// (owedKeys).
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
// refused for good; or whose list is incomplete and neither names nor reached it. It is either an
// event of the batch, whose outcome then says when the held one is tried again - its send to the
// destination failed, or its topic send that this one waited for (chainSend.after), its recipient
// read failed, or its copy for that destination waits on a mention - or one that is not due, until
// its nextAttempt. It is never the held event itself: the copies of one event have no order among
// themselves, so the batch reads a blocker only for the owner's later events, and the outcome read
// of one is always an outcome the batch has settled already (planChains, holdBack).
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
	// made no listener send (model.ErrRelayUnsent, relayIntentDestination).
	unsent sendState = iota
	reached
	// refused: NATS refused the envelope in a way no retry changes (bus.ErrRefused), and then
	// refused its stand-in too. The chain goes on past it, and the event records the subject in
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
	// held: an earlier send of the chain failed, or the earlier event's topic send this one waited
	// for (chainSend.after) failed or was held back itself, so this one was not made.
	held
	// skipped: the batch decided to make no send to this destination at all - the copy of a
	// comment whose mention's own intent delivered it to that session (decidePostIntentCopy, D4).
	// Nothing was offered to NATS, so the event records the subject in neither
	// published_destinations nor refused_destinations and owes it nothing (settleEvent,
	// owedKeys): that record is what says a session was sent the event (sessionanswers,
	// deliveryaudit, deliveredGraph), and this copy was sent to nobody. The chain goes on past
	// it (chainSend.passed).
	skipped
	// waiting: the batch made no send to this destination because a mention of this comment is
	// still being sent to that session, and the copy behind it cannot be decided until that
	// mention settles (decidePostIntentCopy, errIntentCopyWaits, D4). Nothing was offered to
	// NATS and nothing failed, so the event settles blocked rather than backed off, as it does
	// for a mention the base is still sending (settleEvent, batchEvent.mentionPending): no
	// attempt is counted, no publish failure is counted and no ERROR is logged. The destination
	// is still owed, and the rest of its chain is held behind it, as a failed send holds it.
	waiting
)

// chainSend is one send of a chain: event's envelope to dest. Its answer is classified once, as it
// settles (sendChains): state, and the facts the batch reads back - fenced, the send refused for
// the publisher hold's deadline (bus.ErrWindowDeadline), connection, the send failed for the
// connection, lost to it (bus.ErrUnavailable) or not acknowledged on it (bus.ErrNotAcknowledged),
// and handedOff, a fast batch of the pass handed the send to NATS, which the send's own answer from
// that batch says (busHandedOff).
type chainSend struct {
	event              *batchEvent
	dest               destination
	answer             <-chan error
	state              sendState
	err                error
	fenced, connection bool
	// heldBy is the event whose failed send held this one back: an earlier send of this chain, or
	// the topic send this one waited for (after), or the send that held that one back.
	heldBy *batchEvent
	// after is, on a send to any key but the owner's topic family, the last send to that family
	// the batch makes for an earlier event of the owner, nil when there is none: this send is made
	// only once that one reached the topic family or was refused for good, and is held back when
	// that one failed or was held back itself (planChains, sendChains).
	after *chainSend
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
	// its owner is settled at the batch's end and not before (settleOwner, in publishBatch).
	turn          *model.SendTurn
	launchedAhead bool
	batched       bool
	handedOff     bool
}

func busHandedOff(err error) bool {
	return !errors.Is(err, bus.ErrUnsent)
}

// chainRelayWindow is how many intents of one chain relay at once, in a batch's chain of one
// (owner, destination key) (sendChains) and in the intent pass's lane of one (relayIntentLane).
// Each relay waits for its turn (model.SendTurn) before its listener send, so the sends still go
// one after another, in the chain's order, while each intent's reads, claim, resolution and
// settle overlap the sends beside it. Four, the size of the relay's own pool (store.relayPoolSize,
// unexported there): a relay holds a connection of that pool only for one statement or one short
// transaction at a time, and never while it waits for its turn.
const chainRelayWindow = 4

// sent reports whether the send counts as one the batch made: a fast batch of the pass handed it to
// NATS, whatever it settled to, or its answer is in, it is no bus.ErrUnsent - which says the bus
// never handed the send off, whatever state it settled to - it was neither refused for the hold's
// deadline nor settled unsent, never made, and the batch did offer it to NATS - which it does not
// for a role route reached with nothing to send (roleForward.skip), for a copy D4 skipped, or for
// one waiting on a mention still being sent, none of which delivers anything to anyone.
func (s *chainSend) sent() bool {
	if s.handedOff {
		return true
	}
	if !busHandedOff(s.err) {
		return false
	}
	if s.dest.forward != nil && s.dest.forward.skip != "" {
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

// chain is the sends of one owner's events to one destination key, in id order. Its next send is
// made only once the one before it reached its destination or was refused for good - a run of the
// owner's topic family goes as one fast batch, which the stream stores in order and never past a
// missing message (laneRun) - and once the earlier event's topic send it waits for
// (chainSend.after) reached the topic family or was refused for good; an intent's relay may start
// before that, launched ahead, and makes its listener send only once the intent before it handed
// its turn on (chainRelayWindow, sendChains). next is the send the loop reads next. owner is whose
// lane the chain runs in: a batch settles and releases an owner once every chain of that owner has
// finished (sendChains, publishBatch). Up to alone the chain's sends go one at a time: a stopped
// batch's rest, which goes again before the lane's next run, and a run its refusals cut short.
// afterLost is that a send of the chain settled unsent or lost: the loop then settles only the
// sends that went out behind it, each by its own answer (settledBehindLoss, in sendChains).
type chain struct {
	owner     string
	sends     []*chainSend
	next      int
	alone     int
	afterLost bool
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
// event, as a failed send holds back the rest of its own chain. A topic send waits for no other
// chain, so every such wait ends at an answer on the owner's topic chain, or when the batch stops.
// A send that meets a lost connection, a reply path the fence found shut or a passed deadline
// (bus.ErrUnavailable, which bus.ErrReplyPathShut wraps; bus.ErrWindowDeadline, the window
// refusing a send past the publisher hold's deadline) stops the batch: no further send of any
// chain is made, and every send already in flight, one launched ahead before the stop (below)
// among them, is still read and settled in its chain's order.
//
// ctx ending stops the pass, and an answer counts only if it came before that stop. Once the loop
// reads ctx's end it stops the pass (stopPass): it reads, without waiting, the answer of each relay
// launched ahead and of each chain whose current send is a relay, then stops the window
// (bus.Sender.Stop), then waits for each window send's answer, which the window holds once its stop
// returns - bus.ErrWindowStopped for every send it had not answered at its stop, whatever comes
// after, wrapped in bus.ErrUnsent for a send it never handed to NATS, a send of a fast batch that
// the stop ended before its turn among them - and which a role forward's or a keep's own wrapper
// hands on after it (roleForward.forward, roleForward.keep). Each send then settles by what was
// read: a send the stream acknowledged before the stop, a run's send among them whose
// acknowledgement the bus read before it, settles reached, a send the bus never handed to NATS
// stays unsent, and every other send with no answer by then settles lost and is released, whatever
// comes after, a refusal or a timeout as much as an acknowledgement. An answer that is ctx's own end
// (lostToContextEnd) came of the stop and counts as none. Each relay launched ahead whose answer was
// not in is waited for until it ends, and its answer dropped. sendChains stops the window before it
// returns in any case, a second time where the pass stopped, so no fast batch of the pass outlives
// it. So the pass's sent count and its first and last id (publishBatch) count each event a send of
// which the batch offered to NATS, a send the bus refused for good before its write (bus.ErrRefused)
// among them, and leave out each send never made: one the bus never handed off, and a relay whose
// answer says it made no send. A relay the stop cut counts as sent, since its answer cannot say
// whether it sent.
//
// A send the bus never handed to NATS (bus.ErrUnsent) settles unsent: a single send or a role
// forward the window refused before its write, the first send of a run the window refused at its
// preflight (issueRun), and a send of a run its batch ended before its turn, wherever that batch
// ended. The cause its answer wraps still has its effect on the pass: the hold's deadline fences
// it and stops the pass, and a connection that was not connected or a shut fence stops the pass.
// One the bus never handed off for any other cause than those or the window's stop - a refusal
// nats.go gives before it buffers the message, such as a server that takes no headers or a reply
// subscription a draining connection refuses - can come again on every scan, so it settles failed,
// counts a failure and backs its event off, as a failed send does, and still counts as no send
// made (sent). A send that settles unsent or lost stops its chain where it is, but the sends of that
// chain that went out behind it - each later send of its run, handed to the fast batch with it, and
// each relay launched ahead - are still settled, each by its own answer (settledBehindLoss): reached
// where it was acknowledged before the stop, unsent where it was never made - a send of the run the
// bus never handed off, a relay whose answer says it made no listener send (model.ErrRelayUnsent,
// relayIntentDestination) - and lost and released otherwise, a relay that failed after its send
// among them. A send of a run that the bus handed off and that goes again alone after its batch
// stopped (chain.stopRun) counts as sent, and settles lost where the pass stops before it goes
// again.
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
// The topic family's chain sends its runs of plain publishes as fast batches, one batch in flight
// per lane (issueRun).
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
// settled is called once per owner, as soon as the last chain of that owner has finished - its
// sends all answered, or the rest of them held back or never made - so the batch can settle,
// record and release that owner while the other owners' chains are still sending (publishBatch).
// A chain held back may leave relays it launched ahead still running, their answers unread: the
// batch then settles that owner at its end instead, after the read above (settleOwner).
//
// The keeps this batch makes share one record of what their own handovers delivered to a role's
// holder (keptHandovers, handOverKept), made here because it is this batch's: a handover writes
// no cursor, and keptHandovers' doc holds what the record is for.
func sendChains(ctx context.Context, deps Deps, hold fence, holder uuid.UUID, sender bus.Sender, chains []*chain, settled func(owner string)) {
	handed := newKeptHandovers()
	stopped := false
	var inflight []*chain
	// parked are the chains whose next send waits for a topic send that has no answer yet
	// (chainSend.after).
	var parked []*chain
	var outcomes []<-chan bus.BatchOutcome
	window := deps.laneWindow()
	left := map[string]int{}
	for _, c := range chains {
		left[c.owner]++
	}
	finish := func(c *chain) {
		left[c.owner]--
		if left[c.owner] == 0 {
			settled(c.owner)
		}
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
	// the topic send it waits for (chainSend.after) has passed, and the batch has not stopped, and
	// stops at the first send that fails one of those. The loop reads each send it launched once it
	// is its chain's next, and the end of sendChains reads each the loop left unread.
	launchAhead := func(c *chain) {
		if c.next >= len(c.sends) || c.sends[c.next].dest.intent == nil {
			return
		}
		for k := c.next + 1; k < len(c.sends) && k-c.next < chainRelayWindow; k++ {
			send := c.sends[k]
			if send.launchedAhead {
				continue
			}
			if send.dest.intent == nil || (send.after != nil && !send.after.passed()) || stopped || ctx.Err() != nil {
				return
			}
			send.turn = model.NewSendTurn(c.sends[k-1].turn)
			send.answer = relayIntentDestination(ctx, deps, hold, holder, *send.dest.intent, send.turn)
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
		if send.after != nil && !send.after.passed() {
			parked = append(parked, c)
			return
		}
		if send.dest.intent != nil {
			send.turn = model.NewSendTurn(nil)
			send.answer = relayIntentDestination(ctx, deps, hold, holder, *send.dest.intent, send.turn)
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
		if send.dest.postIntentComment != "" && !send.intentDecided {
			decided, err := decideIntentCopy(ctx, deps, send)
			switch {
			case err != nil:
				send.answer = failedAnswer(err)
				inflight = append(inflight, c)
				return
			case decided != unsent:
				// Sent to nobody: the mention delivered this comment to that session (skipped),
				// or one is still being sent to it and this copy waits for its outcome, which
				// settles the event blocked rather than backed off (waiting, settleEvent). The
				// state is settled here, and the answer only carries the send to settle, which
				// leaves it as it is (sendChains' settle).
				send.state = decided
				send.answer = failedAnswer(nil)
				inflight = append(inflight, c)
				return
			}
		}
		routed := routedEnvelope(send)
		var id string
		if ownerTopicSend(send.dest) {
			id = newFormID(send.event.formed, routed)
		}
		switch forward := send.dest.forward; {
		case id != "":
			send.answer = sender.PublishStoredAsync(routed.Topic, routed, id)
		case forward == nil:
			send.answer = sender.PublishAsync(routed)
		case forward.err != nil:
			send.answer = failedAnswer(forward.err)
		default:
			send.answer = forward.send(ctx, deps, sender, routed, handed)
		}
		inflight = append(inflight, c)
	}
	// unpark takes on each parked chain whose topic send has its answer: on to its send when the
	// topic send reached the topic family or was refused for good, and to its end when it failed or
	// was held back, its sends held back by the event whose failed send stopped it, the topic send's
	// own or the one that held it back. A batch that stopped makes no further send, so a parked
	// chain then ends with its sends unsent: its next send waits for a topic send, so it was never
	// launched ahead (launchAhead). The answer that ran it may also be the topic send an intent
	// send behind a chain's next waits for, so each chain in flight then launches ahead what it now
	// can.
	unpark := func() {
		taken := parked
		parked = parked[:0]
		for _, c := range taken {
			after := c.sends[c.next].after
			switch {
			case stopped || ctx.Err() != nil:
				finish(c)
			case after.passed():
				issue(c)
			case after.state == failed:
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
		case err == nil:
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
		if send.batched {
			send.handedOff = busHandedOff(err)
		}
		if settledBehindLoss(c, send, err) {
			return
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
			errors.Is(err, bus.ErrUnavailable) || errors.Is(err, bus.ErrReplyPathShut)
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
			// D4 decided this copy before any send was made: skipped, the mention having
			// delivered the comment to that session, or waiting for a mention still being sent
			// (issue, decidePostIntentCopy). There is no answer to read, the state is settled
			// already, and the chain is taken on from there.
		case err == nil:
			if send.standIn != nil {
				// Logged here, where the stand-in is answered, rather than where it was made:
				// only now has it reached NATS.
				slog.Warn("dispatch outbox: a stand-in went out with the payload left out",
					"event_id", send.event.event.ID, "topic", send.dest.subject)
			}
			send.state = reached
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
				break
			}
			deps.replaceRefused(send, err)
			if stopped || ctx.Err() != nil {
				send.state = lost
				break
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
		case send.state == failed, send.state == waiting:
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
		c.sends[c.next].launchedAhead = false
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
	// A send launched ahead that the loop never read - its chain held back behind a send that did
	// not reach its destination - is still relaying, or has answered: its turn stops it before its
	// send, or it sends and settles, or ctx's end ends it. One the stop found still running was
	// waited for there. Each is read here, so no relay launched ahead outlives the batch, and the
	// owner whose early settle it held off (settleOwner, in publishBatch) is settled at the batch's
	// end, after it. Its answer is kept on the send (err), as settle keeps each answer, and changes
	// no state: its chain was held back, so the loop settles nothing from it.
	for _, c := range chains {
		for _, send := range c.sends {
			if send.launchedAhead {
				send.err = <-send.answer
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
// the batch's (sendChains) and the fallback copies' (publishFallbackCopies), so the two cannot
// drift apart.
func forwardUnanswered(forward bool, err error) bool {
	return forward && errors.Is(err, bus.ErrNotAcknowledged) && !errors.Is(err, bus.ErrPublishUnconfirmed)
}
