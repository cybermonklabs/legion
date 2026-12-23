//envoyboundary:allow import github.com/sjawhar/envoy/internal/bus dispatch://INFRA-7349
package outbox

import (
	"context"
	"encoding/json"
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
	// unsent: the send was never made, because the batch stopped first (NATS unreachable, the
	// publisher hold's deadline passed, the process stopping).
	unsent sendState = iota
	reached
	// refused: NATS refused the envelope in a way no retry changes (bus.ErrRefused), and then
	// refused its stand-in too. The chain goes on past it, and the event records the subject in
	// refused_destinations, not in published_destinations, so it never sends it again
	// (settleEvent, recordBatch).
	refused
	// failed: NATS answered the send with a failure of the envelope: a denial, no acknowledgement
	// on a connection still current, or another error.
	failed
	// lost: the send met a lost connection, the hold's deadline or the process stopping, so whether
	// it landed is unknown and no fault of the event. A refused send whose stand-in the batch
	// stopped before it went is lost too: the next scan sends the event again, and its stand-in.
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
// settles (sendChains): state, and the two facts the batch reads back - fenced, the send refused
// for the publisher hold's deadline (bus.ErrWindowDeadline), and connection, the send failed for
// the connection, lost to it (bus.ErrUnavailable) or not acknowledged on it
// (bus.ErrNotAcknowledged).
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
	run           *batchRun
}

// chainRelayWindow is how many intents of one chain relay at once, in a batch's chain of one
// (owner, destination key) (sendChains) and in the intent pass's lane of one (relayIntentLane).
// Each relay waits for its turn (model.SendTurn) before its listener send, so the sends still go
// one after another, in the chain's order, while each intent's reads, claim, resolution and
// settle overlap the sends beside it. Four, the size of the relay's own pool (store.relayPoolSize,
// unexported there): a relay holds a connection of that pool only for one statement or one short
// transaction at a time, and never while it waits for its turn.
const chainRelayWindow = 4

// sent reports whether the send counts as one the batch made: its answer is in, it was not refused
// for the hold's deadline, and the batch did offer it to NATS - which it does not for a role route
// reached with nothing to send (roleForward.skip), for a copy D4 skipped, or for one waiting on a
// mention still being sent, none of which delivers anything to anyone.
func (s *chainSend) sent() bool {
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
// unsent, held, failed, lost - stops the chain where it is.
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
type chain struct {
	owner string
	sends []*chainSend
	next  int
	alone int
}

// planChains orders each owner's sends. An owner's events are walked in id order, and each
// destination an event has not reached yet goes on its owner's chain for that destination's key -
// unless an earlier event of the owner that is not due has that key unreached or the owner's topic
// family neither reached nor refused for good (below), an earlier event whose list is incomplete
// may still owe that key (below), or an earlier event's own copy for that key waits on a mention
// (below), in which case the event is held back from it (batchEvent.held). Every destination key of
// every owner is a chain of its own, and a chain's sends reach their destination in order
// (sendChains): one at a time, but for a run of the owner's topic family, which goes as one fast
// batch the stream stores in order and never past a missing message - the listener sends of its
// intents one at a time too, while up to chainRelayWindow of those intents relay side by side,
// each one's work before and after its send overlapping the sends beside it - so the order holds
// per (owner, destination key): event N+1 of an owner reaches a destination only after every
// earlier unpublished event of that owner bound for it has. A destination that stalls - its send
// failed, its event is waiting out a back-off with that destination unreached, or its copy waits on
// a mention - holds back that destination's later events of that owner, and nothing else unless it
// is the owner's topic family.
//
// The owner's topic family holds back every key. Each session that follows the owner receives on
// that family beside its own agent subject, and its relay hands it both in stream order, so a later
// event that reached such a session's own subject before an earlier event reached the topic family
// would reach that session first; the outbox cannot know which sessions follow the owner, so an
// earlier event's topic send that has not gone, and that NATS has not refused for good, comes
// before each later send of the owner to any key. An earlier event that is not due, with the topic
// family neither reached nor refused for good, holds the owner's later events back from every key,
// behind its nextAttempt. A topic send of an earlier event that this batch makes is what each
// later send of the owner to another key waits for (chainSend.after): the batch's chains start at
// once, so the later send would otherwise go while the topic send is in flight, and sendChains
// makes it only once the topic send reached the topic family or was refused for good, and holds
// it back, with the rest of its chain, when the topic send failed or was held back itself. A topic
// send NATS refused for good is never sent again, so no later send can overtake it. The hold is
// one-sided: a session key reaches its one session, which takes the owner's events in order from
// the topic family as well, so a session key that stalls holds back that key alone and the owner's
// topic family goes on (TestABackedOffEventHoldsBackOnlyItsDestination,
// TestASessionTakesAnOwnersEventsInOrderThroughAFailedTopicPublish,
// TestASendToASessionIsHeldBackBehindAFailedTopicSendOfItsBatch,
// TestASendToASessionGoesOnPastARefusedTopicSendOfItsBatch). A mention's copies are outside the
// hold: the API's own mention send is no send of the outbox's, and a comment_fallback_copies row is
// the fallback pass's to publish (below), so either can reach a session before an earlier event of
// the owner whose topic send has not gone.
//
// The other hold wider than a destination is an event whose recipient read failed
// (batchEvent.incomplete): its list ends at the read, so it may be bound for any session the read
// would name. Every later event of its owner is held back from each session key - an agent
// subject, or a role route's key - that the incomplete event neither names in its list nor already
// reached or had refused (batchEvent.delivered: its published_destinations and its
// refused_destinations), behind a blocker that falls due when the incomplete event is tried again:
// the event itself when it is due, whose back-off or release its outcome carries, and its
// nextAttempt when it is not. A key the list names and the event has not reached chains as any
// other, and a key the event already reached or had refused holds nothing back: such a
// destination counts by the subject it recorded, not by its key now, so a role route reached names
// its role topic and not the agent subject of whoever holds the role in this batch, a session the
// failed read may yet name. The owner's topic comes before every read (eventDestinations), so the
// owner's topic family is never held this way, and the two holds add up: a later event is held
// back from a session key by either. So a recipient read that fails holds back, until the retry of
// the event that asked it, its owner's later session copies on the keys that event could still
// owe; and every event, its reads answered or not, holds back the destinations it has neither
// reached nor had refused, and every key while one of them is the owner's topic family.
//
// A copy that waits on a mention (destination.waiting) goes on no chain and sends nothing, but
// it holds its key: the owner's later events bound for that key are held behind it, behind the
// waiting event itself when it is due - which settles blocked for mentionPendingDelay, so the
// held event is read again beside it - and behind its nextAttempt when it is not. Two copies
// wait that way, and both for the same reason: nothing else delivers them to that session.
// A role route's copy waits for the mention that decides its key (resolveRoleHolders): a keep
// waits up to its hour for the role's next live holder and a forward is the holder's one copy, so
// a later event let past it would reach the role's holder first - the kept lane is drained in
// stream order (walkKeptRole in cmd/listener/role_keep.go) and a forward goes straight to the
// holder's agent subject. The copy of a session the owner's own work names waits for an attempt of
// the comment that names no session yet and whose role this read could name no holder for
// (destinations.addWorkingSession): that mention may be pinned to another session, and then
// nothing but this copy delivers the comment here, so a later event let past it would overtake
// the comment at that session.
//
// A copy a comment_fallback_copies row has taken over (destination.heldAsARow) is the other
// side of that: it goes on no chain, sends nothing and holds nothing, the row being another
// pass's to publish. One copy is left that way, a role route's forward past the bound it waits
// an unnamed mention out for, and the owner's later events reaching that holder before it is
// what it costs; the row still comes after the owner's earlier events (holdsTheForwardAsARow,
// unnamedForwardBound, copyHolder).
//
// A mentioned session's own copy, which the mention rule leaves out of the list entirely, is the
// other case and holds nothing back: the mention itself delivers that comment to that very
// session, which is what an attempt naming the session says and what an unpinned attempt the
// outbox resolved to it says (batchEvent.mentionPending, destinations.leftTo).
//
// A waiting copy holds no copy of its own event. The order the outbox keeps is the one between
// an owner's successive events, and the copies of one event have no order among themselves, so
// the hold is read for the owner's later events alone (by.event != event). A role forward
// waiting for an unpinned attempt's live mention is keyed by its holder's agent subject, and
// that same event's claimant or route copy of that very session can be in the list beside it,
// waiting on the same attempt or going under the event's own key; both reach a session nothing
// of this event has reached yet, so neither overtakes the other. An event held by a blocker
// carrying itself would settle on an outcome settleEvent has not written, whose zero state
// holdBack reads as released - no delay, and no mentionPendingDelay clamp, which applies to a
// blocked outcome alone - so the batch would stop with that event released and read it again at
// once, until that wait ended - the attempt settling or being abandoned, its lease running out,
// or, for an attempt that names no session yet and that no one key stands for, reaching the
// bound past which the forward is a row instead (unnamedForwardBound) - and the copy the wait
// exists to stop was published after all (TestAWaitingCopyHoldsNoCopyOfItsOwnEvent).
//
// A role route that counts as reached with nothing to send (roleForward.skip) goes on no chain: a
// due event's is reached at once, and a not-due event's holds nothing back, since nothing of it is
// delivered to anyone. A role route that stays pending (roleForward.err) goes on its key's chain
// like any send, fails when its turn comes, and holds the rest of that chain back.
//
// An event with no owner has no destination and forms no chain; an event that cannot be read has
// none either, and holds nothing back.
func planChains(events []*batchEvent) []*chain {
	type unknownSessions struct {
		named map[string]struct{}
		by    blocker
	}
	var chains []*chain
	byOwner := map[string]map[string]*chain{}
	blocked := map[string]map[string]blocker{}
	unknown := map[string][]unknownSessions{}
	for _, event := range events {
		if event.failure != nil || event.owner == "" {
			continue
		}
		if byOwner[event.owner] == nil {
			byOwner[event.owner] = map[string]*chain{}
			blocked[event.owner] = map[string]blocker{}
		}
		// after is the owner's last topic send of an earlier event: the event's sends to every
		// other key wait for it (chainSend.after). Taken before the event's own sends join the
		// chain, since the copies of one event have no order among themselves.
		var after *chainSend
		if topic := byOwner[event.owner][ownerTopicKey]; topic != nil {
			after = topic.sends[len(topic.sends)-1]
		}
		for _, dest := range event.destinationsOf {
			if _, ok := event.delivered[dest.subject]; ok {
				continue
			}
			if dest.heldAsARow {
				// A comment_fallback_copies row owns this copy now: nothing of this event is
				// owed to that key, so it sends nothing here and holds nothing back
				// (holdsTheForwardAsARow).
				continue
			}
			if dest.forward != nil && dest.forward.skip != "" {
				if event.due {
					event.sends = append(event.sends, &chainSend{event: event, dest: dest, state: reached})
				}
				continue
			}
			key := dest.key()
			if !event.due || dest.waiting {
				if _, ok := blocked[event.owner][key]; !ok {
					by := blocker{until: event.nextAttempt}
					if event.due {
						by = blocker{event: event}
					}
					blocked[event.owner][key] = by
				}
				continue
			}
			held := len(event.held)
			if by, ok := blocked[event.owner][key]; ok && by.event != event {
				event.held = append(event.held, by)
			}
			if key != ownerTopicKey {
				if by, ok := blocked[event.owner][ownerTopicKey]; ok && by.event != event {
					event.held = append(event.held, by)
				}
			}
			for _, earlier := range unknown[event.owner] {
				if _, ok := earlier.named[key]; !ok {
					event.held = append(event.held, earlier.by)
				}
			}
			if len(event.held) > held {
				continue
			}
			keyed := byOwner[event.owner][key]
			if keyed == nil {
				keyed = &chain{owner: event.owner}
				byOwner[event.owner][key] = keyed
				chains = append(chains, keyed)
			}
			send := &chainSend{event: event, dest: dest}
			if key != ownerTopicKey {
				send.after = after
			}
			keyed.sends = append(keyed.sends, send)
			event.sends = append(event.sends, send)
		}
		if event.incomplete {
			hold := unknownSessions{named: make(map[string]struct{}, len(event.destinationsOf)+len(event.delivered)), by: blocker{event: event}}
			if !event.due {
				hold.by = blocker{until: event.nextAttempt}
			}
			for _, dest := range event.destinationsOf {
				if _, ok := event.delivered[dest.subject]; ok {
					continue
				}
				hold.named[dest.key()] = struct{}{}
			}
			for subject := range event.delivered {
				hold.named[destinationKey(subject)] = struct{}{}
			}
			unknown[event.owner] = append(unknown[event.owner], hold)
		}
	}
	return chains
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
// A send that meets a lost connection or a passed deadline (bus.ErrUnavailable;
// bus.ErrWindowDeadline, the window refusing a send past the publisher hold's deadline) stops the
// batch: no further send of any chain is made, and a send launched ahead before the stop (below)
// is still read and settled in its chain's order. ctx ending stops the batch too; the answers
// already in are still read, and every other send in flight is lost. Each send that did not reach
// its destination is counted once as it settles, under the reason it came to
// (deps.countPublishFailure), and a role forward its holder's resolution held pending under that
// holder's state instead (deps.countRoleForwardHeld), being a wait and no publish failure; a send
// the hold's deadline fenced and one ctx's end cut count nothing, neither being an outcome NATS
// gave.
//
// A send NATS refuses (bus.ErrRefused) is made once more with the event's payload left out
// (standInEnvelope), on the same chain and in the same place, so a reader hears which event it
// is and reads the item itself. A stand-in refused in its turn settles the send refused: the
// chain goes on past it, and the event records the subject as refused, not reached. A batch
// that stops before the stand-in goes leaves the send lost, so the next scan sends the event
// again, and its stand-in after it.
//
// The topic family's chain sends its run of plain publishes from its next send as one fast batch of
// the window (laneRun, issueRun, Deps.LaneWindow), and its next run only once every send of the run
// before it is answered: one batch in flight per lane. The sends the batch's answers cover settle
// as reached, in the chain's order. Where the batch stopped (bus.ErrBatchStopped), the rest goes
// again at once, one at a time, before the lane's next run (chain.alone), and the stop counts
// nothing; any other outcome settles the first send it does not cover as a single send's answer
// settles. A run's outcome reaches its sends through a goroutine of its own, which holds no lane
// and writes no state of the batch's (launchRun), and sendChains waits for each run before it
// returns, so no batch of a lane outlives the pass that sent it.
//
// The intent sends of a chain relay side by side, up to chainRelayWindow of them, and their
// listener sends still go one at a time and in the chain's order. Behind a chain's intent send in
// flight, each following send of the chain is launched ahead while it is an intent's, its after
// has passed and the batch has not stopped (launchAhead), with the turn of the send before it
// (model.SendTurn): its relay reads, claims, resolves and prepares at once, and waits for that
// turn before its listener send, so what overlaps is each intent's work before and after its
// send. Its answer is read once it is the chain's next, so the rest of the state machine reads it
// as any other send's, the batch having stopped or not: a chain whose next send was launched ahead
// takes it on while ctx lasts (issue). A send that will be retried, an error, or a claim another
// sender holds releases its turn as not sent, which stops the turns behind it: the relays launched
// ahead of it then make no send and leave their intents pending, as the chain held behind it
// leaves them. A send launched ahead that the loop never read - held back, or ctx ended - is read
// before sendChains returns, so no relay it launched ahead outlives the batch.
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
	var runs []*batchRun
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
			rest.state, rest.heldBy = held, by
		}
		c.next = len(c.sends)
		finish(c)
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
	// A refused envelope needs its stand-in in the same place, or the batch would have a gap.
	issueRun := func(c *chain) bool {
		if c.next < c.alone {
			return false
		}
		run := laneRun(c, window)
		if len(run) < minLaneBatch {
			return false
		}
		items := make([]bus.BatchItem, len(run))
		for i, send := range run {
			items[i] = runItem(send)
		}
		cut := len(run)
		var standIns []int
		for i, err := range sender.BatchRefusals(items) {
			if err == nil {
				continue
			}
			if !errors.Is(err, bus.ErrRefused) || run[i].standIn != nil {
				cut = i
				break
			}
			deps.countPublishFailure("refused")
			slog.Error("dispatch outbox: destination refused", "event_id", run[i].event.event.ID, "topic", run[i].dest.subject, "error", err)
			standIn := standInEnvelope(run[i].event.item)
			run[i].standIn = &standIn
			items[i].Item = routedEnvelope(run[i])
			standIns = append(standIns, i)
		}
		if len(standIns) > 0 {
			checked := make([]bus.BatchItem, len(standIns))
			for j, i := range standIns {
				checked[j] = items[i]
			}
			for j, err := range sender.BatchRefusals(checked) {
				if err != nil {
					cut = min(cut, standIns[j])
				}
			}
		}
		if cut < len(run) {
			c.alone = c.next + cut + 1
		}
		if cut < minLaneBatch {
			return false
		}
		outcome := sender.PublishBatchAsync(ctx, items[:cut])
		var completed bus.BatchOutcome
		available := false
		// A batch refused before it sent anything, answered as the call returns, sends its run one
		// at a time from here at once, as single sends: read in turn instead, another chain's lost
		// connection could stop the pass first and leave the run unsent.
		select {
		case completed = <-outcome:
			answered := completed
			if answered.Sent == 0 && errors.Is(answered.Err, bus.ErrBatchStopped) {
				deps.countWindow(answered)
				deps.noteBatches(answered.Err)
				c.alone = max(c.alone, c.next+cut)
				return false
			}
			available = true
		default:
		}
		runs = append(runs, launchRun(run[:cut], func() (int, error) {
			answered := completed
			if !available {
				answered = <-outcome
			}
			deps.countWindow(answered)
			deps.noteBatches(answered.Err)
			return answered.Stored, answered.Err
		}))
		inflight = append(inflight, c)
		return true
	}
	issue := func(c *chain) {
		send := c.sends[c.next]
		// A send handed to a batch was made already: while ctx lasts the loop reads its answer, the
		// batch having stopped or not.
		if send.run != nil {
			if ctx.Err() != nil {
				finish(c)
				return
			}
			inflight = append(inflight, c)
			return
		}
		// A batch that stopped makes no further send, but a send launched ahead was made before the
		// stop: while ctx lasts, the chain takes it on as its next, so the loop reads and settles its
		// answer as any other send's rather than the end of sendChains reading and dropping it.
		if ctx.Err() != nil || (stopped && !send.launchedAhead) {
			finish(c)
			return
		}
		if send.after != nil && !send.after.passed() {
			parked = append(parked, c)
			return
		}
		if send.dest.intent != nil {
			// A send launched ahead is relaying already, its answer unread: the chain takes it on
			// as its next as it is.
			if !send.launchedAhead {
				send.turn = model.NewSendTurn(nil)
				send.answer = relayIntentDestination(ctx, deps, hold, holder, *send.dest.intent, send.turn)
			}
			inflight = append(inflight, c)
			launchAhead(c)
			return
		}
		if issueRun(c) {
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
	settle := func(index int, err error) {
		// Every answer may be the one a parked chain waits for, or the one that stopped the batch.
		defer unpark()
		c := inflight[index]
		inflight = append(inflight[:index], inflight[index+1:]...)
		send := c.sends[c.next]
		send.err = err
		send.fenced = errors.Is(err, bus.ErrWindowDeadline) || errors.Is(err, errIntentFenced)
		if send.run != nil && errors.Is(err, bus.ErrBatchStopped) {
			// The batch stored its run up to this send and nothing past it, so the rest goes
			// again at once, one at a time, before the lane's next run. The stop counts no
			// failure and no attempt.
			run, end := send.run, c.next
			for end < len(c.sends) && c.sends[end].run == run {
				c.sends[end].run = nil
				end++
			}
			c.alone = max(c.alone, end)
			issue(c)
			return
		}
		switch {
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
			deps.countPublishFailure("refused")
			slog.Error("dispatch outbox: destination refused", "event_id", send.event.event.ID, "topic", send.dest.subject, "error", err)
			// An event whose payload NATS will not take still has readers waiting on it, so the
			// same event goes out once more with that payload left out (standInEnvelope): the
			// reader learns which event it is and reads the item itself. A stand-in refused in
			// its turn settles the send refused, above. A stand-in this batch can no longer send
			// leaves the send lost: the next scan sends the event again, and the stand-in after it.
			if stopped || ctx.Err() != nil {
				send.state = lost
				break
			}
			standIn := standInEnvelope(send.event.item)
			send.standIn = &standIn
			issue(c)
			return
		case send.fenced, errors.Is(err, bus.ErrUnavailable):
			// NATS unreachable is the outage the publish-failure metric exists for, so the send
			// that met it is counted a failure, once; a send the hold's deadline refused never
			// left this process and is not.
			if !send.fenced {
				deps.countPublishFailure("failed")
			}
			send.state = lost
			send.connection = errors.Is(err, bus.ErrUnavailable)
			stopped = true
		case lostToContextEnd(ctx, err):
			send.state = lost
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
			c.next = len(c.sends)
			finish(c)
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
			for len(inflight) > 0 {
				settle(0, ctx.Err())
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
	// not reach its destination, or ctx ended - is still relaying, or has answered: its turn stops
	// it before its send, or it sends and settles, or ctx's end ends it. Each is read here, so no
	// relay launched ahead outlives the batch, and the owner whose early settle it held off
	// (settleOwner, in publishBatch) is settled at the batch's end, after it. Its answer is kept on
	// the send (err), as settle keeps each answer, and changes no state: its chain was held back or
	// ctx ended, so the loop settles nothing from it.
	for _, c := range chains {
		for _, send := range c.sends {
			if send.launchedAhead {
				send.err = <-send.answer
				send.launchedAhead = false
			}
		}
	}
	// A run's batch the loop never read the outcome of - ctx ended - may still be sending, so it is
	// waited for here, and no batch of a lane outlives the pass that sent it.
	for _, run := range runs {
		<-run.done
	}
}

func routedEnvelope(send *chainSend) contracts.Envelope {
	routed := send.event.item
	if send.standIn != nil {
		routed = *send.standIn
	}
	routed.Topic = send.dest.subject
	if send.dest.dedupeKey != "" {
		routed.DedupeKey = send.dest.dedupeKey
	}
	if send.intentKey != "" {
		routed.DedupeKey = send.intentKey
	}
	return routed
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

// firstAnswered returns the first chain of inflight whose current send's answer is in, and that
// answer.
func firstAnswered(inflight []*chain) (int, error, bool) {
	for index, c := range inflight {
		select {
		case err := <-c.sends[c.next].answer:
			return index, err, true
		default:
		}
	}
	return 0, nil, false
}

// standInPayloadFieldBytes is the most one top-level field of an event's payload may encode to
// for a stand-in to keep it, unless standInWholeFields names it. It is small on purpose: a
// stand-in exists because the event was too large to send, so it keeps the fields that name the
// item - its id, its issue, its author, when it was written - and drops the body and the lists
// that made the event too large.
const standInPayloadFieldBytes = 256

// standInWholeFields names the top-level payload fields a stand-in keeps whatever they encode to:
// each is one a reader's card needs to say what the event is to that reader or how to answer it,
// and grows with something other than what made the event too large to send.
//
//   - ask_sessions, on a reply in an ask's thread, is the sessions that own the ask: each reader's
//     card tells from it whether the reply is on that reader's own ask, and so whether it carries
//     the command that answers the ask and whose turn it is (packages/envoy-client's
//     ownsRepliedAsk). It grows by one session id with each of the ask's owners, not with the
//     reply's body, and seven 36-character ids are already past standInPayloadFieldBytes.
//   - project_key and artifact_slug, on a comment on a project document, address that document:
//     a reply command posts into it (packages/envoy-client's dispatchCommentReplyWith), and a
//     reader on its own topic, which names no document, learns it from these alone. They grow
//     with the document's name, not with the comment's body: a new document's slug may run to
//     maxNewArtifactKeyBytes (api/artifacts.go) and an older one's has no bound.
//   - named_targets, on an ask.answered, is each agent and role the answer's text names: the
//     outbox sends the answer to each of them (addAnswerParties), and a named Legion
//     controller's plugin reads it to know the answer is addressed to it (packages/pi-envoy's
//     controllerInbound), which drops an agent's answer that names it nowhere. It grows by one
//     route with each party the text names, not with the answer's text, and eight session routes
//     are already past standInPayloadFieldBytes.
var standInWholeFields = map[string]bool{
	"ask_sessions": true, "project_key": true, "artifact_slug": true, "named_targets": true,
}

// standInEnvelope is item with the event's payload left out: the same topic, event id and
// payload_summary, and in place of the payload an object holding every top-level field of it
// whose encoded value is at most standInPayloadFieldBytes, and every field standInWholeFields
// names whatever its size, plus payload_omitted: true. A reader then learns which event it is
// and reads the item itself for the rest, where today it learns nothing at all.
//
// A payload that is not a JSON object - an array, a string, a number, a boolean, null, or no
// payload at all - has no field to keep, so its stand-in's payload is {"payload_omitted":true}.
// So every event has a stand-in.
func standInEnvelope(item contracts.Envelope) contracts.Envelope {
	var event map[string]json.RawMessage
	if json.Unmarshal([]byte(item.Payload), &event) != nil || event == nil {
		// envelope encodes every event as an object, so this is an envelope it did not build.
		event = map[string]json.RawMessage{}
	}
	// A payload that is not a JSON object does not decode here, and payload stays empty.
	var payload map[string]json.RawMessage
	_ = json.Unmarshal(event["payload"], &payload)
	kept := make(map[string]json.RawMessage, len(payload)+1)
	for name, value := range payload {
		if len(value) <= standInPayloadFieldBytes || standInWholeFields[name] {
			kept[name] = value
		}
	}
	kept["payload_omitted"] = json.RawMessage("true")
	// Neither encoding can fail: every value in them is one that json.Unmarshal read whole.
	event["payload"], _ = json.Marshal(kept)
	encoded, _ := json.Marshal(event)
	item.Payload = string(encoded)
	return item
}
