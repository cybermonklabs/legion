package outbox

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/roleresolution"
)

func writeRoleSends(event *batchEvent, state outcomeState) {
	for _, send := range event.sends {
		settled := send.state == reached || send.state == refused
		decided := send.state == failed || send.state == skipped
		if send.dest.role != "" && (settled || decided && state != released) {
			eventline.NewOutboxRoleSend(send.dest.role, strconv.FormatInt(event.event.ID, 10), event.event.Actor.ID).Write()
		}
	}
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
// holder itself (roleresolution.ResolveHolder, the one resolution the listener's role routes and its role
// lane use) and forwards to the holder's own subject, as a copy addressed to that session goes, so
// nothing of Dispatch's crosses notifications.role.*. Exactly one of five holds:
//
//   - service is the copy's send through Envoy's role service, set wherever roles are at service (Deps.atService) and
//     none of skip and err holds;
//   - keptFor names a role no claim holds, whose copy is kept on that role's kept lane for the
//     holder that claims it next (keepOrSkip, send), and is empty for every other forward;
//   - skip names why the destination counts as reached with nothing sent: the holder is the
//     event's own actor (the listener's echo skip), or nobody holds the role and no claim can
//     take its name, so that it is kept for nobody. The role service can hold a claim that the
//     role bucket does not show, so a name that is only too long for a new claim goes to it;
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
// subject (destination.key) even while it stays pending; a keep carries none, since it reaches no
// session. settledKeys is the comment's settled mentions by session, a delivered mention's
// included (decideRoleIntentCopy), which a keep stores on the copy it keeps so that whoever
// forwards it to the role's next holder keys it by that holder's own mention (keep,
// contracts.Envelope.MentionDedupeKeys). A keep of a comment's copy carries it, and so does the
// keep the expiry pass makes again of such a copy (keepExpiredCopiesAgain); it is empty for every
// other forward.
type roleForward struct {
	project     string
	holder      string
	keptFor     string
	skip        string
	err         error
	heldState   string
	settledKeys map[string]string
	// resolvedAt is when the resolution that chose holder was made (forwardOf), which every
	// forward carries: a forward to a live holder's send judges it against
	// roleresolution.ForwardFenceAge (forward), and the batch's record dates the role's claim by it
	// (deliveredGraph).
	resolvedAt time.Time
	// keepAttempt is the attempt a keep stores its copy for (bus.KeptAttemptMsgID): 0 or 1 for a
	// batch's own keep, and the attempt after the one whose copy expired for a keep the expiry pass
	// makes again (keepExpiredCopiesAgain). Every other forward ignores it.
	keepAttempt int
	busAnswer   <-chan error
	service     *serviceSend
}

// errStaleRoleResolution is a forward whose resolution was roleresolution.ForwardFenceAge old or older when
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
	resolution roleresolution.Resolution
	err        error
	at         time.Time
}

func (r roleResolution) live() bool { return r.resolution.State == roleresolution.Live }

var errControllerVacant = errors.New("no live session holds the controller role")

func isControllerRole(role string) bool {
	_, ok := bus.ControllerNoticeLane(role)
	return ok
}

func eventRoleForward(deps Deps, event *batchEvent, role string, result roleResolution) *roleForward {
	forward := forwardOf(event.project(), role, event.item, result.resolution, result.err, result.at)
	if event.event.Type == model.ControllerFeedEventType && forward.keptFor != "" {
		forward.keptFor = ""
		forward.heldState = heldControllerVacant
		forward.err = errControllerVacant
	}
	if deps.atService() {
		if result.resolution.State == roleresolution.Unclaimed && roleresolution.Valid(role) {
			forward.skip = ""
		}
		return throughRoleService(event.event, role, forward)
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
func resolveRole(ctx context.Context, deps Deps, role string) (roleresolution.Resolution, error) {
	if deps.roleHolder != nil {
		return deps.roleHolder(ctx, role)
	}
	resolution, err := readRoleHolder(ctx, deps, role)
	switch {
	case errors.Is(err, bus.ErrStreamNotMade), errors.Is(err, bus.ErrBucketMissing):
		slog.Error("dispatch outbox: a role's holder cannot be read while a store it needs is missing", "role", role, "error", err)
	case err == nil && resolution.State == roleresolution.Lapsed:
		slog.Info("dispatch outbox: a role's holder is not answering", "role", role,
			"holder", resolution.Holder, "holder_state", resolution.HolderState,
			"last_seen", resolution.LastSeen, "claim_released", false)
	}
	return resolution, err
}

func readRoleHolder(ctx context.Context, deps Deps, role string) (roleresolution.Resolution, error) {
	if deps.RoleClaims == nil || deps.Sessions == nil {
		return roleresolution.Resolution{}, errNoRoleReaders
	}
	return roleresolution.ResolveHolder(ctx, deps.RoleClaims, deps.Sessions, role)
}

const holderReadsAtOnce = 16

type holderRead struct {
	gate     chan struct{}
	claim    roleresolution.RoleClaim
	claimErr error
	claimed  bool
	result   roleResolution
	resolved bool
}

type holderReads struct {
	deps  Deps
	slots chan struct{}
	mu    sync.Mutex
	read  map[string]*holderRead
}

func newHolderReads(deps Deps) *holderReads {
	return &holderReads{deps: deps, slots: make(chan struct{}, holderReadsAtOnce), read: map[string]*holderRead{}}
}

func (h *holderReads) entry(role string) *holderRead {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.read[role] == nil {
		h.read[role] = &holderRead{gate: make(chan struct{}, 1)}
	}
	return h.read[role]
}

func (h *holderReads) RoleClaim(ctx context.Context, role string) (roleresolution.RoleClaim, error) {
	read := h.entry(role)
	select {
	case read.gate <- struct{}{}:
	case <-ctx.Done():
		return roleresolution.RoleClaim{}, ctx.Err()
	}
	defer func() { <-read.gate }()
	if read.claimed {
		return read.claim, read.claimErr
	}
	if h.deps.RoleClaims == nil {
		return roleresolution.RoleClaim{}, errNoRoleReaders
	}
	select {
	case h.slots <- struct{}{}:
	case <-ctx.Done():
		return roleresolution.RoleClaim{}, ctx.Err()
	}
	defer func() { <-h.slots }()
	read.claim, read.claimErr = h.deps.RoleClaims.RoleClaim(ctx, role)
	read.claimed = true
	return read.claim, read.claimErr
}

func (h *holderReads) holder(ctx context.Context, role string) (roleresolution.Resolution, error) {
	if _, err := h.RoleClaim(ctx, role); err != nil {
		return roleresolution.Resolution{}, err
	}
	read := h.entry(role)
	select {
	case read.gate <- struct{}{}:
	case <-ctx.Done():
		return roleresolution.Resolution{}, ctx.Err()
	}
	defer func() { <-read.gate }()
	if read.resolved {
		return read.result.resolution, read.result.err
	}
	select {
	case h.slots <- struct{}{}:
	case <-ctx.Done():
		return roleresolution.Resolution{}, ctx.Err()
	}
	defer func() { <-h.slots }()
	deps := h.deps
	deps.RoleClaims = fixedRoleClaim{claim: read.claim}
	read.result.resolution, read.result.err = readRoleHolder(ctx, deps, role)
	read.resolved = true
	return read.result.resolution, read.result.err
}

type fixedRoleClaim struct{ claim roleresolution.RoleClaim }

func (c fixedRoleClaim) RoleClaim(context.Context, string) (roleresolution.RoleClaim, error) {
	return c.claim, nil
}

func (h *holderReads) copyNeedsHolder(ctx context.Context, event *batchEvent, dest destination) bool {
	if !event.holderDecides(dest) {
		return false
	}
	if dest.intent != nil || dest.postIntentComment != "" || !roleresolution.Valid(dest.role) {
		return true
	}
	claim, err := h.RoleClaim(ctx, dest.role)
	return err != nil || claim.HolderSessionID == event.item.SourceSession
}

func (h *holderReads) resolveCopies(ctx context.Context, deps Deps, events []*batchEvent) {
	needed := map[string]struct{}{}
	for _, event := range events {
		for _, dest := range event.destinationsOf {
			if event.delivered.has(dest.subject) || !event.holderDecides(dest) {
				continue
			}
			role := dest.role
			if dest.intent != nil {
				role = intentRole(*dest.intent)
			}
			if role != "" {
				needed[role] = struct{}{}
			}
		}
	}
	var reads sync.WaitGroup
	for role := range needed {
		reads.Go(func() { _, _ = h.RoleClaim(ctx, role) })
	}
	reads.Wait()
	resolveHoldersOf(ctx, deps, events, func(event *batchEvent, dest destination) bool {
		return h.copyNeedsHolder(ctx, event, dest)
	})
}

// resolveRoleHolders resolves the holder of every role a batch's events route to and have not
// reached yet, once per role and every role at once, within ctx (resolveRole), and gives each
// such role destination its forward (forwardOf) and each delivery intent of a role its holder. It
// reads the role and session buckets directly (Deps.RoleClaims, Deps.Sessions) and writes to
// neither: a holder that is not answering keeps its claim. Events that are not due are resolved
// too: their unreached role destinations hold later events back from the holder.
func resolveRoleHolders(ctx context.Context, deps Deps, events []*batchEvent) {
	resolveHoldersOf(ctx, deps, events, func(*batchEvent, destination) bool { return true })
}

func (e *batchEvent) holderDecides(dest destination) bool {
	if dest.intent != nil {
		return slices.ContainsFunc(e.destinationsOf, func(beside destination) bool {
			return beside.postIntentComment != "" && !e.delivered.has(beside.subject)
		})
	}
	return dest.role != "" && (dest.postIntentComment != "" || e.item.SourceSession != "" || !roleresolution.Valid(dest.role))
}

func resolveHoldersOf(ctx context.Context, deps Deps, events []*batchEvent, needed func(*batchEvent, destination) bool) {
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
			if event.delivered.has(dest.subject) || dest.forward != nil || !needed(event, dest) {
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
			if result, ok := resolved[dest.role]; ok && dest.forward == nil {
				dest.forward = eventRoleForward(deps, event, dest.role, result)
			}
		}
	}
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
//   - otherwise a forward to the holder, stored on the holder's own subject, which the stream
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
// The listener's capability check (native.DeliveryMode) does not apply: a Dispatch envelope's payload
// is the event itself, which has no top-level delivery key, so the listener reads it as an untagged
// send that every holder takes.
//
// Every forward carries resolvedAt, the time the resolution was made: a live holder's send is
// fenced by it (forward), and the batch's record dates the role's claim by it (deliveredGraph).
func forwardOf(project, role string, item contracts.Envelope, resolution roleresolution.Resolution, err error, resolvedAt time.Time) *roleForward {
	holder := resolution.Holder
	forward := &roleForward{project: project, holder: holder, resolvedAt: resolvedAt}
	switch {
	case err != nil:
		forward.heldState, forward.err = heldStateUnresolved, fmt.Errorf("resolve the role's holder: %w", err)
	case resolution.State == roleresolution.Unclaimed:
		forward.keepOrSkip(role, resolution.State, "the role has no claim")
	case resolution.State == roleresolution.Lapsed && resolution.LastSeen == 0:
		forward.heldState = heldStateUndated
		forward.err = fmt.Errorf("the role's holder %s has no session record and nothing dates it", holder)
	case resolution.State == roleresolution.Lapsed && resolution.HolderState == roleresolution.SessionGone:
		forward.keepOrSkip(role, resolution.State, "the role's holder is gone")
	case resolution.State == roleresolution.Lapsed:
		forward.heldState = string(resolution.HolderState)
		forward.err = fmt.Errorf("the role's holder %s is %s: it has not heartbeated since %s",
			holder, resolution.HolderState, time.UnixMilli(resolution.LastSeen).UTC().Format(time.RFC3339))
	case item.SourceSession != "" && item.SourceSession == holder:
		forward.skip = "the role's holder is the event's actor"
	}
	return forward
}

// keepOrSkip is how a role route no live holder can take reaches the role's next holder: a
// keep of the copy on the role's kept lane, which the holder that claims the role next inside the
// copy's hour is handed (cmd/listener/role_keep.go), and which the listener's walk drops at the end
// of that hour, or inside it when the role's live holder does not take its delivery mode, with an
// expiry notice to Dispatch rather than a dead letter, so that the outbox
// keeps it again or records it undelivered (readKeptExpiries), and which a holder that claimed the
// role while the keep was in flight is handed by the keep itself (handOverKept). The keep carries
// no holder, so the route is keyed on the old form of its role topic as the skip it replaced was,
// and holds back no session's later events.
//
// A role that no session can take is not kept for and skips as it did before the kept lane, under
// skipped: one whose token no claim can ever name, or one that nobody holds and whose name is longer
// than a new claim takes. A copy kept for it would wait for a claim that cannot be made and expire
// unread. That is the rule of the claim route and of the listener's own keep (roleresolution.Keepable), which
// the two writers of a role's kept lane must agree on.
func (f *roleForward) keepOrSkip(role string, claim roleresolution.State, skipped string) {
	f.holder = ""
	if !roleresolution.Keepable(role, claim) {
		f.skip = skipped
		return
	}
	f.keptFor = role
}

func (f *roleForward) send(ctx context.Context, deps Deps, sender bus.Sender, item contracts.Envelope, handed *keptHandovers) <-chan error {
	if f.service != nil {
		return f.sendThroughRoleService(ctx, deps, item)
	}
	if f.keptFor != "" {
		return f.keep(ctx, deps, sender, item, handed)
	}
	return f.forwardWithin(ctx, deps, sender, item)
}

// forward is the one request a role destination makes of its holder's own subject, which the
// route's own send makes and the handover behind a keep makes again for the copy it hands over
// (send, handOverKeptCopy).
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
// It goes to the holder's own subject with a Request under the forward's MsgId (bus.ForwardMsgID of
// that key and the holder's agent subject, whichever subject the copy is stored on), so the stream,
// which captures both, stores one copy however often it is sent. The stream's acknowledgement of
// that copy is the answer, and what counts the forward as having reached the holder, for every
// holder alike: a holder is delivered its stored copy from its own consumer by the listener's relay
// and answers the request with nothing.
//
// A forward whose resolution is roleresolution.ForwardFenceAge old or older when its send starts sends
// nothing (errStaleRoleResolution) and the destination stays pending, so the next read of the
// event resolves the holder again: a takeover's copy of the previous holder's role messages reads
// that holder's subject for the record's life (cmd/listener role_takeover.go), and a forward
// started on a fresher resolution is stored where that copy reads it.
//
// The fence bounds when the send starts and not when the stream stores it: a forward that passed
// the fence and then stalled - a goroutine the machine did not run, a connection that held the
// publish - can be stored on the previous holder's subject after that takeover record has ended,
// and no copy would carry it to the role's next holder. So the stream's acknowledgement is judged
// again on this process's clock (Deps.now): a forward stored later than roleresolution.ForwardFenceAge and
// its acknowledgement window (roleForwardAckTimeout, the wait its Request runs under) after its
// resolution is no delivery (roleresolution.ForwardStoredTooLate). Its answer wraps
// roleresolution.ErrForwardStoredTooLate, so the destination stays pending and the next read of the event
// resolves the holder again, as a stale resolution's does. The copy stored on the previous holder's
// subject stays there, and the next holder is forwarded the event under the same key the stream
// and its host drop a repeat of, so it takes it once.
func (f *roleForward) forward(deps Deps, sender bus.Sender, item contracts.Envelope) <-chan error {
	return f.forwardWithin(context.Background(), deps, sender, item)
}

func (f *roleForward) forwardWithin(ctx context.Context, deps Deps, sender bus.Sender, item contracts.Envelope) <-chan error {
	if err := f.staleResolution(deps); err != nil {
		stale := make(chan error, 1)
		stale <- err
		return stale
	}
	item.DedupeKey = contracts.RoleForwardDedupeKey(item, f.holder)
	placed, unnamed := deps.SessionCopyForm.Place(f.project, f.holder)
	msgID := bus.ForwardMsgID(item.DedupeKey, contracts.LegacyAgentSubject(f.holder))
	var answerFromStore <-chan error
	if err := validateOutboxRoleDelivery(item); err != nil {
		return failedAnswer(err)
	}
	if ordinaryOutboxDelivery(item) {
		answerFromStore = publishAutomaticCopy(ctx, deps, f.holder, placed.Subject, item, msgID, func() error {
			return f.staleResolution(deps)
		})
	} else {
		f.busAnswer = sender.Request(placed.Subject, item, bus.RequestOptions{
			MsgID:     msgID,
			Timeout:   roleForwardAckTimeout,
			LaterCopy: item.KeptAt != nil,
		})
		refusal, stored := refusedAtOnce(f.busAnswer)
		if refusal != nil {
			return failedAnswer(refusal)
		}
		answerFromStore = stored
	}
	answer := make(chan error, 1)
	go func() {
		err := <-answerFromStore
		now := deps.now()
		if err == nil {
			deps.observeSend(sendRoleForward, eventCreatedAt(item), now)
			if unnamed != nil {
				warnNoForm(item.EventID, placed.Subject, unnamed)
			}
		}
		if err == nil && roleresolution.ForwardStoredTooLate(f.resolvedAt, now, roleForwardAckTimeout) {
			err = fmt.Errorf("forward to %s: %w (resolved %s before the stream stored it)",
				f.holder, roleresolution.ErrForwardStoredTooLate, now.Sub(f.resolvedAt).Round(time.Second))
		}
		answer <- err
	}()
	return answer
}

func (f *roleForward) staleResolution(deps Deps) error {
	if now := deps.now(); roleresolution.ResolutionTooOld(f.resolvedAt, now) {
		return fmt.Errorf("forward to %s: %w (resolved %s ago)", f.holder, errStaleRoleResolution, now.Sub(f.resolvedAt).Round(time.Second))
	}
	return nil
}
func (f *roleForward) keep(ctx context.Context, deps Deps, sender bus.Sender, item contracts.Envelope, handed *keptHandovers) <-chan error {
	if err := validateOutboxRoleDelivery(item); err != nil {
		return failedAnswer(err)
	}
	keptAt := deps.now()
	item.MentionDedupeKeys = f.settledKeys
	identity := &bus.KeptCopyIdentity{Key: bus.MsgIDKey(item).String(), Role: f.keptFor, Attempt: max(1, f.keepAttempt)}
	f.busAnswer = sender.PublishStoredAsync(bus.KeptRoleSubject(f.keptFor), item, identity.LogicalID(), identity)
	refusal, stored := refusedAtOnce(f.busAnswer)
	if refusal != nil {
		return failedAnswer(refusal)
	}
	answer := make(chan error, 1)
	go func() {
		err := <-stored
		if err == nil {
			deps.observeSend(sendRoleKept, eventCreatedAt(item), deps.now())
			var handedOver <-chan error
			if handedOver, err = handOverKept(ctx, deps, sender, f, item, keptAt, handed); handedOver != nil {
				f.busAnswer = handedOver
			}
		}
		answer <- err
	}()
	return answer
}

//carry:part role_handover.go
