//envoyboundary:allow import github.com/sjawhar/envoy/internal/bus dispatch://INFRA-7347
//envoyboundary:allow import github.com/sjawhar/envoy/internal/roles dispatch://INFRA-7347
//envoyboundary:allow import github.com/sjawhar/envoy/internal/session dispatch://INFRA-7347
package outbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"strings"
	"sync"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/session"
)

const roleForwardAckTimeout = 5 * time.Second

var errNoRoleReaders = errors.New("the outbox has no role-claim or session reader")

type roleForward struct {
	holder      string
	keptFor     string
	skip        string
	err         error
	heldState   string
	mentionKeys map[string]string
	settledKeys map[string]string
	resolvedAt  time.Time
	keepAttempt int
}

var errStaleRoleResolution = errors.New("the resolution of the role's holder is too old to forward on")

const (
	heldStateUndated    = "undated"
	heldStateUnresolved = "unresolved"

	heldControllerVacant = "unclaimed-controller"
)

type roleResolution struct {
	resolution roles.Resolution
	err        error
	at         time.Time
}

var errControllerVacant = errors.New("no live session holds the controller role")

func eventRoleForward(eventType, role string, item contracts.Envelope, result roleResolution) *roleForward {
	forward := forwardOf(role, item, result.resolution, result.err, result.at)
	if eventType == model.ControllerFeedEventType && forward.keptFor != "" {
		forward.keptFor = ""
		forward.heldState = heldControllerVacant
		forward.err = errControllerVacant
	}
	return forward
}

func resolveRole(ctx context.Context, deps Deps, role string) (roles.Resolution, error) {
	if deps.RoleClaims == nil || deps.Sessions == nil {
		return roles.Resolution{}, errNoRoleReaders
	}
	resolution, err := roles.ResolveHolder(ctx, deps.RoleClaims, deps.Sessions, role)
	if err == nil && resolution.State == roles.Lapsed {
		slog.Info("dispatch outbox: a role's holder is not answering", "role", role,
			"holder", resolution.Holder, "holder_state", resolution.HolderState,
			"last_seen", resolution.LastSeen, "claim_released", false)
	}
	return resolution, err
}

func resolveRoleHolders(ctx context.Context, deps Deps, events []*batchEvent, resolved map[string]roleResolution) {
	if resolved == nil {
		resolved = map[string]roleResolution{}
	}
	var routed []string
	seen := map[string]struct{}{}
	wantRole := func(role string) {
		if role == "" {
			return
		}
		if _, ok := resolved[role]; ok {
			return
		}
		if _, ok := seen[role]; !ok {
			seen[role] = struct{}{}
			routed = append(routed, role)
		}
	}
	for _, event := range events {
		for _, dest := range event.destinationsOf {
			if _, ok := event.delivered[dest.subject]; ok {
				continue
			}
			if dest.intent != nil {
				wantRole(intentRole(*dest.intent))
				continue
			}
			wantRole(dest.role)
		}
	}
	if len(routed) > 0 {
		maps.Copy(resolved, resolveRoles(ctx, deps, routed))
	}
	if len(resolved) == 0 {
		return
	}
	for _, event := range events {
		for index := range event.destinationsOf {
			dest := &event.destinationsOf[index]
			if dest.intent != nil {
				if holder := holderOf(resolved, intentRole(*dest.intent)); holder != "" {
					dest.intentHolder = holder
				}
				continue
			}
			result, ok := resolved[dest.role]
			if !ok {
				continue
			}
			dest.forward = eventRoleForward(event.event.Type, dest.role, event.item, result)
			dest.forward.mentionKeys = dest.mentionKeys
			dest.forward.settledKeys = dest.settledKeys
			if dest.postIntentComment != "" {
				continue
			}
			if roleCopyWaitsForAMention(event, *dest) {
				dest.waiting = true
				event.mentionPending = true
				continue
			}
			if holdsTheForwardAsARow(ctx, deps, event, dest) {
				continue
			}
			if dest.dedupeKey == "" {
				dest.dedupeKey = roleFallbackKey(dest.mentionKeys, dest.settledKeys, dest.mentionStates.unpinned, dest.forward)
			}
		}
	}
}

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

func resolveUnpinnedRoleMentions(ctx context.Context, deps Deps, read ...mentionDeliveries) map[string]roleResolution {
	var names []string
	seen := map[string]struct{}{}
	for _, deliveries := range read {
		if deliveries.unpinned == nil {
			continue
		}
		for role := range deliveries.unpinned.roles {
			if _, ok := seen[role]; ok {
				continue
			}
			seen[role] = struct{}{}
			names = append(names, role)
		}
	}
	if len(names) == 0 {
		return nil
	}
	resolved := resolveRoles(ctx, deps, names)
	for _, deliveries := range read {
		if deliveries.unpinned == nil {
			continue
		}
		for role, unpinned := range deliveries.unpinned.roles {
			if holder := resolved[role].resolution.Holder; holder != "" {
				if current, ok := deliveries.unpinned.holders[holder]; !ok || unpinned.state < current {
					deliveries.unpinned.holders[holder] = unpinned.state
				}
				continue
			}
			switch unpinned.state {
			case mentionSending:
				deliveries.unpinned.unnamedLive = true
			case mentionResending:
				deliveries.unpinned.unnamedResending = true
			default:
				continue
			}
			if !unpinned.pastBound {
				deliveries.unpinned.unnamedWithinBound = true
			}
		}
	}
	return resolved
}

func roleCopyWaitsForAMention(event *batchEvent, dest destination) bool {
	if _, reached := event.delivered[dest.subject]; reached {
		return false
	}
	switch forward := dest.forward; {
	case forward.keptFor != "":
		return dest.liveMention
	case forward.skip != "" || forward.err != nil:
		return false
	case dest.mentionStates.live(forward.holder):
		return true
	default:
		return dest.mentionStates.waitsForAnUnnamedMention(forward.holder) &&
			!dest.mentionStates.keyedByADeliveredMention(forward.holder)
	}
}

func holdsTheForwardAsARow(ctx context.Context, deps Deps, event *batchEvent, dest *destination) bool {
	forward := dest.forward
	if forward.keptFor != "" || forward.skip != "" || forward.err != nil || forward.holder == "" {
		return false
	}
	if _, reached := event.delivered[dest.subject]; reached {
		return false
	}
	if !dest.mentionStates.pastTheUnnamedForwardsBound(forward.holder) {
		return false
	}
	comment := mentionComment{ctx: ctx, deps: deps, event: event.event, id: payloadString(event.event.Payload, "id")}
	if err := comment.holdFallbackCopy(sessionMentions, forward.holder, dest.subject); err != nil {
		slog.Warn("dispatch outbox: a role forward past its mention bound could not be held as a row",
			"event", event.event.ID, "destination", dest.subject, "holder", forward.holder, "error", err)
		dest.waiting = true
		event.mentionPending = true
		return true
	}
	dest.heldAsARow = true
	return true
}

func roleFallbackKey(keys, settled map[string]string, unpinned *unpinnedRoleMentions, forward *roleForward) string {
	if forward == nil {
		return ""
	}
	if forward.holder != "" {
		if key := settled[forward.holder]; key != "" {
			return key
		}
		return unpinned.keyFor(forward.holder)
	}
	if forward.keptFor == "" || len(keys) == 0 {
		return ""
	}
	lowest := ""
	for sessionID := range keys {
		if lowest == "" || sessionID < lowest {
			lowest = sessionID
		}
	}
	return keys[lowest]
}

func fallbackRoleForward(ctx context.Context, deps Deps, item contracts.Envelope, destination string) *roleForward {
	role, ok := strings.CutPrefix(destination, contracts.RoleTopicPrefix)
	if !ok || role == "" {
		return nil
	}
	resolution, err := resolveRole(ctx, deps, role)
	return forwardOf(role, item, resolution, err, time.Now())
}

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

func keptOrSkipped(role, skipped string, resolvedAt time.Time) *roleForward {
	if !roles.Valid(role) {
		return &roleForward{skip: skipped, resolvedAt: resolvedAt}
	}
	return &roleForward{keptFor: role, resolvedAt: resolvedAt}
}

func (f *roleForward) send(ctx context.Context, deps Deps, sender bus.Sender, item contracts.Envelope, eventID int64, handed *keptHandovers) <-chan bus.Answer {
	if f.keptFor != "" {
		return f.keep(ctx, deps, sender, item, eventID, handed)
	}
	return f.forward(deps, sender, item, eventID)
}

func (f *roleForward) forward(deps Deps, sender bus.Sender, item contracts.Envelope, eventID int64) <-chan bus.Answer {
	if now := deps.now(); roles.ResolutionTooOld(f.resolvedAt, now) {
		age := now.Sub(f.resolvedAt)
		return failedAnswer(fmt.Errorf("forward to %s: %w (resolved %s ago)", f.holder, errStaleRoleResolution, age.Round(time.Second)))
	}
	item.DedupeKey = contracts.RoleForwardDedupeKey(item, f.holder)
	subject := contracts.LegacyAgentSubject(f.holder)
	stored := requestAt(deps, sender, subject, item, bus.RequestOptions{
		MsgID:   bus.ForwardMsgID(item.DedupeKey, subject),
		Timeout: roleForwardAckTimeout,
	})
	answer := make(chan bus.Answer, 1)
	go func() {
		got := <-stored
		if got.Err == nil {
			deps.observeSend(sendRoleForward, eventID, got.At)
		}
		if now := deps.now(); got.Err == nil && roles.ForwardStoredTooLate(f.resolvedAt, now, roleForwardAckTimeout) {
			got.Err = fmt.Errorf("forward to %s: %w (resolved %s before the stream stored it)",
				f.holder, roles.ErrForwardStoredTooLate, now.Sub(f.resolvedAt).Round(time.Second))
		}
		answer <- got
	}()
	return answer
}

func (f *roleForward) keep(ctx context.Context, deps Deps, sender bus.Sender, item contracts.Envelope, eventID int64, handed *keptHandovers) <-chan bus.Answer {
	keptAt := deps.now()
	item.MentionDedupeKeys = f.settledKeys
	stored := publishStoredAt(deps, sender, bus.KeptRoleSubject(f.keptFor), item, bus.KeptAttemptMsgID(item.DedupeKey, f.keptFor, f.keepAttempt))
	answer := make(chan bus.Answer, 1)
	go func() {
		got := <-stored
		if got.Err == nil {
			deps.observeSend(sendRoleKept, eventID, got.At)
			got.Err = handOverKept(ctx, deps, sender, f.keptFor, item, eventID, keptAt, handed)
		}
		answer <- got
	}()
	return answer
}

var errHandoverProbeFailed = errors.New("the probe after the failed handover found its NATS connection not answering")

func handOverKept(ctx context.Context, deps Deps, sender bus.Sender, role string, item contracts.Envelope, eventID int64, keptAt time.Time, handed *keptHandovers) error {
	err := handOverKeptCopy(ctx, deps, sender, role, item, eventID, keptAt, handed)
	if err == nil || lostToContextEnd(ctx, err) {
		return nil
	}
	if ctx.Err() == nil {
		if probeErr := sender.Probe(probeTimeout); probeErr != nil {
			slog.Error("dispatch outbox: the copy kept for a role was not handed to the holder that claimed it, and the handover's NATS connection does not answer",
				"role", role, "event_id", item.EventID, "error", err, "probe_error", probeErr)
			return fmt.Errorf("hand role %s's kept copy of %s over: %w: %w", role, item.EventID, errHandoverProbeFailed, probeErr)
		}
	}
	slog.Warn("dispatch outbox: the copy kept for a role was not handed to the holder that claimed it",
		"role", role, "event_id", item.EventID, "error", err)
	return nil
}

func handOverKeptCopy(ctx context.Context, deps Deps, sender bus.Sender, role string, item contracts.Envelope, eventID int64, keptAt time.Time, handed *keptHandovers) error {
	if deps.KeptLanes == nil {
		return nil
	}
	resolution, err := resolveRole(ctx, deps, role)
	if err != nil {
		return fmt.Errorf("resolve the holder of role %s, which a copy was just kept for: %w", role, err)
	}
	handover := forwardOf(role, item, resolution, nil, time.Now())
	if handover.keptFor != "" || handover.skip != "" || handover.err != nil {
		return nil
	}
	leads, seq, err := keptCopyLeadsTheLane(ctx, deps.KeptLanes, role, item, handed.handedTo(role, handover.holder))
	if err != nil || !leads {
		return err
	}
	stamped := keptAt.UnixMilli()
	item.KeptAt = &stamped
	if err := (<-handover.forward(deps, sender, item, eventID)).Err; err != nil {
		return fmt.Errorf("forward role %s's kept copy of %s to %s: %w", role, item.EventID, handover.holder, err)
	}
	handed.handed(role, handover.holder, seq)
	return nil
}

type keptHandovers struct {
	mu    sync.Mutex
	after map[string]keptHandover
}

type keptHandover struct {
	holder   string
	sequence uint64
}

func newKeptHandovers() *keptHandovers {
	return &keptHandovers{after: map[string]keptHandover{}}
}

func (h *keptHandovers) handedTo(role, holder string) uint64 {
	h.mu.Lock()
	defer h.mu.Unlock()
	if record := h.after[role]; record.holder == holder {
		return record.sequence
	}
	return 0
}

func (h *keptHandovers) handed(role, holder string, seq uint64) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if record := h.after[role]; record.holder == holder && record.sequence >= seq {
		return
	}
	h.after[role] = keptHandover{holder: holder, sequence: seq}
}

// KeptLaneReader reads a role's kept lane and its drain cursor, and the stream's identity: the one
// capability beyond publishing that the handover behind a keep needs (handOverKept,
// keptCopyLeadsTheLane), and the expiry pass's reads of the listeners' notices and of the copies
// they name (readKeptExpiries, readExpiredCopy). The cursor read is the one the listener's own
// pass over a lane makes as well (cmd/listener/role_keep.go, readKeptLaneHead), so the two writers
// of a lane decode one body one way; the lane read differs, a pass reading the lane's last copy
// and this the first past the cursor. bus.Client answers the lane and cursor reads over the
// stored-message API and the identity with a stream info, both of which the outbox's own grant
// covers (natsgrant.Dispatch), and is what cmd/dispatch passes.
type KeptLaneReader interface {
	NextStoredMessage(ctx context.Context, subject string, seq uint64) (bus.StoredMessage, error)
	ReadKeptRoleCursor(ctx context.Context, role string) (bus.StoredKeptRoleCursor, error)
	StreamID(ctx context.Context) (string, error)
}

type boundedKeptLanes struct {
	reader KeptLaneReader
	clock  *timerClock
}

func (b boundedKeptLanes) NextStoredMessage(ctx context.Context, subject string, seq uint64) (bus.StoredMessage, error) {
	ctx, cancel := clock.WithShownTimeout(*b.clock, ctx, probeTimeout)
	defer cancel()
	return b.reader.NextStoredMessage(ctx, subject, seq)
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

func keptCopyLeadsTheLane(ctx context.Context, reader KeptLaneReader, role string, item contracts.Envelope, handed uint64) (bool, uint64, error) {
	cursor, err := reader.ReadKeptRoleCursor(ctx, role)
	if err != nil {
		return false, 0, err
	}
	if cursor.Cursor.ClaimOutstanding(cursor.Written, time.Now) {
		return false, 0, nil
	}
	after := max(cursor.Cursor.Kept, handed)
	next, err := reader.NextStoredMessage(ctx, bus.KeptRoleSubject(role), after+1)
	if errors.Is(err, natsgo.ErrMsgNotFound) {
		return false, 0, nil
	}
	if err != nil {
		return false, 0, fmt.Errorf("read role %s's kept lane after %d: %w", role, after, err)
	}
	var head contracts.Envelope
	if err := json.Unmarshal(next.Data, &head); err != nil {
		return false, 0, nil
	}
	return head.DedupeKey == item.DedupeKey, next.Sequence, nil
}
