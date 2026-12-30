//envoyboundary:allow import github.com/sjawhar/envoy/internal/bus dispatch://INFRA-7486
//envoyboundary:allow import github.com/sjawhar/envoy/internal/roles dispatch://INFRA-7180
//envoyboundary:allow import github.com/sjawhar/envoy/internal/session dispatch://INFRA-7180
package outbox

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"sync"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/session"
)

func writeRoleSend(event model.Event, role string) {
	eventline.NewOutboxRoleSend(role, strconv.FormatInt(event.ID, 10), event.Actor.ID).Write()
}

// roleForwardAckTimeout bounds the wait for the stream's acknowledgement of a role forward's
// stored copy, which is what counts the forward as reached: no holder answers a forward. A
// forward the stream does not acknowledge holds back its own owner's later events for that long
// and nothing else: the batch waiting on it settles and releases every other owner as their own
// sends come in, and the batches beside it read and publish the owners it does not hold
// (Outbox.scan, lanes).
const roleForwardAckTimeout = 5 * time.Second

var errNoRoleReaders = errors.New("the outbox has no role-claim or session reader")

// roleForward is how a role route of one event reaches the role's holder: Dispatch resolves the
// holder itself (roles.ResolveHolder, the one resolution the listener's role routes and its role
// lane use) and forwards to the holder's agent subject, so nothing of Dispatch's crosses
// notifications.role.*. Exactly one of five holds:
//
//   - service is the copy's send through Envoy's role service, set wherever Deps.RoleSender is and
//     none of skip and err holds;
//   - keptFor names the role whose kept lane the copy is kept on: a role no live session holds,
//     for the holder that claims it next (keptOrSkipped), or one whose live holder an earlier copy
//     may still wait for there (keepBehindKeptCopies, keepExpiredCopiesAgain), which holder then
//     names. It is empty for every other forward;
//   - skip names why the destination counts as reached with nothing sent: the holder is the
//     event's own actor (the listener's echo skip), or the role token is one no claim can name,
//     which is kept for nobody;
//   - err names why the destination stays pending, backed off with an attempt counted and
//     retried, with heldState naming the holder's state behind it: the claim or the holder's
//     session could not be read (heldStateUnresolved), the holder is unresponsive
//     (session.Unresponsive), or nothing dates the holder at all (heldStateUndated);
//   - otherwise the envelope is forwarded to holder with a Request (sendChains).
//
// No arm of it takes anything from the holder: a claim stands until the listener's role-claim
// reaper finds its holder gone, so a stalled holder's role is still its own when it answers again
// (dispatch://INFRA-392).
//
// holder is the claim's holder whenever it is known, so the destination's key is the holder's agent
// subject (destination.key) even while it stays pending; a keep for a role no live session holds
// carries none. settledKeys is the comment's settled mentions by session, a delivered mention's
// included (decideRoleIntentCopy), which a keep stores on the copy it keeps so that whoever
// forwards it to the role's next holder keys it by that holder's own mention (keep,
// contracts.Envelope.MentionDedupeKeys). A keep of a comment's copy carries it, and so does the
// keep the expiry pass makes again of such a copy (keepExpiredCopiesAgain); it is empty for every
// other forward.
type roleForward struct {
	holder      string
	keptFor     string
	skip        string
	err         error
	heldState   string
	settledKeys map[string]string
	// resolvedAt is when the resolution that chose holder was made (forwardOf), which every
	// forward carries: a forward to a live holder's send judges it against
	// roles.ForwardFenceAge (forward), and the batch's record dates the role's claim by it
	// (deliveredGraph).
	resolvedAt time.Time
	// keepAttempt is the attempt a keep stores its copy for (bus.KeptAttemptMsgID): 0 or 1 for a
	// batch's own keep, and the attempt after the one whose copy expired for a keep the expiry pass
	// makes again (keepExpiredCopiesAgain). Every other forward ignores it.
	keepAttempt int
	service     *serviceSend
}

// errStaleRoleResolution is a forward whose resolution was roles.ForwardFenceAge old or older when
// its send started (roleForward.forward): it sends nothing and leaves the destination pending, and
// the outbox's next read of the event resolves the role's holder again.
var errStaleRoleResolution = errors.New("the resolution of the role's holder is too old to forward on")

// The states a forward is held on that are no session state of the holder's: the resolution never
// reached one. They are label values of the hold counter (Deps.RoleForwardsHeld) and words of the
// line a held event's back-off writes (waitForHolders), so they stay short and lower case, as
// session.State's own words are.
const (
	heldStateUndated = "undated"
	// heldStateUnresolved: the claim or the holder's session could not be read.
	heldStateUnresolved = "unresolved"

	heldControllerVacant = "unclaimed-controller"
)

// roleResolution is one role's holder as a batch resolved it, and when: at is the publisher's
// clock as the read answered (resolveRoles). The forward made of it carries that time
// (forwardOf), so a batch dates its forwards, and the role's claim its record states, by when the
// holder was read (resolveRoleHolders, deliveredGraph).
type roleResolution struct {
	resolution roles.Resolution
	err        error
	at         time.Time
}

func (r roleResolution) live() bool { return r.resolution.State == roles.Live }

var errControllerVacant = errors.New("no live session holds the controller role")

func eventRoleForward(deps Deps, event model.Event, role string, item contracts.Envelope, result roleResolution) *roleForward {
	forward := forwardOf(role, item, result.resolution, result.err, result.at)
	if event.Type == model.ControllerFeedEventType && forward.keptFor != "" {
		forward.keptFor = ""
		forward.heldState = heldControllerVacant
		forward.err = errControllerVacant
	}
	if deps.RoleSender != nil {
		return throughRoleService(event, role, forward)
	}
	return forward
}

// resolveRole resolves role's holder as the outbox reads it, within ctx: the role and session
// buckets directly (Deps.RoleClaims, Deps.Sessions), and the holder judged by the state its own
// last registration puts it in, with a holder that is not answering logged and its claim left
// exactly as it is. A resolution a store missing beside ENVOY_STREAMS_OPERATOR_MADE=1 stops is
// logged too, since its error names the store and the step that makes it. It is the one resolution
// a batch's open (resolveRoleHolders) and the handover behind a keep (handOverKept) share, so the
// liveness rule and those lines are written once.
func resolveRole(ctx context.Context, deps Deps, role string) (roles.Resolution, error) {
	if deps.RoleClaims == nil || deps.Sessions == nil {
		return roles.Resolution{}, errNoRoleReaders
	}
	resolution, err := roles.ResolveHolder(ctx, deps.RoleClaims, deps.Sessions, role)
	switch {
	case errors.Is(err, bus.ErrStreamNotMade), errors.Is(err, bus.ErrBucketMissing):
		slog.Error("dispatch outbox: a role's holder cannot be read while a store it needs is missing", "role", role, "error", err)
	case err == nil && resolution.State == roles.Lapsed:
		slog.Info("dispatch outbox: a role's holder is not answering", "role", role,
			"holder", resolution.Holder, "holder_state", resolution.HolderState,
			"last_seen", resolution.LastSeen, "claim_released", false)
	}
	return resolution, err
}

// resolveRoleHolders resolves the holder of every role a batch's events route to and have not
// reached yet, once per role and every role at once, within ctx (resolveRole), and gives each
// such role destination its forward (forwardOf) and each delivery intent of a role its holder. It
// reads the role and session buckets directly (Deps.RoleClaims, Deps.Sessions) and writes to
// neither: a holder that is not answering keeps its claim. Events that are not due are resolved
// too: their unreached role destinations hold later events back from the holder's agent subject.
func resolveRoleHolders(ctx context.Context, deps Deps, events []*batchEvent) {
	var routed []string
	seen := map[string]struct{}{}
	wantRole := func(role string) {
		if role == "" {
			return
		}
		if _, ok := seen[role]; !ok {
			seen[role] = struct{}{}
			routed = append(routed, role)
		}
	}
	for _, event := range events {
		for _, dest := range event.destinationsOf {
			if event.delivered.has(dest.subject) {
				continue
			}
			if dest.intent != nil {
				wantRole(intentRole(*dest.intent))
				continue
			}
			wantRole(dest.role)
		}
	}
	if len(routed) == 0 {
		return
	}
	resolved := resolveRoles(ctx, deps, routed)
	for _, event := range events {
		for index := range event.destinationsOf {
			dest := &event.destinationsOf[index]
			if dest.intent != nil {
				if holder := holderOf(resolved, intentRole(*dest.intent)); holder != "" {
					dest.intentHolder = holder
				}
				continue
			}
			if result, ok := resolved[dest.role]; ok {
				dest.forward = eventRoleForward(deps, event.event, dest.role, event.item, result)
			}
		}
	}
	keepBehindKeptCopies(ctx, deps, events)
}

// holderOf is the session resolved names as role's holder, and "" where the role was not
// resolved, its read failed or no claim holds it. A destination keyed on a holder - a delivery
// intent's, the intent pass's lane - takes the holder this answers and falls back to the role's
// own topic for "" (intentKey, resolveIntentPassRoles).
func holderOf(resolved map[string]roleResolution, role string) string {
	result, ok := resolved[role]
	if !ok || result.err != nil {
		return ""
	}
	return result.resolution.Holder
}

func resolveRoles(ctx context.Context, deps Deps, names []string) map[string]roleResolution {
	resolved := make(map[string]roleResolution, len(names))
	var mu sync.Mutex
	var wg sync.WaitGroup
	for _, role := range names {
		wg.Go(func() {
			var result roleResolution
			result.resolution, result.err = resolveRole(ctx, deps, role)
			result.at = time.Now()
			mu.Lock()
			resolved[role] = result
			mu.Unlock()
		})
	}
	wg.Wait()
	return resolved
}

// forwardOf maps a role's resolution to how item reaches it, as the listener's role lane maps the
// same resolution to its delivery outcomes, but for the unresponsive holder below, which the lane
// keeps for and the outbox does not:
//
//   - no claim (the listener's no_holder): kept on the role's kept lane for its next holder, who
//     is handed the copy inside the copy's hour (one hour from the keep);
//   - a holder whose own record is past the gone horizon (session.Gone, dated by that record or
//     by what the lookup remembers of it): kept as an unclaimed role is, as the listener keeps
//     it (roleKeepable). The listener's role-claim reaper releases that claim, unless an
//     unsubscribe, a deregistration or an edge listener's registration releases it first, and
//     the holder that claims the role next is handed the copy inside its hour;
//   - a holder past the live window and within that horizon (session.Unresponsive), which the
//     listener's lane keeps for too (roleKeepable): pending, so the event waits for the session
//     to answer again rather than being published to nobody, and nothing is kept, for the reason
//     below;
//   - a holder nothing dates - no record in the session bucket and no memory of one - pending
//     too: a bucket's maximum age can be shorter than the gone horizon, so a record it no longer
//     holds says the bucket forgot the session, not that the session died;
//   - a read that failed (the listener's lookup failures): pending;
//   - the holder is item's own actor session (the listener's echo skip): reached, nothing sent;
//   - otherwise a forward to the holder, stored on the holder's agent subject, which the stream
//     captures, under its own Nats-Msg-Id (send), so one copy is stored however often it is
//     sent; the stream's acknowledgement of that copy is what counts the forward as having
//     reached the holder, for every holder alike, because every holder is delivered its copy
//     from its own consumer by the listener's relay and answers the forward with nothing.
//
// A holder that is only unresponsive is the one no-holder case the outbox does not keep, and it
// stays the pending error above. The outbox sends a pending event again until the session answers
// and the forward reaches it, or until its record passes the gone horizon and the case above keeps
// the copy. A copy kept now would wait one hour, and its end would cost a keep of the outbox's
// bound (maxRoleKeeps) for a session that is still alive: the walk that drops it at the end of
// that hour tells Dispatch with an expiry notice (cmd/listener, endKeptCopyWithExpiryNotice), and
// the outbox keeps the event again or records it undelivered (readKeptExpiries).
//
// The listener's capability check (frameDeliveryMode) does not apply: a Dispatch envelope's payload
// is the event itself, which has no top-level delivery key, so the listener reads it as an untagged
// send that every holder takes.
//
// Every forward carries resolvedAt, the time the resolution was made: a live holder's send is
// fenced by it (forward), and the batch's record dates the role's claim by it (deliveredGraph).
func forwardOf(role string, item contracts.Envelope, resolution roles.Resolution, err error, resolvedAt time.Time) *roleForward {
	if err != nil {
		return &roleForward{holder: resolution.Holder, heldState: heldStateUnresolved, resolvedAt: resolvedAt,
			err: fmt.Errorf("resolve the role's holder: %w", err)}
	}
	holder := resolution.Holder
	switch resolution.State {
	case roles.Unclaimed:
		return keptOrSkipped(role, "the role has no claim", resolvedAt)
	case roles.Lapsed:
		if resolution.LastSeen == 0 {
			return &roleForward{holder: holder, heldState: heldStateUndated, resolvedAt: resolvedAt, err: fmt.Errorf(
				"the role's holder %s has no session record and nothing dates it", holder)}
		}
		if resolution.HolderState == session.Gone {
			return keptOrSkipped(role, "the role's holder is gone", resolvedAt)
		}
		return &roleForward{holder: holder, heldState: string(resolution.HolderState), resolvedAt: resolvedAt, err: fmt.Errorf(
			"the role's holder %s is %s: it has not heartbeated since %s",
			holder, resolution.HolderState, time.UnixMilli(resolution.LastSeen).UTC().Format(time.RFC3339))}
	}
	if item.SourceSession != "" && item.SourceSession == holder {
		return &roleForward{holder: holder, skip: "the role's holder is the event's actor", resolvedAt: resolvedAt}
	}
	return &roleForward{holder: holder, resolvedAt: resolvedAt}
}

// keptOrSkipped is how a role route no live holder can take reaches the role's next holder: a
// keep of the copy on the role's kept lane, which the holder that claims the role next inside the
// copy's hour is handed (cmd/listener/role_keep.go), and which the listener's walk drops at the end
// of that hour, or inside it when the role's live holder does not take its delivery mode or its
// forward is too large for the bus, with an expiry notice to Dispatch rather than a dead letter, so
// that the outbox keeps it again or records it undelivered (readKeptExpiries), and which a holder that
// claimed the role while the keep was in flight is handed by the keep itself (handOverKept). The keep
// carries no holder, so the route is keyed on its role topic as the skip it replaced was, and holds
// back no session's later events.
//
// One role token is not kept for and skips as it did before the kept lane, under skipped: one no
// claim can ever name (roles.Valid, the pattern POST /v1/roles/set refuses), since a copy kept
// under such a token waits for a claim that cannot be made and expires unread. That is the rule
// the listener's own keep follows (keepForNextHolder), which the two writers of a role's kept
// lane must agree on. resolvedAt is the resolution's time, which the forward carries (forwardOf).
func keptOrSkipped(role, skipped string, resolvedAt time.Time) *roleForward {
	if !roles.Valid(role) {
		return &roleForward{skip: skipped, resolvedAt: resolvedAt}
	}
	return &roleForward{keptFor: role, resolvedAt: resolvedAt}
}

func (f *roleForward) send(ctx context.Context, deps Deps, sender bus.Sender, item contracts.Envelope, handed *keptHandovers) <-chan error {
	if f.service != nil {
		return f.sendThroughRoleService(ctx, deps, item)
	}
	if f.keptFor != "" {
		return f.keep(ctx, deps, sender, item, handed)
	}
	return f.forward(deps, sender, item)
}

// forward is the one request a role destination makes of its holder's agent subject, which the
// route's own send makes and the handover behind a keep makes for each copy it hands over
// (send, giveKept).
//
// It goes to the holder as a listener's role forward carries it: its topic the role's, its event
// id unchanged, and its dedupe key the one contracts.RoleForwardDedupeKey names for this holder -
// the key of that holder's own mention of the comment where the envelope names one, else the
// prefix and the original's key for every key but the holder's own agent send key, which is
// carried as it is, so a copy of a comment keyed by the failed mention of the holder itself is
// dropped at that host rather than shown a second time. A copy kept for a role nobody held
// carries every mentioned session's settled key, a delivered mention's among them, which is how
// the handover behind the keep and the listener's drain each key it by the holder it reaches
// (keep, contracts.Envelope.MentionDedupeKeys). The listener's two forwarders of a role message
// ask the same rule (cmd/listener/role_lane.go, roleForward.forwarded), so the copies of one
// message forwarded by either carry one key and one MsgId.
//
// It goes to the holder's agent subject with a Request under the forward's MsgId
// (bus.ForwardMsgID of that key and the subject), so the stream, which captures agent subjects,
// stores one copy however often it is sent. The stream's acknowledgement of that copy is the
// answer, and what counts the forward as having reached the holder, for every holder alike: a
// holder is delivered its stored copy from its own consumer by the listener's relay and answers
// the request with nothing (INFRA-771).
//
// A forward whose resolution is roles.ForwardFenceAge old or older when its send starts sends
// nothing (errStaleRoleResolution) and the destination stays pending, so the next read of the
// event resolves the holder again: a takeover's copy of the previous holder's role messages reads
// that holder's subject for the record's life (cmd/listener role_takeover.go), and a forward
// started on a fresher resolution is stored where that copy reads it.
//
// The fence bounds when the send starts and not when the stream stores it: a forward that passed
// the fence and then stalled - a goroutine the machine did not run, a connection that held the
// publish - can be stored on the previous holder's subject after that takeover record has ended,
// and no copy would carry it to the role's next holder. So the stream's acknowledgement is judged
// again on this process's clock (Deps.now): a forward stored later than roles.ForwardFenceAge and
// its acknowledgement window (roleForwardAckTimeout, the wait its Request runs under) after its
// resolution is no delivery (roles.ForwardStoredTooLate). Its answer wraps
// roles.ErrForwardStoredTooLate, so the destination stays pending and the next read of the event
// resolves the holder again, as a stale resolution's does. The copy stored on the previous holder's
// subject stays there, and the next holder is forwarded the event under the same key the stream
// and its host drop a repeat of, so it takes it once.
func (f *roleForward) forward(deps Deps, sender bus.Sender, item contracts.Envelope) <-chan error {
	if now := deps.now(); roles.ResolutionTooOld(f.resolvedAt, now) {
		age := now.Sub(f.resolvedAt)
		stale := make(chan error, 1)
		stale <- fmt.Errorf("forward to %s: %w (resolved %s ago)", f.holder, errStaleRoleResolution, age.Round(time.Second))
		return stale
	}
	item.DedupeKey = contracts.RoleForwardDedupeKey(item, f.holder)
	subject := contracts.LegacyAgentSubject(f.holder)
	refusal, stored := refusedAtOnce(sender.Request(subject, item, bus.RequestOptions{
		MsgID:   bus.ForwardMsgID(item.DedupeKey, subject),
		Timeout: roleForwardAckTimeout,
	}))
	if refusal != nil {
		return failedAnswer(refusal)
	}
	answer := make(chan error, 1)
	go func() {
		err := <-stored
		now := deps.now()
		if err == nil {
			deps.observeSend(sendRoleForward, eventCreatedAt(item), now)
		}
		if err == nil && roles.ForwardStoredTooLate(f.resolvedAt, now, roleForwardAckTimeout) {
			err = fmt.Errorf("forward to %s: %w (resolved %s before the stream stored it)",
				f.holder, roles.ErrForwardStoredTooLate, now.Sub(f.resolvedAt).Round(time.Second))
		}
		answer <- err
	}()
	return answer
}

// keep stores item on the role's kept lane (bus.KeptRoleSubject) with one JetStream publish,
// under the id every writer of that lane keeps this message under (bus.KeptMsgID, the dedupe key
// and the role) for its first keep, or that id with the keep's attempt for a keep the expiry pass
// makes again (bus.KeptAttemptMsgID, keepAttempt), so the stream holds one copy of each keep
// however often the outbox retries it and whether the listener kept a copy of it too. The
// listener reads the attempt back from that id when the copy's hour ends and names it in the
// expiry notice it sends (cmd/listener/role_keep.go, keptCopyExpiry). The envelope is stored with
// its topic the role's and its dedupe key the original's, which is what the listener's own keep
// stores and what the drain's
// forward to the next holder reads (keepRoleMessage, walkKeptRole), and with the comment's
// settled mentions by session on it (contracts.Envelope.MentionDedupeKeys, settledKeys), which
// the holder that takes the copy is keyed by wherever it reaches that holder from: another session
// can claim the role before it does, and one stored key would show the comment a second time to every
// mentioned session but the one it names - a session whose mention was delivered among them,
// whose host claimed that mention's key and no other. A keep the stream does not acknowledge leaves
// the item pending for the outbox's own retry, which the MsgId makes idempotent at the stream.
//
// The map names the mentions of the comment that had settled when the keep was decided
// (decideRoleIntentCopy), which may be a part of them or none at all.
//
// Acknowledged, the copy is handed to the role's live holder, where it has one, behind each earlier
// copy which that holder was not given, before that answer is given (handOverKept). The handover is
// given the time of this publish, which is the copy's own age and what its forward carries
// (contracts.Envelope.KeptAt). The answer is the stream's acknowledgement where the holder has the
// copy or no live holder can take it, and else the handover's error: errKeptCopiesAhead, which leaves
// the event pending, or that of a handover on a connection that no longer answers a probe, or of one
// that was cut short (handOverKept). The publish is made on the batch's own goroutine, which issues
// every send of a window without waiting for any of them (sendChains), so the wait for the
// acknowledgement and the handover behind it run on a goroutine of their own, and the bound of those
// handovers is shared between them (handed, keptHandovers).
func (f *roleForward) keep(ctx context.Context, deps Deps, sender bus.Sender, item contracts.Envelope, handed *keptHandovers) <-chan error {
	keptAt := deps.now()
	item.MentionDedupeKeys = f.settledKeys
	handed.order.keeping(f.keptFor)
	refusal, stored := refusedAtOnce(sender.PublishStoredAsync(bus.KeptRoleSubject(f.keptFor), item, bus.KeptAttemptMsgID(item.DedupeKey, f.keptFor, f.keepAttempt)))
	if refusal != nil {
		return failedAnswer(refusal)
	}
	answer := make(chan error, 1)
	go func() {
		err := <-stored
		handed.order.keeping(f.keptFor)
		if err == nil {
			acknowledged := deps.now()
			if err = handOverKept(ctx, deps, sender, f.keptFor, item, keptAt, handed); !errors.Is(err, errKeptCopiesAhead) {
				deps.observeSend(sendRoleKept, eventCreatedAt(item), acknowledged)
			}
		}
		answer <- err
	}()
	return answer
}

// errHandoverProbeFailed is in the answer of a keep whose handover failed and whose probe of the
// keep's connection then failed too (handOverKept), beside the probe's own error, which wraps
// bus.ErrUnavailable. It says that the connection was probed already, and found not answering: a
// batch a send of which answered it gives the hold up for NATS lost without a second probe of the
// same connection (publishBatch).
var errHandoverProbeFailed = errors.New("the probe after the failed handover found its NATS connection not answering")

// handOverKept hands the copy just kept on role's kept lane to the session holding the role now, and
// before it each earlier copy on that lane which that session was not given, in the lane's order.
//
// A keep has a live holder behind it in two cases. The batch found an earlier copy on the lane, or
// could not read it, before it forwarded straight to the holder (keepBehindKeptCopies). Or a session
// claimed the role between the batch's resolution of its holder (resolveRoleHolders) and the keep
// (sendChains): that claim's own drain can have read the lane before the copy was on it and ended
// (cmd/listener/role_keep.go, drainKeptRole), and nothing walks it again until the listener's sweep,
// up to its interval later (sweepKeptRoleLanes). The listener closes the same race at its own keep,
// by starting a handover after every one of them (keepForNextHolder).
//
// The outbox forwards only what an outbox kept (keptByAnOutbox), each copy as the lane stores it and
// under the id the drain's forward of it would carry (bus.ForwardMsgID of the key
// contracts.RoleForwardDedupeKey names for that holder and the holder's agent subject, which is what
// roleForward.msgID in cmd/listener/role_lane.go makes of a Dispatch envelope). Whichever of the two
// forwards arrives second is collapsed by the stream's duplicate window and by the holder's own
// dedupe key, so the holder takes exactly one. It leaves the lane to the listener where a walk's
// claim stays outstanding on it (keptClaimPauses), or where an unexpired copy of a Dispatch message
// that no outbox kept comes next, a takeover's copy for one: that copy has a place in the order of
// its owner, and its receipt and its end are the listener's to write. A copy of any other source is
// passed over and stays the listener's to give, since no event of Dispatch is ordered behind it. An
// expired copy is passed over too, whoever kept it, as the drain passes it over, and so is one whose
// actor is the holder. Where the lane's newest copy cannot be read, item itself is forwarded, under
// the id that its copy's forward would carry. A copy the bus refuses, as one too large with what a
// forward adds, goes once more with its payload left out (standInEnvelope), so that it holds back no
// copy behind it.
//
// The copies stay on the lane as they are and no cursor is written for them: the cursor and the drain
// stay the authority for a holder that claims later, which is why what this outbox's own handovers
// delivered, and to which holder, is recorded (keptOrder). It needs no NATS grant the outbox does not
// hold and no second publisher.
//
// The reads are deps.KeptLanes, on the outbox's reply path in cmd/dispatch: a Deps with none makes no
// handover at all, and its kept copy waits for the listener's next handover of the lane - the
// role's next claim, a keep, the registration that makes a session holding the role live again
// or the claim route's refresh that does (subscribeHandler, roleSetHandler, cmd/listener/api.go),
// or the sweep.
//
// It answers nil where the holder has the copy, or where no live holder can take it: the holder is the
// event's actor, one that has stopped heartbeating, or none (resolveRole, forwardOf), and the copy
// then waits on the lane for the listener's next handover of it. It answers nil too for a copy that
// is no longer past the cursor or past what this outbox gave that holder: the holder of the time had
// it. A keep for a role no session holds so costs that one claim read.
//
// It answers errKeptCopiesAhead where a live holder does not have the copy yet, since the event is
// not delivered then. The batch settles that send as waiting (settleEvent) and sends the event again
// after mentionPendingDelay, with no attempt counted: its keep goes under the same message id, which
// the stream holds once, and the handover goes on past the last copy this one gave. The owner's later
// events for that holder, and its other copies of this event, wait behind it on the holder's chain
// (destination.key), so the handover is made before the keep's answer rather than beside it.
//
// A read or a forward that failed, while the batch's ctx stands, is followed by a probe of sender's
// connection (bus.Sender.Probe, probeTimeout), because a silence fails the read at its bound and
// sends no connection event: without it the chain would send into the silence, waiting out each
// send's acknowledgement before the batch probes and gives the hold up, past the take-over
// (TestAnOutboxThatLosesNATSInAKeepsHandoverGivesThePublisherToTheOther). A probe that answers is
// logged at Warn, and the answer is errKeptCopiesAhead. A probe that fails is logged at Error and
// answers the keep with an error wrapping errHandoverProbeFailed and the probe's own error, and so
// bus.ErrUnavailable: the batch settles the send lost and makes no further send, and gives the hold
// up for NATS lost with no second probe of that connection, unless its client has reconnected since
// it began (sendChains, publishBatch), counting the send failed (countPublishFailure), which it is to
// everyone reading the outage. The next scan sends the released event again. A keep of the expiry
// pass answered so is a send that found NATS unavailable (judgeSend): its row is released after
// retry.BaseDelay and kept again under the same id.
//
// A handover that ctx's end cut, at a read, at its forward or while its probe ran, answers that end,
// and one whose forward the window refused, past the hold's deadline or behind a shut reply path,
// answers that refusal (bus.ErrWindowDeadline, bus.ErrReplyPathShut). The batch settles such a keep
// lost and releases its event, which the next scan sends again before the owner's next one, as it
// does after a probe that failed. The error never wraps bus.ErrUnsent: the keep itself was stored.
//
// Each forward carries the time of its copy's keep (contracts.Envelope.KeptAt), as the drain's
// forward of a copy carries the time its message was first kept (the copy's store time, or a
// takeover's copy's first keep, bus.Keep.Since), so a holder can judge the message's
// age however it was reached. For the copy just kept that is the earlier of keptAt and its store
// time, so a repeat of the keep dates it as the first one did.
func handOverKept(ctx context.Context, deps Deps, sender bus.Sender, role string, item contracts.Envelope, keptAt time.Time, handed *keptHandovers) error {
	err := handOverKeptCopy(ctx, deps, sender, role, item, keptAt, handed)
	if err == nil || errors.Is(err, errKeptCopiesAhead) {
		return err
	}
	const cut = "hand role %s's kept copy of %s over, cut short: %w (%v)"
	for _, refusal := range []error{bus.ErrWindowDeadline, bus.ErrReplyPathShut} {
		if errors.Is(err, refusal) {
			return fmt.Errorf(cut, role, item.EventID, refusal, err)
		}
	}
	if ctx.Err() == nil {
		if probeErr := sender.Probe(probeTimeout); probeErr != nil {
			slog.Error("dispatch outbox: the copy kept for a role was not handed to the holder that claimed it, and the outbox's NATS connection does not answer",
				"role", role, "event_id", item.EventID, "error", err, "probe_error", probeErr)
			return fmt.Errorf("hand role %s's kept copy of %s over: %w: %w", role, item.EventID, errHandoverProbeFailed, probeErr)
		}
	}
	if ended := ctx.Err(); ended != nil {
		return fmt.Errorf(cut, role, item.EventID, ended, err)
	}
	slog.Warn("dispatch outbox: the copy kept for a role was not handed to its holder yet, and its event is sent again",
		"role", role, "event_id", item.EventID, "error", err)
	return fmt.Errorf("hand role %s's kept copy of %s over: %w (%v)", role, item.EventID, errKeptCopiesAhead, err)
}

// keptHandoverBound is short because a batch stays open for its handovers, and once an event of
// another batch is blocked, no owner's events are read until every open batch has ended. An event
// whose copy it leaves is sent again and goes on from there.
const keptHandoverBound = 5 * time.Second

// Another handover's send of a copy, and most walks, end within milliseconds, so a handover waits for
// them here rather than leave its event to the next try (mentionPendingDelay). A walk can also hold
// its claim until the claim's window ends (bus.KeptRoleClaimWindow), so the waits for a claim end
// after keptClaimPauses.
const (
	keptHandoverPause = 50 * time.Millisecond
	keptClaimPauses   = 500 * time.Millisecond
)

// handOverKeptCopy gives the role's holder the lane's copies one after the other, up to and including
// item's (giveNextKeptCopy), within what is left of the role's keptHandoverBound in this batch. Only
// the forward it is waiting for when that time ends can run past it, for its acknowledgement window
// (roleForwardAckTimeout). Where the stream is still storing another send of a copy, or a walk holds
// a claim on the lane, it waits keptHandoverPause, reads again and goes on, inside that same bound.
// handOverKept judges its failures.
func handOverKeptCopy(ctx context.Context, deps Deps, sender bus.Sender, role string, item contracts.Envelope, keptAt time.Time, handed *keptHandovers) error {
	if deps.KeptLanes == nil {
		return nil
	}
	pauses := deps.Clock
	if pauses == nil {
		pauses = clock.Real()
	}
	defer handed.begin(role)()
	forClaims := keptClaimPauses
	for {
		left := handed.left(role)
		if left <= 0 {
			return errKeptCopiesAhead
		}
		reached, err := giveNextKeptCopy(ctx, left, deps, sender, role, item, keptAt, handed.order)
		if err == nil && !reached {
			continue
		}
		claimed := errors.Is(err, errKeptLaneClaimed)
		pause := min(keptHandoverPause, handed.left(role))
		if claimed && forClaims <= 0 || !claimed && !errors.Is(err, errKeptCopyInProcess) || pause <= 0 {
			return err
		}
		if claimed {
			forClaims -= pause
		}
		if err := pauses.Sleep(ctx, pause); err != nil {
			return err
		}
	}
}

// keptHandovers is one batch's handovers behind its keeps. order is the outbox's own record of what
// those delivered and of the copies the bus refused, which outlives the batch, and spent is how long
// at least one of this batch's handovers of each role ran: all of a role's handovers in one batch
// share keptHandoverBound, however many of them run side by side, and each goes on where the one
// before stopped. A keep past that bound is left to the event's next try in silence, since the keep
// that used the time up has already warned.
//
// Keeps of one role sit on one chain for each owner and are sent in turn, but the handover behind
// each keep runs on a goroutine of its own (roleForward.keep) and the handovers of different owners
// run side by side, so every read and write of the map takes the mutex.
type keptHandovers struct {
	order *keptOrder
	mu    sync.Mutex
	spent map[string]*handoverTime
}

type handoverTime struct {
	running int
	since   time.Time
	ended   time.Duration
}

func newKeptHandovers() *keptHandovers {
	return &keptHandovers{order: newKeptOrder(), spent: map[string]*handoverTime{}}
}

func (h *keptHandovers) begin(role string) (end func()) {
	h.mu.Lock()
	defer h.mu.Unlock()
	spent := h.spent[role]
	if spent == nil {
		spent = &handoverTime{}
		h.spent[role] = spent
	}
	if spent.running == 0 {
		spent.since = time.Now()
	}
	spent.running++
	return func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		if spent.running--; spent.running == 0 {
			spent.ended += time.Since(spent.since)
		}
	}
}

func (h *keptHandovers) left(role string) time.Duration {
	h.mu.Lock()
	defer h.mu.Unlock()
	spent := h.spent[role]
	return keptHandoverBound - spent.ended - time.Since(spent.since)
}

// KeptLaneReader reads a role's kept lane and its drain cursor, and the stream's identity: the one
// capability beyond publishing that the handover behind a keep needs (handOverKept,
// giveNextKeptCopy), that the look before a forward to a live holder needs (keepBehindKeptCopies,
// keepExpiredCopiesAgain), and that the expiry pass's reads of the listeners' notices and of the
// copies they name need (readKeptExpiries, noticedCopy). The cursor read is the one the listener's own
// pass over a lane makes as well (cmd/listener/role_keep.go, readKeptLaneHead), so the two writers
// of a lane decode one body one way; the lane read differs, a pass reading the lane's last copy
// and this the first past the cursor. bus.Client answers the lane and cursor reads over the
// stored-message API, and the lane's message count and the identity with a stream info, both of
// which the outbox's own grant covers (natsgrant.Dispatch), and is what cmd/dispatch passes.
type KeptLaneReader interface {
	NextStoredMessage(ctx context.Context, subject string, seq uint64) (bus.StoredMessage, error)
	NextKeptMessage(ctx context.Context, subject string, after uint64, searched bus.KeptSearch) (bus.StoredMessage, bus.KeptSearch, error)
	// ReadKeptRoleCursor is role's drain cursor as the stream holds it, the zero cursor for a
	// lane no walk has written one for (bus.Client.ReadKeptRoleCursor).
	ReadKeptRoleCursor(ctx context.Context, role string) (bus.StoredKeptRoleCursor, error)
	// StreamID is the stream's identity (bus.StreamIDMetadataKey), and bus.ErrNoStreamID for a
	// stream that carries none (bus.Client.StreamID): what tells the expiry notices' cursor to
	// start again in a stream created again since it was written (keptExpiryStart).
	StreamID(ctx context.Context) (string, error)
}

// boundedKeptLanes is the outbox's kept-lane reader: New puts it in front of Deps.KeptLanes, so
// every read the outbox makes through that reader - the expiry pass's, a scan batch's before a
// forward to a live holder (keepBehindKeptCopies), and the handover's behind a
// keep, a scan batch's or a pass's (handOverKept) - runs under a deadline of probeTimeout within
// its caller's ctx. The wrapper reads the outbox's clock for each call and shows a deadline to
// nats.go even when the clock's own context has none. With no bus window clock, the stored-message
// flush still waits out its deadline rather than stopping on cancellation (bus confirmFlushed).
// Without a bound on the call, that deadline would default to storedMessageWait (10 s). The
// role and session buckets need no such bound, since each of their reads honours ctx and is
// bounded at readTimeout in internal/roles, and nor does a keep, whose answer a pass reads within
// its ctx (awaitAnswer).
type boundedKeptLanes struct {
	reader KeptLaneReader
	clock  *timerClock
}

func (b boundedKeptLanes) NextStoredMessage(ctx context.Context, subject string, seq uint64) (bus.StoredMessage, error) {
	ctx, cancel := clock.WithShownTimeout(*b.clock, ctx, probeTimeout)
	defer cancel()
	return b.reader.NextStoredMessage(ctx, subject, seq)
}

func (b boundedKeptLanes) NextKeptMessage(ctx context.Context, subject string, after uint64, searched bus.KeptSearch) (bus.StoredMessage, bus.KeptSearch, error) {
	ctx, cancel := clock.WithShownTimeout(*b.clock, ctx, probeTimeout)
	defer cancel()
	return b.reader.NextKeptMessage(ctx, subject, after, searched)
}

func (b boundedKeptLanes) ReadKeptRoleCursor(ctx context.Context, role string) (bus.StoredKeptRoleCursor, error) {
	ctx, cancel := clock.WithShownTimeout(*b.clock, ctx, probeTimeout)
	defer cancel()
	return b.reader.ReadKeptRoleCursor(ctx, role)
}

func (b boundedKeptLanes) StreamID(ctx context.Context) (string, error) {
	ctx, cancel := clock.WithShownTimeout(*b.clock, ctx, probeTimeout)
	defer cancel()
	return b.reader.StreamID(ctx)
}
