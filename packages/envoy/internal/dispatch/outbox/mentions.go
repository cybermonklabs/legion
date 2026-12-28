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
	"github.com/sjawhar/envoy/listenerwire/native"
)

const fallbackClaim = time.Minute

const unnamedForwardBound = 2 * model.DeliveryClaimLapse

var unnamedForwardBoundInterval = fmt.Sprintf("interval '%d seconds'", int64(unnamedForwardBound/time.Second))

const mentionAbandonedError = "the outbox published the comment's own copy instead; the send was abandoned"

// mentionDeliveries is what a new comment's mentions did, read from comment_deliveries when the
// event is published (loadMentionDeliveries). A mention resolved at write time names only a
// candidate: its send runs after the comment commits and can fail - the listener does not know the
// session, the receipt times out, the handler is cancelled, the session lacks the delivery mode -
// and a session whose mention failed has no copy but the outbox's.
type mentionDeliveries struct {
	sessions     mentionOutcomes
	targets      mentionOutcomes
	fallbackKeys map[string]string
	// settledKeys is keyed like sessions, and holds for each session a mention of which has
	// settled - one of its attempts sent, or every one of them failed or abandoned - the dedupe
	// key that mention's send went under (contracts.AgentSendDedupeKey of
	// model.CommentMentionIdempotencyKey), the key its host claimed when a send of the mention
	// landed and the key the session's own copy carries when none did (fallbackKeys). It is
	// written by loadMentionDeliveries, carried by a role route alone (destination.settledKeys),
	// and read where the session a role copy reaches is keyed by its own mention of this
	// comment: the forward to a live holder (roleFallbackKey) and the copy kept for a role no
	// live holder can take, which carries the whole map for whoever forwards it to the holder
	// that claims the role next (roleForward.keep, contracts.Envelope.MentionDedupeKeys).
	//
	// Only a settled mention is named. A mention still in flight, and one the comment names that
	// no attempt was recorded for, is left out: a copy carrying its key would claim that key at
	// the host, and the mention's own send, which goes under that same key, would then be
	// dropped and its mode - a steer among them - lost with it. A keep, whose copy carries the
	// whole map and whose holder is unknown, is therefore held back while an attempt of the
	// comment is still live, so that the map it stores names every mention that settled within
	// the attempt's own lease (anyLive, resolveRoleHolders). A forward is held back the same way
	// while the holder it reaches has a mention of its own in flight, so that the key chosen for
	// it here is that mention's rather than none (mentionHolds.live,
	// roleCopyWaitsForAMention).
	//
	// A session mentioned under several targets keys by a delivered mention of it, the lowest
	// such target, and by the lowest failed target only when no mention of it delivered: the key
	// of a mention that never landed is one that host never claimed, so a copy carrying it would
	// be shown beside the mention it stands for (settledMention.beats). Which of the two a
	// session's key came from is recorded beside this map, the wait a role route's forward
	// takes turning on it (deliveredMentions).
	settledKeys        map[string]string
	deliveredMentions  map[string]struct{}
	targetFallbackKeys map[string]string
	// held holds each destination of the comment a fallback row owns (comment_fallback_copies), so
	// a row on either form of a session's subject owns that session's copy (recordedSet): the
	// fallback pass publishes or settles it, and the event's own publish skips it
	// (destinations.addDestination).
	held     recordedSet
	unpinned *unpinnedRoleMentions
}

func newMentionDeliveries() mentionDeliveries {
	return mentionDeliveries{
		sessions:           mentionOutcomes{kind: sessionMentions, states: map[string]mentionState{}},
		targets:            mentionOutcomes{kind: targetMentions, states: map[string]mentionState{}},
		fallbackKeys:       map[string]string{},
		settledKeys:        map[string]string{},
		deliveredMentions:  map[string]struct{}{},
		targetFallbackKeys: map[string]string{},
		held:               recordedSet{},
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
	// mentionSent: the listener took an attempt - handed it to the running session, or queued
	// it for one that is not running, which reads it when it runs again
	// (model.DeliveryTakenStatesSQL) - so the mention delivered the comment.
	mentionSent mentionState = iota
	// mentionResending: an attempt past the lease the outbox waits a send out for
	// (model.MentionResumedSQL): the delivery sweep's to resend, or a queued send's to make, or
	// one a later attempt overtook, which its sender sends when its lane reaches it, or settles
	// superseded once a later attempt has delivered the comment.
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

// record names target's role as one an attempt of the comment in state and naming no session
// targets, in mode, counting it under the first state that role's attempts came to, the rule
// every other keying of them follows (mentionOutcomes.record). commentID, target and mode are
// the mention's own idempotency key, which every send of it goes under whichever session its
// sender pins (unpinnedRole). pastBound is that the attempt read here was created more than
// unnamedForwardBound ago, and it counts for the role however many of its attempts this read
// names: a role an attempt past that bound still owes a send on is one a role route's forward
// holds as a row rather than waiting out (holdsTheForwardAsARow). A target that is no role is
// not recorded: a session:<id> target names its session already (model.MentionSession), and
// nothing else a mention is written for resolves to one.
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

// state is the state key's copies of the comment follow: the first state the mentions bound for
// key came to (named), and, once an attempt whose role this read could name no holder for is
// past the lease the outbox waits a send out for, that attempt's state beside it, by the rule a
// key whose attempts came to several states counts under the first of them (mentionStateOf,
// mentionOutcomes.record, unpinnedRoleMentions.resendingUnnamed). So a mention of that session
// that was sent or is being resent stands - the copy the one decides was delivered by the
// mention, and the copy the other decides is the resumed send's - and a key whose own attempts
// failed, or that has none at all, reads whatever the attempt that may yet be pinned to it
// reads: live and resolved to this very session, so its copy waits; past the lease, whether the
// attempt names this session or no session at all, so its copy bound for that session's own
// topic is held as a fallback row and the pass that publishes it reads the comment's attempts
// again (destinations.leftTo, publishFallbackCopies). A role route's forward to such a session
// reads named rather than this and waits in the event's list while that attempt is within
// unnamedForwardBound, no row keeping the owner's order to a role's holder within it, and is
// held as a row of the role's own topic past it (waitsForAnUnnamedMention,
// roleCopyWaitsForAMention, holdsTheForwardAsARow). A session a mention of the comment
// delivered to reads mentionSent here and is no such key: its forward carries that mention's
// own key and waits for nothing (keyedByADeliveredMention, roleFallbackKey).
//
// An abandoned key held back this way is not settled while it waits (destinations.leftTo): the
// settle is the outbox's only once no send is coming, and an attempt that may yet be pinned to
// this very session is a send that is coming. It is settled by the pass that reads the key once
// that attempt has settled or been abandoned itself.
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

// keyedByADeliveredMention reports whether the copy of the comment a role route forwards to
// key's session carries the key of a mention of this comment that delivered to that very
// session: the settled mentions name that session, and the mention they name it by is one an
// attempt reached it with, which is what its settled key is chosen as
// (mentionDeliveries.deliveredMentions, settledMention.beats). That key is the one such a
// forward carries, a settled mention of the holder outranking every other choice
// (roleFallbackKey), and the holder's host claimed it when that send landed, so the copy is
// dropped there.
//
// It is why such a forward waits for no attempt of the comment that names no session yet: the
// wait exists to keep a copy from going out under a key no host has claimed beside a mention
// that may yet be pinned to this holder, and a copy the host drops is no such double
// (waitsForAnUnnamedMention, roleCopyWaitsForAMention). A session whose settled mentions all
// failed is not named here: a failed mention's send may never have landed, so its key may be
// one that host never claimed, and a forward carrying it waits as before.
//
// Nothing else reads it. The keep of a copy for a role nobody holds has no holder to ask it
// of, the holder's own live mention is a question of the attempt's state and not of its key
// (live), and a target's keys name no delivered mention at all (mentionDeliveries.of).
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
	// copyGoes: no mention of the comment decides this copy, so the event publishes it, under
	// the event's own key or the failed mention's (destinations.addSession).
	copyGoes copyHold = iota
	// copyLeftToTheMention: the mention delivers the comment to that session, or the fallback
	// row this left behind does, so the copy is left out of the event's list and holds none of
	// the owner's later events back (batchEvent.mentionPending, planChains).
	copyLeftToTheMention
	// copyWaitsForAnUnnamedMention: an attempt of the comment that names no session yet, and
	// whose role this read could name no holder for, may yet be pinned to this session. Nothing
	// says that mention delivers the comment here, so the copy stays in the event's list marked
	// waiting, as a role route's copy does: it makes no send this read and holds its key against
	// the owner's later events, so none of them reaches that session before it
	// (destination.waiting, planChains).
	copyWaitsForAnUnnamedMention
)

type mentionAction struct {
	outcomes    mentionOutcomes
	key         string
	destination string
	state       mentionState
}

func (d *destinations) leftTo(holds mentionHolds, key, destination string, unnamed bool) copyHold {
	if d.mentions.held.has(destination) {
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
		if d.delivered.has(destination) {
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

// ofASessionsOwnTopic reports whether the row's destination is the own topic of the session its
// key names, recorded on that session's agent subject or on Dispatch's form of its copy
// (recordedKey), which every copy the batch held back for a session is: its route's, its
// claimant's, a thread author's, a follower's (destinations.leftTo, destinations.addSession). A
// row keyed by a session whose destination is a role topic is not one of them - that is a role
// route a mention of the session the route resolved to suppressed, or a forward held past the
// bound it waited an unnamed mention out for, and what either waits for is asked of the holder it
// reaches (suppressesCurrentRoute, holdsTheForwardAsARow, roleCopyWaitsForAMention).
func (c fallbackCopy) ofASessionsOwnTopic() bool {
	return c.kind == sessionMentions && recordedKey(c.destination) == contracts.LegacyAgentSubject(c.key)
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
		failedAttempt(held.attempts+1, "fallback copy", "comment_id", held.commentID, "destination", held.destination)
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
			slog.Error("dispatch outbox: decide fallback copy", "comment_id", held.commentID, "destination", held.destination, "error", err)
			fail(held)
		case decision == fallbackPublishes:
			sent = append(sent, sentCopy{held: held, out: out, answer: out.send(ctx, deps, sender, handed)})
		case decision == fallbackSettles:
			records = append(records, fallbackRecord{held: held, settled: true})
		case decision == fallbackWithdrawn:
			records = append(records, fallbackRecord{held: held, settled: true})
			slog.Info("dispatch outbox: a fallback copy of a deleted comment is withdrawn, so nothing is sent",
				"comment_id", held.commentID, "destination", held.destination)
		case decision == fallbackWaitsForAnEarlierEvent:
			// An earlier event of the comment's owner still owes a send the row's session may
			// take: the row waits for it as for a mention still being sent, counted and, past
			// model.MentionCopyHeldWarnAfter, reported once (heldCopies.hold).
			deps.held.hold(held, event.event, *out.heldBy)
			release(held, mentionPendingDelay)
		default:
			release(held, mentionPendingDelay)
		}
	}
	for _, item := range sent {
		err := awaitAnswer(ctx, item.answer)
		probeFailed = probeFailed || errors.Is(err, errHandoverProbeFailed)
		verdict := judgeSend(ctx, deps, err, item.out.forward, "fallback copy",
			"comment_id", item.held.commentID, "destination", item.held.destination)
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
	// fallbackWaitsForAnEarlierEvent: the copy would be published, but an earlier event of the
	// comment's owner still owes a send the copy's session may take (copyHolder, which the send's
	// heldBy names); the row waits for a later pass.
	fallbackWaitsForAnEarlierEvent
	// fallbackWithdrawn: the copy would be published, but the author has deleted the comment
	// (fallbackCopyWithdrawn); the row is settled with nothing sent.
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

// decideFallbackCopy decides one claimed row by its key's attempts (publishFallbackCopies), and
// returns, when the copy is to be published, the send to make: the envelope, under the dedupe
// key of the failed mention its key names (mentionDeliveries.fallbackKeys for a row keyed by a
// session, targetFallbackKeys for one keyed by a target), and the role forward that carries it
// to a role destination's holder. A role no live holder can take is published like any other
// destination: its forward keeps the copy on the role's kept lane for the role's next holder
// (forwardOf, keptOrSkipped).
// Only a resolution that reaches the destination with nothing to send at all - the holder is the
// event's own actor, or the role token is one no claim can ever name - settles the row as a sent
// mention does, with nothing published.
//
// A role destination's forward is given the comment's mentions by session, which this read holds
// already, as a batch gives them to the role route of its own event (resolveRoleHolders): the
// settled ones, which a keep stores on the copy it keeps, and the failed ones, which say what a
// session with no settled mention is owed. The copy a live holder is forwarded is keyed by that
// holder's own settled mention in place of the row's key, by the rule the event's own role route
// follows (roleFallbackKey), so a mentioned session that holds the role although the row's key
// names another - a second session this comment mentions, whose own mention landed - is shown
// the comment once rather than again under a key its host never claimed. A keep stays under the
// row's own key, the id every writer of that role's kept lane holds the copy under
// (bus.KeptMsgID), and carries the map instead.
//
// A row bound for the own topic of the session its key names waits while an attempt of the
// comment that names no session yet, and whose role this read could name no holder for, is
// live (fallbackCopy.ofASessionsOwnTopic, mentionHolds.liveUnnamed). Nothing says which session
// such an attempt is on its way to, and its sender can pin it to this very one - the session
// that claims the issue, whose copy such a row often is, among them - while the copy this pass
// publishes carries the event's own key or its key's own failed mention and never that
// mention's, so the two would stand beside each other at that host. The key's own state says
// nothing of it: a session no attempt of the comment names reads mentionFailed, which is what
// the row's key reads as soon as the lapsed attempt that made the row has settled. The wait is
// that attempt's own lease and no longer: past it the attempt reads mentionResending, which is
// every key's state and which this pass waits on already (unpinnedRoleMentions.resendingUnnamed,
// mentionHolds.state), and then it settles and the row is decided by what it settled to. A row
// held for a session the comment's own thread names waits the same way, the row saying no more
// of its destination than the session it is bound for: it is read by this sweep and not by the
// comment's response, so the p99 that narrows the batch's own hold to the sessions the owner's
// work names reaches it nowhere (destinations.addWorkingSession, resolveUnpinnedRoleMentions).
// What doubles still is a session this read named as a role's holder and the sender pinned
// another mention to, the residual resolveUnpinnedRoleMentions holds.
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
	item.Topic = recordedKey(held.destination)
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
				"comment_id", held.commentID, "destination", held.destination, "reason", forward.skip)
			return fallbackSettles, fallbackSend{}, nil
		}
	}
	if by, err := fallbackCopyHolder(ctx, deps, held, forward); err != nil {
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

func fallbackCopyHolder(ctx context.Context, deps Deps, held fallbackCopy, forward *roleForward) (*model.MentionCopyHolder, error) {
	key := fallbackCopyKey(held.destination, forward)
	return copyHolder(ctx, deps, held.eventID, key, strings.TrimPrefix(key, contracts.AgentTopicPrefix))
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
