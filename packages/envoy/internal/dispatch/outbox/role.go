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
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/rolesend"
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

var errNoRoleReaders = errors.New("the outbox has no role-claim or session reader")

// roleForward is how an event's copy for a role goes out. Exactly one of skip, err and service is set. skip says why
// the role counts as reached with nothing sent, err why the copy waits, with heldState naming the state of the role's
// holder behind that, and service is the copy's send through Envoy's role service.
//
// holder is the role's holder where it is known, so the copy keeps its place behind earlier copies for that session.
// settledKeys is the comment's settled mentions by session (decideRoleIntentCopy), which the message carries so that
// whoever takes the role next has it under the key of its own mention.
type roleForward struct {
	holder      string
	skip        string
	err         error
	heldState   string
	settledKeys map[string]string
	resolvedAt  time.Time
	// keepAttempt is the number of the copy's id at the role service: 0 or 1 for the first, and one more after each
	// refusal (takeNewID).
	keepAttempt int
	service     *serviceSend
}

// The states a forward is held on that are no session state of the holder's. They are label values of the hold
// counter (Deps.RoleForwardsHeld) and words of the line that a held event's back-off writes (waitForHolders), so
// they stay short and lower case, as the states of a session are.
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

func eventRoleForward(event *batchEvent, role string, result roleResolution) *roleForward {
	resolution, feed := result.resolution, event.event.Type == model.ControllerFeedEventType
	forward := &roleForward{holder: resolution.Holder, resolvedAt: result.at}
	lapsed := resolution.State == roleresolution.Lapsed
	undated := lapsed && resolution.LastSeen == 0
	vacant := resolution.State == roleresolution.Unclaimed || lapsed && !undated && resolution.HolderState == roleresolution.SessionGone
	if vacant {
		forward.holder = ""
	}
	switch {
	case result.err != nil:
		forward.heldState, forward.err = heldStateUnresolved, fmt.Errorf("resolve the role's holder: %w", result.err)
	case vacant && !roleresolution.Valid(role):
		forward.skip = "no session can hold a role of that name"
	case result.live() && event.item.SourceSession != "" && event.item.SourceSession == forward.holder:
		forward.skip = "the role's holder is the event's actor"
	case feed && vacant:
		forward.heldState, forward.err = heldControllerVacant, errControllerVacant
	case feed && undated:
		forward.heldState = heldStateUndated
		forward.err = fmt.Errorf("the role's holder %s has no session record and nothing dates it", forward.holder)
	case feed && lapsed:
		forward.heldState = string(resolution.HolderState)
		forward.err = fmt.Errorf("the role's holder %s is %s: it has not heartbeated since %s",
			forward.holder, resolution.HolderState, time.UnixMilli(resolution.LastSeen).UTC().Format(time.RFC3339))
	default:
		second, _ := model.SecondIssue(event.event)
		forward.service = &serviceSend{role: role, connectedOnly: feed, projects: rolesend.Projects(event.event.Project, second)}
	}
	return forward
}

// resolveRole resolves role's holder as the outbox reads it, within ctx: the role's claim
// (Deps.RoleClaims) and the holder's record (Deps.Sessions), and the holder judged by the state its
// own last registration puts it in, with a holder that is not answering logged and its claim left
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
// reads Deps.RoleClaims and Deps.Sessions and writes to neither: a holder that is not answering
// keeps its claim. Events that are not due are resolved too: their unreached role destinations
// hold later events back from the holder.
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
			if event.delivered.has(dest.subject) || !needed(event, dest) {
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
				dest.forward = eventRoleForward(event, dest.role, result)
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
