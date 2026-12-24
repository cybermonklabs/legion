//envoyboundary:allow import github.com/sjawhar/envoy/internal/bus dispatch://INFRA-7349
package outbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox/copyrule"
	"github.com/sjawhar/envoy/internal/dispatch/retry"
	"github.com/sjawhar/envoy/internal/lonecr"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const fallbackClaim = time.Minute

const unnamedForwardBound = 2 * model.DeliveryClaimLapse

var unnamedForwardBoundInterval = fmt.Sprintf("interval '%d seconds'", int64(unnamedForwardBound/time.Second))

const mentionAbandonedError = "the outbox published the comment's own copy instead; the send was abandoned"

type mentionDeliveries struct {
	sessions           mentionOutcomes
	targets            mentionOutcomes
	fallbackKeys       map[string]string
	settledKeys        map[string]string
	deliveredMentions  map[string]struct{}
	targetFallbackKeys map[string]string
	held               map[string]struct{}
	unpinned           *unpinnedRoleMentions
}

func newMentionDeliveries() mentionDeliveries {
	return mentionDeliveries{
		sessions:           mentionOutcomes{kind: sessionMentions, states: map[string]mentionState{}},
		targets:            mentionOutcomes{kind: targetMentions, states: map[string]mentionState{}},
		fallbackKeys:       map[string]string{},
		settledKeys:        map[string]string{},
		deliveredMentions:  map[string]struct{}{},
		targetFallbackKeys: map[string]string{},
		held:               map[string]struct{}{},
		unpinned:           newUnpinnedRoleMentions(),
	}
}

func (d mentionDeliveries) of(kind mentionKind) (mentionHolds, map[string]string) {
	if kind == targetMentions {
		return mentionHolds{outcomes: d.targets}, d.targetFallbackKeys
	}
	return d.holds(), d.fallbackKeys
}

func (d mentionDeliveries) holds() mentionHolds {
	return mentionHolds{outcomes: d.sessions, unpinned: d.unpinned, delivered: d.deliveredMentions}
}

func (d mentionDeliveries) anyLive() bool {
	for _, outcomes := range [...]mentionOutcomes{d.sessions, d.targets} {
		for _, state := range outcomes.states {
			if state == mentionSending {
				return true
			}
		}
	}
	return false
}

func (d mentionDeliveries) liveFor(sessionID string) bool {
	holds := d.holds()
	return holds.live(sessionID) || holds.waitsForAnUnnamedMention(sessionID)
}

func (d mentionDeliveries) decidesCopyFor(sessionID string) bool {
	return mentionDecidesTheCopy(d.holds().named(sessionID))
}

type mentionComment struct {
	ctx   context.Context
	deps  Deps
	event model.Event
	id    string
}

type mentionKind int

const (
	sessionMentions mentionKind = iota
	targetMentions
)

func (k mentionKind) attemptKey() string {
	if k == targetMentions {
		return "target"
	}
	return model.MentionSessionSQL("comment_deliveries")
}

func (k mentionKind) fallbackColumn() string {
	if k == targetMentions {
		return "target"
	}
	return "session_id"
}

type mentionState int

const (
	mentionSent mentionState = iota
	mentionResending
	mentionSending
	mentionAbandoned
	mentionFailed
)

func mentionDecidesTheCopy(state mentionState) bool {
	return state != mentionFailed
}

func mentionStateOf(sent, resending, sending, abandoned bool) mentionState {
	switch {
	case sent:
		return mentionSent
	case resending:
		return mentionResending
	case sending:
		return mentionSending
	case abandoned:
		return mentionAbandoned
	}
	return mentionFailed
}

type mentionOutcomes struct {
	kind   mentionKind
	states map[string]mentionState
}

func (o mentionOutcomes) state(key string) mentionState {
	if state, ok := o.states[key]; ok {
		return state
	}
	return mentionFailed
}

type unpinnedRoleMentions struct {
	roles              map[string]unpinnedRole
	holders            map[string]mentionState
	unnamedLive        bool
	unnamedResending   bool
	unnamedWithinBound bool
}

type unpinnedRole struct {
	state          mentionState
	idempotencyKey string
	pastBound      bool
}

func newUnpinnedRoleMentions() *unpinnedRoleMentions {
	return &unpinnedRoleMentions{
		roles:   map[string]unpinnedRole{},
		holders: map[string]mentionState{},
	}
}

func (u *unpinnedRoleMentions) record(commentID, target, mode string, state mentionState, pastBound bool) {
	parsed, err := model.ParseRoute(target)
	if err != nil || parsed.Kind != "role" {
		return
	}
	current, ok := u.roles[parsed.ID]
	pastBound = pastBound || current.pastBound
	if ok && current.state <= state {
		current.pastBound = pastBound
		u.roles[parsed.ID] = current
		return
	}
	u.roles[parsed.ID] = unpinnedRole{
		state:          state,
		idempotencyKey: model.CommentMentionIdempotencyKey(commentID, target, mode),
		pastBound:      pastBound,
	}
}

func (u *unpinnedRoleMentions) state(sessionID string) mentionState {
	if u == nil {
		return mentionFailed
	}
	if held, ok := u.holders[sessionID]; ok {
		return held
	}
	return mentionFailed
}

func (u *unpinnedRoleMentions) liveUnnamed() bool {
	return u != nil && u.unnamedLive
}

func (u *unpinnedRoleMentions) resendingUnnamed() mentionState {
	if u == nil || !u.unnamedResending {
		return mentionFailed
	}
	return mentionResending
}

func (u *unpinnedRoleMentions) owedWithinTheForwardsBound() bool {
	return u != nil && u.unnamedWithinBound
}

func (u *unpinnedRoleMentions) owedPastTheForwardsBound() bool {
	return u != nil && u.unnamedResending && !u.unnamedWithinBound
}

func (u *unpinnedRoleMentions) keyFor(sessionID string) string {
	if u == nil || len(u.roles) != 1 || sessionID == "" {
		return ""
	}
	for _, role := range u.roles {
		return contracts.AgentSendDedupeKey(sessionID, role.idempotencyKey)
	}
	return ""
}

type mentionHolds struct {
	outcomes  mentionOutcomes
	unpinned  *unpinnedRoleMentions
	delivered map[string]struct{}
}

func (h mentionHolds) state(key string) mentionState {
	state := h.named(key)
	if held := h.unpinned.resendingUnnamed(); held < state {
		return held
	}
	return state
}

func (h mentionHolds) named(key string) mentionState {
	state := h.outcomes.state(key)
	if held := h.unpinned.state(key); held < state {
		return held
	}
	return state
}

func (h mentionHolds) liveUnnamed() bool {
	return h.unpinned.liveUnnamed()
}

func (h mentionHolds) waitsForAnUnnamedMention(key string) bool {
	return h.unpinned.owedWithinTheForwardsBound() && h.unpinned.keyFor(key) == ""
}

func (h mentionHolds) keyedByADeliveredMention(key string) bool {
	_, delivered := h.delivered[key]
	return delivered
}

func (h mentionHolds) pastTheUnnamedForwardsBound(key string) bool {
	return h.unpinned.owedPastTheForwardsBound() && h.unpinned.keyFor(key) == ""
}

func (h mentionHolds) live(key string) bool {
	return h.named(key) == mentionSending
}

func (o mentionOutcomes) record(key string, state mentionState) {
	if current, ok := o.states[key]; !ok || state < current {
		o.states[key] = state
	}
}

type copyHold int

const (
	copyGoes copyHold = iota
	copyLeftToTheMention
	copyWaitsForAnUnnamedMention
)

type mentionAction struct {
	outcomes    mentionOutcomes
	key         string
	destination string
	state       mentionState
}

func (d *destinations) leftTo(holds mentionHolds, key, destination string, unnamed bool) copyHold {
	if _, ok := d.mentions.held[destination]; ok {
		return copyLeftToTheMention
	}
	state := holds.state(key)
	if state == mentionAbandoned {
		d.planMention(mentionAction{outcomes: holds.outcomes, key: key, state: state})
		d.mentionPending = true
		return copyLeftToTheMention
	}
	if unnamed && state > mentionSending && holds.liveUnnamed() {
		d.mentionPending = true
		return copyWaitsForAnUnnamedMention
	}
	if !mentionDecidesTheCopy(state) {
		return copyGoes
	}
	switch state {
	case mentionSent:
		return copyLeftToTheMention
	case mentionSending:
		d.mentionPending = true
		return copyLeftToTheMention
	case mentionResending:
		if _, ok := d.delivered[destination]; ok {
			return copyLeftToTheMention
		}
		d.planMention(mentionAction{
			outcomes: holds.outcomes, key: key, destination: destination, state: state,
		})
		return copyLeftToTheMention
	}
	return copyGoes
}

func suppressesCurrentRoute(payload any, current *string, d *destinations) bool {
	if !payloadBool(payload, "suppress_route") || current == nil || *current == "" {
		return false
	}
	topic := routeTopic(*current)
	if topic == "" {
		return false
	}
	sessionID := payloadString(payload, "suppressed_route_session_id")
	if sessionID == "" {
		target := payloadSuppressedRouteTarget(payload)
		return target != "" && *current == target &&
			d.leftTo(mentionHolds{outcomes: d.mentions.targets}, target, topic, false) != copyGoes
	}
	if *current != payloadString(payload, "suppressed_route") && *current != "session:"+sessionID {
		return false
	}
	return d.leftTo(d.mentions.holds(), sessionID, topic, false) != copyGoes
}

func routeTopic(route string) string {
	parsed, err := model.ParseRoute(route)
	if err != nil {
		return ""
	}
	switch parsed.Kind {
	case "role":
		return contracts.RoleTopicPrefix + parsed.ID
	case "session":
		return contracts.LegacyAgentSubject(parsed.ID)
	}
	return ""
}

func payloadSuppressedRouteTarget(payload any) string {
	route := payloadString(payload, "suppressed_route")
	if !payloadBool(payload, "suppress_route") || route == "" || payloadString(payload, "suppressed_route_session_id") != "" {
		return ""
	}
	values, _ := payload.(map[string]any)
	mentions, _ := values["mentions"].([]any)
	for _, entry := range mentions {
		if payloadString(entry, "target") == route {
			return route
		}
	}
	return ""
}

func payloadHasMentions(payload any) bool {
	values, _ := payload.(map[string]any)
	mentions, _ := values["mentions"].([]any)
	return len(mentions) > 0
}

func (c mentionComment) holdFallbackCopy(kind mentionKind, key, destination string) error {
	if err := c.deps.lanes.statement(func() error {
		_, err := c.deps.Store.Pool.Exec(c.ctx, `
		insert into comment_fallback_copies (comment_id, destination, event_id, `+kind.fallbackColumn()+`)
		values ($1, $2, $3, $4)
		on conflict (comment_id, destination) do nothing
	`, c.id, destination, c.event.ID, key)
		return err
	}); err != nil {
		return fmt.Errorf("hold the fallback copy of comment %q at %s: %w", c.id, destination, err)
	}
	return nil
}

func (c mentionComment) settleAbandoned(kind mentionKind, key string) (state mentionState, err error) {
	ctx, deps, event, commentID := c.ctx, c.deps, c.event, c.id
	defer func() {
		if err != nil {
			err = fmt.Errorf("settle the abandoned mention attempts of comment %q for %q: %w", commentID, key, err)
		}
	}()
	var receipts []model.Event
	if err := deps.lanes.statement(func() error {
		tx, err := deps.Store.Pool.Begin(ctx)
		if err != nil {
			return err
		}
		defer tx.Rollback(ctx)
		owner := model.Event{IssueKey: event.IssueKey, ArtifactID: event.ArtifactID}
		if err := deps.Broker.LockOwners(ctx, tx, owner); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `
		update comment_deliveries set state = 'failed', error = $3
		where comment_id = $1 and `+kind.attemptKey()+` = $2 and state = 'pending' and `+model.MentionAbandonedSQL("comment_deliveries")+`
		returning target, attempt, delivery, session_id, reply_id::text
	`, commentID, key, mentionAbandonedError)
		if err != nil {
			return err
		}
		var askID *string
		if id := payloadString(event.Payload, "ask_id"); id != "" {
			askID = &id
		}
		settled, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (model.CommentDeliveryEventPayload, error) {
			receipt := model.CommentDeliveryEventPayload{
				CommentID: commentID, AskID: askID, State: "failed", Error: mentionAbandonedError,
			}
			err := row.Scan(&receipt.Target, &receipt.Attempt, &receipt.Delivery, &receipt.SessionID, &receipt.ReplyID)
			return receipt, err
		})
		if err != nil {
			return err
		}
		receipts = make([]model.Event, 0, len(settled))
		for _, payload := range settled {
			receipt := owner
			receipt.Type, receipt.Actor, receipt.Payload = "comment.delivery", event.Actor, payload
			appended, err := deps.Broker.Append(ctx, tx, receipt)
			if err != nil {
				return err
			}
			receipts = append(receipts, appended)
		}
		var sent, resending, pending bool
		if err := tx.QueryRow(ctx, `
		select coalesce(bool_or(state in `+model.DeliveryTakenStatesSQL+`), false),
		       coalesce(bool_or(state = 'pending' and `+model.MentionResumedSQL("comment_deliveries")+`), false),
		       coalesce(bool_or(state = 'pending'), false)
		from comment_deliveries
		where comment_id = $1 and `+kind.attemptKey()+` = $2
	`, commentID, key).Scan(&sent, &resending, &pending); err != nil {
			return err
		}
		if err := tx.Commit(ctx); err != nil {
			return err
		}
		state = mentionStateOf(sent, resending, pending, false)
		return nil
	}); err != nil {
		return 0, err
	}
	for _, receipt := range receipts {
		deps.Broker.Publish(receipt)
	}
	return state, nil
}

type fallbackCopy struct {
	commentID   string
	destination string
	eventID     int64
	key         string
	kind        mentionKind
	attempts    int
	claim       time.Time
}

func (c fallbackCopy) ofASessionsOwnTopic() bool {
	return c.kind == sessionMentions && c.destination == contracts.LegacyAgentSubject(c.key)
}

type fallbackEvent struct {
	event model.Event
	slug  string
}

type fallbackRecord struct {
	held           fallbackCopy
	settled        bool
	published      bool
	invalidSubject bool
	failed         bool
	delay          time.Duration
}

func (o *Outbox) publishFallbackCopies(ctx context.Context, hold fence) (full, failed, natsLost bool) {
	deps, instance := o.deps, o.instance
	if ctx.Err() != nil {
		return false, false, false
	}
	if o.pastDeadline(hold) {
		return false, false, false
	}
	copies, err := claimFallbackCopies(ctx, deps)
	if err != nil {
		slog.Error("dispatch outbox: claim fallback copies", "error", err)
		return false, true, false
	}
	if len(copies) == 0 {
		return false, false, false
	}
	full = len(copies) == batchSize
	var records []fallbackRecord
	defer func() {
		record, cancel := context.WithTimeout(context.WithoutCancel(ctx), recordTimeout)
		defer cancel()
		switch recorded, err := recordFallbackCopies(record, deps, instance, records); {
		case err != nil:
			slog.Error("dispatch outbox: record fallback copies", "error", err)
		case !recorded:
			slog.Warn("dispatch outbox: the publisher hold is no longer this process's, so the fallback pass was not recorded and the rows it claimed are left to the hold's next pass",
				"copies", len(records))
		}
	}()
	release := func(held fallbackCopy, delay time.Duration) {
		records = append(records, fallbackRecord{held: held, delay: delay})
	}
	fail := func(held fallbackCopy) {
		if ctx.Err() != nil {
			release(held, 0)
			return
		}
		failedAttempt(held.attempts+1, "fallback copy", "comment_id", held.commentID, "destination", lonecr.Diagnostic(held.destination))
		records = append(records, fallbackRecord{held: held, failed: true})
	}
	events, err := loadFallbackEvents(ctx, deps, copies)
	if err != nil {
		slog.Error("dispatch outbox: read the events of fallback copies", "error", err)
		for _, held := range copies {
			fail(held)
		}
		return full, false, false
	}
	type sentCopy struct {
		held   fallbackCopy
		out    fallbackSend
		answer <-chan error
	}
	changed := deps.Publisher.ConnectionChanged()
	sender := deps.Publisher.WindowUntil(hold.Deadline)
	handed := newKeptHandovers()
	var sent []sentCopy
	probeFailed := false
	for _, held := range copies {
		if ctx.Err() != nil {
			release(held, 0)
			continue
		}
		if sessionID, direct := strings.CutPrefix(held.destination, contracts.AgentTopicPrefix); direct && !native.ValidSubjectToken(sessionID) {
			deps.held.forget(held)
			records = append(records, fallbackRecord{held: held, settled: true, invalidSubject: true})
			continue
		}
		event, ok := events[held.eventID]
		if !ok {
			slog.Error("dispatch outbox: fallback copy names no event", "comment_id", held.commentID, "event_id", held.eventID)
			fail(held)
			continue
		}
		decision, out, err := decideFallbackCopy(ctx, deps, held, event)
		if decision != fallbackWaitsForAnEarlierEvent || err != nil {
			deps.held.forget(held)
		}
		switch {
		case err != nil:
			slog.Error("dispatch outbox: decide fallback copy", "comment_id", held.commentID, "destination", lonecr.Diagnostic(held.destination), "error", err)
			fail(held)
		case decision == fallbackPublishes:
			sent = append(sent, sentCopy{held: held, out: out, answer: out.send(ctx, deps, sender, handed)})
		case decision == fallbackSettles:
			records = append(records, fallbackRecord{held: held, settled: true})
		case decision == fallbackWithdrawn:
			records = append(records, fallbackRecord{held: held, settled: true})
			slog.Info("dispatch outbox: a fallback copy of a deleted comment is withdrawn, so nothing is sent",
				"comment_id", held.commentID, "destination", lonecr.Diagnostic(held.destination))
		case decision == fallbackWaitsForAnEarlierEvent:
			deps.held.hold(held, event.event, *out.heldBy)
			release(held, mentionPendingDelay)
		default:
			release(held, mentionPendingDelay)
		}
	}
	for _, item := range sent {
		err := awaitAnswer(ctx, item.answer)
		probeFailed = probeFailed || errors.Is(err, errHandoverProbeFailed)
		verdict := judgeSend(ctx, deps, err, item.out.forward, item.held.destination, "fallback copy",
			"comment_id", item.held.commentID, "destination", lonecr.Diagnostic(item.held.destination))
		switch verdict.outcome {
		case sendReached:
		case sendRefused:
			records = append(records, fallbackRecord{held: item.held, settled: true})
			continue
		case sendReleased:
			release(item.held, verdict.delay)
			continue
		default:
			fail(item.held)
			continue
		}
		records = append(records, fallbackRecord{held: item.held, settled: true, published: true})
	}
	return full, false, probeFailed && !(connectionReplaced(changed) && deps.Publisher.Connected())
}

type fallbackDecision int

const (
	fallbackWaits fallbackDecision = iota
	fallbackSettles
	fallbackPublishes
	fallbackWaitsForAnEarlierEvent
	fallbackWithdrawn
)

type fallbackSend struct {
	item    contracts.Envelope
	forward *roleForward
	heldBy  *model.MentionCopyHolder
}

func (s fallbackSend) send(ctx context.Context, deps Deps, sender bus.Sender, handed *keptHandovers) <-chan error {
	switch {
	case s.forward == nil:
		return sender.PublishAsync(s.item)
	case s.forward.err != nil:
		return failedAnswer(s.forward.err)
	}
	return s.forward.send(ctx, deps, sender, s.item, handed)
}

func decideFallbackCopy(
	ctx context.Context, deps Deps, held fallbackCopy, event fallbackEvent,
) (fallbackDecision, fallbackSend, error) {
	deliveries, err := mentionDeliveriesOf(ctx, deps.Store.Pool, held.commentID)
	if err != nil {
		return 0, fallbackSend{}, err
	}
	resolveUnpinnedRoleMentions(ctx, deps, deliveries)
	holds, keys := deliveries.of(held.kind)
	state := holds.state(held.key)
	if state == mentionAbandoned {
		comment := mentionComment{ctx: ctx, deps: deps, event: event.event, id: held.commentID}
		if state, err = comment.settleAbandoned(held.kind, held.key); err != nil {
			return 0, fallbackSend{}, err
		}
	}
	switch state {
	case mentionSent:
		return fallbackSettles, fallbackSend{}, nil
	case mentionResending, mentionSending:
		return fallbackWaits, fallbackSend{}, nil
	}
	if held.ofASessionsOwnTopic() && holds.liveUnnamed() {
		return fallbackWaits, fallbackSend{}, nil
	}
	item, err := envelope(event.event, event.slug, nil)
	if err != nil {
		return 0, fallbackSend{}, err
	}
	item.Topic = held.destination
	if key, ok := keys[held.key]; ok {
		item.DedupeKey = key
	}
	if err := item.Validate(); err != nil {
		return 0, fallbackSend{}, fmt.Errorf("validate envelope: %w", err)
	}
	forward := fallbackRoleForward(ctx, deps, item, held.destination)
	if forward != nil {
		forward.mentionKeys, forward.settledKeys = deliveries.fallbackKeys, deliveries.settledKeys
		if forward.keptFor == "" {
			if deliveries.liveFor(forward.holder) {
				return fallbackWaits, fallbackSend{}, nil
			}
			if key := roleFallbackKey(forward.mentionKeys, forward.settledKeys, deliveries.unpinned, forward); key != "" {
				item.DedupeKey = key
			}
		} else if deliveries.anyLive() {
			return fallbackWaits, fallbackSend{}, nil
		}
		if forward.skip != "" {
			slog.Info("dispatch outbox: a fallback copy's role destination is reached with nothing sent",
				"comment_id", held.commentID, "destination", lonecr.Diagnostic(held.destination), "reason", forward.skip)
			return fallbackSettles, fallbackSend{}, nil
		}
	}
	key := fallbackCopyKey(held.destination, forward)
	if by, err := copyHolder(ctx, deps, held.eventID, key, strings.TrimPrefix(key, contracts.AgentTopicPrefix)); err != nil {
		return 0, fallbackSend{}, err
	} else if by != nil {
		return fallbackWaitsForAnEarlierEvent, fallbackSend{heldBy: by}, nil
	}
	if withdrawn, err := fallbackCopyWithdrawn(ctx, deps, held); err != nil {
		return 0, fallbackSend{}, err
	} else if withdrawn {
		return fallbackWithdrawn, fallbackSend{}, nil
	}
	return fallbackPublishes, fallbackSend{item: item, forward: forward}, nil
}

const fallbackWithdrawnQuery = `
		select exists (select 1 from comments where id = $1 and deleted_at is not null)
	`

func fallbackCopyWithdrawn(ctx context.Context, deps Deps, held fallbackCopy) (bool, error) {
	var withdrawn bool
	if err := deps.Store.Pool.QueryRow(ctx, fallbackWithdrawnQuery, held.commentID).Scan(&withdrawn); err != nil {
		return false, fmt.Errorf("read whether comment %q is deleted: %w", held.commentID, err)
	}
	return withdrawn, nil
}

func fallbackCopyKey(subject string, forward *roleForward) string {
	return destination{subject: subject, forward: forward}.key()
}

func copyHolder(ctx context.Context, deps Deps, eventID int64, key, session string) (*model.MentionCopyHolder, error) {
	var holds func(context.Context, string) bool
	if session != key {
		holds = func(ctx context.Context, role string) bool { return copyWaitsForRole(ctx, deps, role, session) }
	}
	return copyrule.Holder(ctx, deps.Store.Pool, eventID, key, holds)
}

func copyWaitsForRole(ctx context.Context, deps Deps, role, session string) bool {
	resolution, err := resolveRole(ctx, deps, role)
	switch {
	case errors.Is(err, errNoRoleReaders):
		return false
	case err != nil:
		return true
	}
	return resolution.Holder == session
}

const fallbackClaimQuery = `
		with claimed as (
			update comment_fallback_copies set next_attempt_at = now() + $2
			where (comment_id, destination) in (
				select comment_id, destination from comment_fallback_copies
				where settled_at is null and (next_attempt_at is null or next_attempt_at <= now())
				order by created_at
				limit $1
				for update skip locked
			)
			returning comment_id, destination, event_id, session_id, target, attempt_count, next_attempt_at
		)
		select comment_id::text, destination, event_id, session_id, target, attempt_count, next_attempt_at
		from claimed
	`

func claimFallbackCopies(ctx context.Context, deps Deps) ([]fallbackCopy, error) {
	claim, cancel := context.WithTimeout(context.WithoutCancel(ctx), claimTimeout)
	defer cancel()
	rows, err := deps.Store.Pool.Query(claim, fallbackClaimQuery, batchSize, fallbackClaim)
	if err != nil {
		return nil, err
	}
	copies, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (fallbackCopy, error) {
		var held fallbackCopy
		var sessionID, target *string
		if err := row.Scan(
			&held.commentID, &held.destination, &held.eventID, &sessionID, &target, &held.attempts,
			&held.claim,
		); err != nil {
			return fallbackCopy{}, err
		}
		if target != nil {
			held.key, held.kind = *target, targetMentions
		} else if sessionID != nil {
			held.key, held.kind = *sessionID, sessionMentions
		}
		return held, nil
	})
	return copies, err
}

const fallbackEventsQuery = `
		select e.id, e.issue_key, e.artifact_id::text, coalesce(e.project_key, i.project_key, ar.project_key, ''), e.seq,
		       e.type, e.actor, e.notify, e.created_at, e.payload, coalesce(ar.slug, '')
		from events e
		left join issues i on i.key = e.issue_key
		left join artifacts ar on ar.id = e.artifact_id
		where e.id = any($1)
	`

func loadFallbackEvents(ctx context.Context, deps Deps, copies []fallbackCopy) (map[int64]fallbackEvent, error) {
	ids := make([]int64, 0, len(copies))
	for _, held := range copies {
		ids = append(ids, held.eventID)
	}
	rows, err := deps.Store.Pool.Query(ctx, fallbackEventsQuery, ids)
	if err != nil {
		return nil, err
	}
	read, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (fallbackEvent, error) {
		var item fallbackEvent
		var actor, payload []byte
		if err := row.Scan(
			&item.event.ID, &item.event.IssueKey, &item.event.ArtifactID, &item.event.Project, &item.event.Seq,
			&item.event.Type, &actor, &item.event.Notify, &item.event.CreatedAt, &payload, &item.slug,
		); err != nil {
			return fallbackEvent{}, err
		}
		if err := json.Unmarshal(actor, &item.event.Actor); err != nil {
			return fallbackEvent{}, fmt.Errorf("decode event %d actor: %w", item.event.ID, err)
		}
		if err := json.Unmarshal(payload, &item.event.Payload); err != nil {
			return fallbackEvent{}, fmt.Errorf("decode event %d payload: %w", item.event.ID, err)
		}
		return item, nil
	})
	if err != nil {
		return nil, err
	}
	events := make(map[int64]fallbackEvent, len(read))
	for _, item := range read {
		events[item.event.ID] = item
	}
	return events, nil
}

const fallbackRecordQuery = fallbackRecordWrites + fallbackRecordAnswer

const fallbackRecordWrites = `
		with hold as (
			select exists (
				select 1 from duty_holds where name = $9 and holder = $8 and expires_at > now()
			) as mine
		), outcome as (
			select * from unnest($1::uuid[], $2::text[], $3::timestamptz[], $4::bool[], $5::bool[], $6::interval[], $7::bool[])
				with ordinality as o(comment_id, destination, claim, settled, published, retry_after, counted, position)
		), recorded as (
			update comment_fallback_copies c set
				settled_at = case when o.settled then now() end,
				published = o.published,
				attempt_count = c.attempt_count + case when o.counted then 1 else 0 end,
				next_attempt_at = now() + o.retry_after
			from outcome o
			cross join hold h
			where c.comment_id = o.comment_id and c.destination = o.destination and c.settled_at is null
				and c.next_attempt_at = o.claim and h.mine
			returning case when o.position = any($10::bigint[]) then c.event_id end as warning_id
		)`

const fallbackRecordAnswer = `
		select mine, (select array_agg(warning_id) from recorded where warning_id is not null) from hold
	`

func recordFallbackCopies(ctx context.Context, deps Deps, instance uuid.UUID, records []fallbackRecord) (bool, error) {
	if len(records) == 0 {
		return true, nil
	}
	commentIDs := make([]string, 0, len(records))
	destinations := make([]string, 0, len(records))
	claims := make([]time.Time, 0, len(records))
	settled := make([]bool, 0, len(records))
	published := make([]bool, 0, len(records))
	counted := make([]bool, 0, len(records))
	retryAfter := make([]*time.Duration, 0, len(records))
	var invalidRows []int64
	for index, record := range records {
		commentIDs = append(commentIDs, record.held.commentID)
		destinations = append(destinations, record.held.destination)
		claims = append(claims, record.held.claim)
		settled = append(settled, record.settled)
		published = append(published, record.published)
		counted = append(counted, record.failed)
		if record.invalidSubject {
			invalidRows = append(invalidRows, int64(index)+1)
		}
		switch {
		case record.failed:
			retryAfter = append(retryAfter, new(retry.Delay(record.held.attempts+1)))
		case record.delay > 0:
			retryAfter = append(retryAfter, new(record.delay))
		default:
			retryAfter = append(retryAfter, nil)
		}
	}
	args := []any{commentIDs, destinations, claims, settled, published, retryAfter, counted, instance, publisherHold, invalidRows}
	reached := fallbackDelivered(records, time.Now())
	arms, stored, err := graphstore.WriteArms(len(args)+1, reached.nodes, reached.tuples, nil)
	if err != nil {
		return false, fmt.Errorf("record the fallback copies' deliveries: %w", err)
	}
	if arms != "" {
		arms = ",\n" + arms
	}
	args = append(args, stored...)
	var holds bool
	var recordedWarnings []int64
	if err := deps.Store.Pool.QueryRow(ctx, fallbackRecordWrites+arms+fallbackRecordAnswer, args...).Scan(&holds, &recordedWarnings); err != nil {
		return false, err
	}
	for _, id := range recordedWarnings {
		deps.log().Warn("dispatch outbox: invalid direct session fallback", "event_id", id)
	}
	return holds, nil
}

func fallbackDelivered(records []fallbackRecord, at time.Time) graphWrite {
	var write graphWrite
	sessions := map[string]struct{}{}
	for _, record := range records {
		if !record.published {
			continue
		}
		toKind, toID, ok := nodeOfSubject(record.held.destination)
		if !ok || !graphstore.AddressFits(record.held.commentID) || !graphstore.AddressFits(toID) {
			continue
		}
		write.tuples = append(write.tuples,
			deliveredTo(graphstore.KindComment, record.held.commentID, toKind, toID, at, record.held.eventID))
		if _, made := sessions[toID]; toKind == graphstore.KindSession && !made {
			sessions[toID] = struct{}{}
			write.nodes = append(write.nodes, graphstore.SessionNode(toID, graphWriter, at, record.held.eventID))
		}
	}
	return write
}

func (action mentionAction) same(other mentionAction) bool {
	return action.outcomes.kind == other.outcomes.kind && action.key == other.key &&
		action.destination == other.destination && action.state == other.state
}

func (d *destinations) planMention(action mentionAction) {
	for _, prior := range d.actions {
		if action.same(prior) {
			return
		}
	}
	d.actions = append(d.actions, action)
}
