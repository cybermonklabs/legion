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
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/rolesend"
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

type roleForward struct {
	holder      string
	skip        string
	err         error
	heldState   string
	settledKeys map[string]string
	resolvedAt  time.Time
	keepAttempt int
	service     *serviceSend
}

const (
	heldStateUnresolved = "unresolved"

	heldControllerVacant = "unclaimed-controller"
)

// RoleHolders says who holds a role. Its error matches envoy.ErrNoRoleHolder where nobody does.
type RoleHolders interface {
	Holder(ctx context.Context, role string) (envoy.RoleHolder, error)
}

// HolderSessions says how a session stands. Its error matches envoy.ErrNotFound for one that is gone.
type HolderSessions interface {
	Session(ctx context.Context, sessionID string) (envoy.Session, error)
}

type heldRole struct {
	envoy.RoleHolder
	session envoy.Session
}

func (h heldRole) vacant() bool { return h.SessionID == "" || h.session.State == envoy.StateGone }

type roleResolution struct {
	held heldRole
	err  error
	at   time.Time
}

func (r roleResolution) live() bool { return r.held.session.State == envoy.StateLive }

var errControllerVacant = errors.New("no live session holds the controller role")

func eventRoleForward(event *batchEvent, role string, result roleResolution) *roleForward {
	held, feed := result.held, event.event.Type == model.ControllerFeedEventType
	forward := &roleForward{holder: held.SessionID, resolvedAt: result.at}
	vacant := held.vacant()
	if vacant {
		forward.holder = ""
	}
	switch {
	case result.err != nil:
		forward.heldState, forward.err = heldStateUnresolved, fmt.Errorf("resolve the role's holder: %w", result.err)
	case vacant && !contracts.ValidRoleName(role):
		forward.skip = "no session can hold a role of that name"
	case result.live() && event.item.SourceSession != "" && event.item.SourceSession == forward.holder:
		forward.skip = "the role's holder is the event's actor"
	case feed && vacant:
		forward.heldState, forward.err = heldControllerVacant, errControllerVacant
	case feed && !result.live():
		forward.heldState = held.session.State
		forward.err = fmt.Errorf("the role's holder %s is %s: it was last seen at %s",
			forward.holder, held.session.State, time.UnixMilli(held.session.LastSeen).UTC().Format(time.RFC3339))
	default:
		second, _ := model.SecondIssue(event.event)
		forward.service = &serviceSend{role: role, connectedOnly: feed, projects: rolesend.Projects(event.event.Project, second)}
	}
	return forward
}

func resolveRole(ctx context.Context, deps Deps, role string) (heldRole, error) {
	if deps.roleHolder != nil {
		return deps.roleHolder(ctx, role)
	}
	held, err := readClaim(ctx, deps, role)
	if err == nil {
		held, err = readHolder(ctx, deps, held)
	}
	if state := held.session.State; err == nil && held.SessionID != "" && state != envoy.StateLive {
		slog.Info("dispatch outbox: a role's holder is not answering", "role", role,
			"holder", held.SessionID, "holder_state", state, "last_seen", held.session.LastSeen, "claim_released", false)
	}
	return held, err
}

func readClaim(ctx context.Context, deps Deps, role string) (heldRole, error) {
	if deps.RoleHolders == nil || deps.Sessions == nil {
		return heldRole{}, errNoRoleReaders
	}
	holder, err := deps.RoleHolders.Holder(ctx, role)
	if errors.Is(err, envoy.ErrNoRoleHolder) {
		return heldRole{}, nil
	}
	return heldRole{RoleHolder: holder}, err
}

func readHolder(ctx context.Context, deps Deps, held heldRole) (heldRole, error) {
	if held.SessionID == "" {
		return held, nil
	}
	session, err := deps.Sessions.Session(ctx, held.SessionID)
	switch {
	case errors.Is(err, envoy.ErrNotFound):
		held.session = envoy.Session{SessionID: held.SessionID, State: envoy.StateGone}
	case err != nil:
		return held, fmt.Errorf("read the session %s that holds the role: %w", held.SessionID, err)
	default:
		held.session = session
	}
	return held, nil
}

const holderReadsAtOnce = 16

type holderRead struct {
	gate     chan struct{}
	held     heldRole
	claimErr error
	claimed  bool
	err      error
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

func enter(ctx context.Context, gate chan struct{}) error {
	select {
	case gate <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (h *holderReads) claim(ctx context.Context, role string) (heldRole, error) {
	read := h.entry(role)
	if err := enter(ctx, read.gate); err != nil {
		return heldRole{}, err
	}
	defer func() { <-read.gate }()
	if read.claimed {
		return read.held, read.claimErr
	}
	if err := enter(ctx, h.slots); err != nil {
		return heldRole{}, err
	}
	defer func() { <-h.slots }()
	read.held, read.claimErr = readClaim(ctx, h.deps, role)
	read.claimed = true
	return read.held, read.claimErr
}

func (h *holderReads) holder(ctx context.Context, role string) (heldRole, error) {
	if _, err := h.claim(ctx, role); err != nil {
		return heldRole{}, err
	}
	read := h.entry(role)
	if err := enter(ctx, read.gate); err != nil {
		return heldRole{}, err
	}
	defer func() { <-read.gate }()
	if read.resolved {
		return read.held, read.err
	}
	if err := enter(ctx, h.slots); err != nil {
		return heldRole{}, err
	}
	defer func() { <-h.slots }()
	read.held, read.err = readHolder(ctx, h.deps, read.held)
	read.resolved = true
	return read.held, read.err
}

func (h *holderReads) copyNeedsHolder(ctx context.Context, event *batchEvent, dest destination) bool {
	if !event.holderDecides(dest) {
		return false
	}
	if dest.intent != nil || dest.postIntentComment != "" || !contracts.ValidRoleName(dest.role) {
		return true
	}
	held, err := h.claim(ctx, dest.role)
	return err != nil || held.SessionID == event.item.SourceSession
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
		reads.Go(func() { _, _ = h.claim(ctx, role) })
	}
	reads.Wait()
	resolveHoldersOf(ctx, deps, events, func(event *batchEvent, dest destination) bool {
		return h.copyNeedsHolder(ctx, event, dest)
	})
}

func resolveRoleHolders(ctx context.Context, deps Deps, events []*batchEvent) {
	resolveHoldersOf(ctx, deps, events, func(*batchEvent, destination) bool { return true })
}

func (e *batchEvent) holderDecides(dest destination) bool {
	if dest.intent != nil {
		return slices.ContainsFunc(e.destinationsOf, func(beside destination) bool {
			return beside.postIntentComment != "" && !e.delivered.has(beside.subject)
		})
	}
	return dest.role != "" && (dest.postIntentComment != "" || e.item.SourceSession != "" || !contracts.ValidRoleName(dest.role))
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
	return result.held.SessionID
}

func resolveRoles(ctx context.Context, deps Deps, names []string) map[string]roleResolution {
	resolved := make(map[string]roleResolution, len(names))
	var mu sync.Mutex
	var wg sync.WaitGroup
	for _, role := range names {
		wg.Go(func() {
			var result roleResolution
			result.held, result.err = resolveRole(ctx, deps, role)
			result.at = time.Now()
			mu.Lock()
			resolved[role] = result
			mu.Unlock()
		})
	}
	wg.Wait()
	return resolved
}
