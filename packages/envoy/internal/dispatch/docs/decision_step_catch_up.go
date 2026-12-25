package docs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// kept for one release: catch-up
const caughtUpAsk = `case when e.type like 'ask.follower_%' then e.payload->>'ask_id' else e.payload->>'id' end`

// kept for one release: catch-up
const caughtUpTypes = `('ask.answered', 'ask.resolved', 'ask.opened', 'ask.follower_added', 'ask.follower_removed')`

// kept for one release: catch-up
const caughtUpColumns = `e.id, e.type, e.payload, e.actor, e.created_at`

// kept for one release: catch-up
const caughtUpRead = `
	select ` + caughtUpColumns + `, coalesce(` + caughtUpAsk + `, '') as ask,
	       coalesce(e.issue_key, ''), coalesce(e.artifact_id::text, ''),
	       coalesce((select i.last_seq from issues i where i.key = e.issue_key),
	                (select d.last_seq from artifacts d where d.id = e.artifact_id), 0)
	from events e
	where e.id > $1
	  and e.type in ` + caughtUpTypes + `
	  and e.id <> all($2::bigint[])
	  and (select 1 from graph_tuples t
	       where t.from_kind = 'ask' and t.from_id = ` + caughtUpAsk + ` and t.source_event = e.id
	       limit 1) is null
	order by ask, e.id`

// kept for one release: catch-up
func caughtUpSince(owner string) string {
	return `
	select ` + caughtUpColumns + `, $3::text, coalesce(e.issue_key, ''), coalesce(e.artifact_id::text, ''), e.seq
	from events e
	where ` + owner + ` and e.seq > $2
	  and case when e.type in ` + caughtUpTypes + ` then ` + caughtUpAsk + ` end = $3
	  and (select 1 from graph_tuples t
	       where t.from_kind = 'ask' and t.from_id = $3 and t.source_event = e.id
	       limit 1) is null
	order by e.seq`
}

// kept for one release: catch-up
var (
	caughtUpSinceOnIssue    = caughtUpSince(`e.issue_key = $1`)
	caughtUpSinceOnDocument = caughtUpSince(`e.artifact_id = $1::uuid`)
)

// kept for one release: catch-up
func scanCaughtUpEvent(row pgx.CollectableRow) (caughtUpEvent, error) {
	var event caughtUpEvent
	var actor []byte
	if err := row.Scan(&event.id, &event.eventType, &event.payload, &actor, &event.at, &event.ask,
		&event.issue, &event.document, &event.ownerSeq); err != nil {
		return event, err
	}
	if err := json.Unmarshal(actor, &event.actor); err != nil {
		return event, fmt.Errorf("read the actor of event %d: %w", event.id, err)
	}
	return event, nil
}

// kept for one release: catch-up
const askNodeMigration = 20261125163550

// kept for one release: catch-up
const catchUpWindowOpens = `
	select coalesce((
		select e.id from events e
		where e.created_at < (
			select a.announced_at from server_build_announcements a
			where a.announced_at < (select m.applied_at from schema_migrations m where m.version = $1)
			order by a.seq desc limit 1)
		order by e.id desc limit 1), 0)`

// kept for one release: catch-up
func (s *DecisionStep) catchUp(ctx context.Context) (bool, error) {
	floor, newest, err := s.writerFloor(ctx)
	if err != nil {
		return false, fmt.Errorf("read which events the catch-up reads final: %w", err)
	}
	if newest < s.caughtUpThrough || newest < s.windowOpens {
		s.caughtUpThrough, s.caughtUpAbove, s.windowRead = 0, nil, false
	}
	if !s.windowRead {
		if err := s.database.Pool.QueryRow(ctx, catchUpWindowOpens, askNodeMigration).Scan(&s.windowOpens); err != nil {
			return false, fmt.Errorf("read where the catch-up's window opens: %w", err)
		}
		s.windowRead = true
	}
	read := s.caughtUpAbove
	if read == nil {
		read = []int64{}
	}
	rows, err := s.database.Pool.Query(ctx, caughtUpRead, max(s.windowOpens, s.caughtUpThrough), read)
	if err != nil {
		return false, fmt.Errorf("read the events no tuple states: %w", err)
	}
	unstated, err := pgx.CollectRows(rows, scanCaughtUpEvent)
	if err != nil {
		return false, fmt.Errorf("read the events no tuple states: %w", err)
	}
	failed := false
	var readUnderLocks []caughtUpEvent
	for first := 0; first < len(unstated); {
		last := first + 1
		for last < len(unstated) && unstated[last].ask == unstated[first].ask {
			last++
		}
		askID := unstated[first].ask
		applied, later, err := s.catchUpAsk(ctx, askID, unstated[first:last])
		first = last
		if err != nil {
			failed = true
			s.log().Error("dispatch: decisions step could not catch up an ask; the next tick tries again",
				"ask", askID, "error", err)
			continue
		}
		readUnderLocks = append(readUnderLocks, later...)
		if applied > 0 {
			s.log().Info("dispatch: decisions step caught up the events another build wrote", "ask", askID, "events", applied)
		}
	}
	if !failed {
		s.keepCaughtUp(floor, append(unstated, readUnderLocks...))
	}
	return failed, nil
}

// kept for one release: catch-up
func (s *DecisionStep) keepCaughtUp(floor int64, read []caughtUpEvent) {
	through := max(s.caughtUpThrough, floor)
	above := s.caughtUpAbove[:0]
	for _, id := range s.caughtUpAbove {
		if id > through {
			above = append(above, id)
		}
	}
	for _, event := range read {
		if event.id > through {
			above = append(above, event.id)
		}
	}
	s.caughtUpThrough, s.caughtUpAbove = through, above
}

// kept for one release: catch-up
type caughtUpEvent struct {
	id              int64
	eventType       string
	payload         []byte
	actor           model.Actor
	at              time.Time
	ask             string
	issue, document string
	ownerSeq        int64
}

// kept for one release: catch-up
func (s *DecisionStep) catchUpAsk(ctx context.Context, askID string, unstated []caughtUpEvent) (int, []caughtUpEvent, error) {
	if askID == "" {
		return 0, nil, nil
	}
	var issue, document string
	err := s.database.Pool.QueryRow(ctx, `
		select coalesce(issue_key, ''), coalesce(artifact_id::text, '') from asks where id = $1::uuid
	`, askID).Scan(&issue, &document)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, nil, nil
	}
	if err != nil {
		return 0, nil, fmt.Errorf("read the owner of ask %s: %w", askID, err)
	}
	tx, err := s.database.Pool.Begin(ctx)
	if err != nil {
		return 0, nil, err
	}
	defer tx.Rollback(ctx)
	owners := events.OwnerRows{}
	owners.Add(issue, document)
	if err := events.LockOwnerRows(ctx, tx, owners); err != nil {
		return 0, nil, err
	}
	var marked bool
	var heldIssue, heldDocument string
	err = tx.QueryRow(ctx, `
		select node_kind is not null, coalesce(issue_key, ''), coalesce(artifact_id::text, '')
		from asks where id = $1::uuid for no key update
	`, askID).Scan(&marked, &heldIssue, &heldDocument)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && !marked) {
		return 0, nil, nil
	}
	if err != nil {
		return 0, nil, fmt.Errorf("lock ask %s: %w", askID, err)
	}
	if heldIssue != issue || heldDocument != document {
		return 0, nil, fmt.Errorf("ask %s moved to another owner while its catch-up took the owner's row", askID)
	}
	var later []caughtUpEvent
	if read := unstated[0]; read.issue != "" || read.document != "" {
		since, owner := caughtUpSinceOnIssue, read.issue
		if read.issue == "" {
			since, owner = caughtUpSinceOnDocument, read.document
		}
		rows, err := tx.Query(ctx, since, owner, read.ownerSeq, askID)
		if err != nil {
			return 0, nil, fmt.Errorf("read the events of ask %s appended since the pass read it: %w", askID, err)
		}
		if later, err = pgx.CollectRows(rows, scanCaughtUpEvent); err != nil {
			return 0, nil, fmt.Errorf("read the events of ask %s appended since the pass read it: %w", askID, err)
		}
		unstated = append(slices.Clip(unstated), later...)
	}
	plan, err := catchUpPlan(askID, unstated)
	if err != nil {
		return 0, nil, err
	}
	if err := store.EnableGraphTransaction(tx, graphstore.WriterOf(DecisionStepActor)); err != nil {
		return 0, nil, err
	}
	if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		for _, node := range plan {
			b.RegisterGraphNode(node.Kind, node.ID)
		}
		b.Queue("open the catch-up of ask "+askID+" with every node its events write", `select 1`)
		return nil
	}); err != nil {
		return 0, nil, fmt.Errorf("open the catch-up of ask %s: %w", askID, err)
	}
	applied := 0
	for _, event := range unstated {
		done, err := applyCaughtUpEvent(ctx, tx, askID, event)
		if err != nil {
			return 0, nil, fmt.Errorf("apply event %d (%s): %w", event.id, event.eventType, err)
		}
		if done {
			applied++
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, nil, fmt.Errorf("commit the catch-up of ask %s: %w", askID, err)
	}
	return applied, later, nil
}

// catchUpPlan is every node the events of askID may write once catchUpAsk applies them: the ask's
// node, which every fact goes out of, the session of each follower event the store can key
// (asks.CatchUpFollower), and the person of each answer event's answer (asks.AnswererOf), the one
// node asks.Settle writes beside the ask's (asks' answerFacts).
// kept for one release: catch-up
func catchUpPlan(askID string, events []caughtUpEvent) ([]store.GraphNode, error) {
	plan := []store.GraphNode{{Kind: graphstore.KindAsk, ID: askID}}
	for _, event := range events {
		if event.eventType == "ask.follower_added" || event.eventType == "ask.follower_removed" {
			var payload model.AskFollowerEventPayload
			if err := json.Unmarshal(event.payload, &payload); err != nil {
				return nil, fmt.Errorf("plan event %d (%s): %w", event.id, event.eventType, err)
			}
			if graphstore.AddressFits(payload.SessionID) {
				plan = append(plan, store.GraphNode{Kind: graphstore.KindSession, ID: payload.SessionID})
			}
			continue
		}
		var recorded model.Ask
		if err := json.Unmarshal(event.payload, &recorded); err != nil {
			return nil, fmt.Errorf("plan event %d (%s): %w", event.id, event.eventType, err)
		}
		if recorded.Answer != nil {
			if login := asks.AnswererOf(*recorded.Answer); login != "" {
				plan = append(plan, store.GraphNode{Kind: graphstore.KindPerson, ID: login})
			}
		}
	}
	return plan, nil
}

// kept for one release: catch-up
func applyCaughtUpEvent(ctx context.Context, tx pgx.Tx, askID string, event caughtUpEvent) (bool, error) {
	if event.eventType == "ask.follower_added" || event.eventType == "ask.follower_removed" {
		var payload model.AskFollowerEventPayload
		if err := json.Unmarshal(event.payload, &payload); err != nil {
			return false, err
		}
		newest, err := newestSource(ctx, tx, `t.kind = $2 and t.to_kind = $3 and t.to_id = $4`,
			askID, graphstore.TupleFollowedBy, graphstore.KindSession, payload.SessionID)
		if err != nil || event.id < newest {
			return false, err
		}
		return asks.CatchUpFollower(ctx, tx, askID, payload.SessionID, event.eventType == "ask.follower_added", event.actor, event.at, event.id)
	}
	var recorded model.Ask
	if err := json.Unmarshal(event.payload, &recorded); err != nil {
		return false, err
	}
	switch recorded.State {
	case asks.StateOpen, asks.StateAnswered, asks.StateResolved:
	default:
		return false, fmt.Errorf("the event records the answer state %q", recorded.State)
	}
	newest, err := newestSource(ctx, tx, `t.kind = $2 and t.to_kind = $3`, askID, graphstore.TupleAnswerState, graphstore.KindValue)
	if err != nil || event.id < newest {
		return false, err
	}
	change := asks.Recorded(recorded.State, recorded.Answer, recorded.Resolution)
	change.Who, change.At, change.Event = event.actor, event.at, event.id
	if _, err := asks.Settle(ctx, tx, askID, change); err != nil {
		return false, err
	}
	return true, nil
}

// kept for one release: catch-up
func newestSource(ctx context.Context, tx pgx.Tx, narrow string, askID string, args ...any) (int64, error) {
	var newest int64
	if err := tx.QueryRow(ctx, `
		select coalesce((select t.source_event from graph_tuples t
		                 where t.from_kind = 'ask' and t.from_id = $1 and `+narrow+`
		                 order by t.seq desc limit 1), 0)
	`, append([]any{askID}, args...)...).Scan(&newest); err != nil {
		return 0, fmt.Errorf("read the newest tuple of ask %s: %w", askID, err)
	}
	return newest, nil
}
