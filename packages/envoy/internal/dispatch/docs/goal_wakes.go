package docs

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/poolguard"
)

const GoalWakesChannel = "plan_goal_wakes"

const (
	goalWakeBatch  = 50
	goalWakeRetry  = time.Second
	goalWakeRepeat = time.Hour
)

// RunGoalWakes wakes on a changed wait, goal, or terminal target, and sleeps until the next clock deadline.
// Each pass claims its input rows and takes an issue owner lock before issuing a wake, so
// concurrent Dispatch processes do not need a separate long-lived lease connection.
func (s *Service) RunGoalWakes(ctx context.Context, wake <-chan struct{}) {
	ctx = poolguard.WithTransactionTracking(ctx)
	duty.RunWoken(ctx, duty.WokenLoop{
		Wake: wake, MinGap: goalWakeRetry, Clock: s.clock, Pass: s.goalWakePass,
	})
}

func (s *Service) goalWakePass(ctx context.Context) time.Time {
	now := s.clock.Now().UTC().Truncate(time.Microsecond)
	if err := s.sendDueGoalWakes(ctx, now); err != nil {
		if ctx.Err() != nil {
			return time.Time{}
		}
		s.log().Error("dispatch: process goal wakes", "error", err)
		return now.Add(goalWakeRetry)
	}
	var next *time.Time
	if err := s.store.Pool.QueryRow(ctx, `select case when exists (select 1 from plan_goal_wait_inputs) then $1::timestamptz
		else (select min(due_at) from plan_goal_wakes where event_id is null and due_at is not null) end`, now).Scan(&next); err != nil {
		if ctx.Err() != nil {
			return time.Time{}
		}
		s.log().Error("dispatch: read the next goal wake", "error", err)
		return now.Add(goalWakeRetry)
	}
	if next == nil {
		return time.Time{}
	}
	return *next
}

// The initial probe finds terminal targets that committed before their waiting items. A terminal
// input from before the wait may describe a finished target that reopened; probe its current state.
const scheduleTerminalGoalWakes = `
	with inputs as materialized (
		select id, kind, ref, reason, happened_at from plan_goal_wait_inputs order by id limit $1 for update skip locked
	), matches as (
		select distinct on (w.wake_id) w.wake_id,
			case when w.wait_started_at <= n.happened_at then n.reason end as reason
		from inputs n join plan_owner_items i on i.waits_on->>'kind' = n.kind and i.waits_on->>'ref' = n.ref
		join plan_goal_wakes w on w.item_id = i.item_id and w.revision = i.revision
			and w.terminal and w.event_id is null and w.reason is null
		where i.state = 'waiting' and i.archived_at is null
		order by w.wake_id, (w.wait_started_at <= n.happened_at) desc, n.id
	), queued as (
		update plan_goal_wakes w set due_at = least(w.due_at, $2), reason = m.reason
		from matches m where w.wake_id = m.wake_id and w.event_id is null and w.reason is null
		returning 1
	), consumed as (
		delete from plan_goal_wait_inputs i using inputs n where i.id = n.id
	)
	select pg_notify('plan_goal_wakes', '') from queued limit 1`

type dueGoalWake struct {
	ID, Issue string
}

func (s *Service) sendDueGoalWakes(ctx context.Context, now time.Time) error {
	if _, err := s.store.Pool.Exec(ctx, scheduleTerminalGoalWakes, goalWakeBatch, now); err != nil {
		return fmt.Errorf("schedule terminal goal wakes: %w", err)
	}
	rows, err := s.store.Pool.Query(ctx, `select wake_id::text, issue_key from plan_goal_wakes
		where event_id is null and due_at <= $1 order by due_at, wake_id limit $2`, now, goalWakeBatch)
	if err != nil {
		return fmt.Errorf("list due goal wakes: %w", err)
	}
	due, err := pgx.CollectRows(rows, pgx.RowToStructByPos[dueGoalWake])
	if err != nil {
		return fmt.Errorf("read due goal wakes: %w", err)
	}
	for _, row := range due {
		if err := s.issueGoalWake(ctx, row, now); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			s.log().Error("dispatch: issue a goal wake", "wake_id", row.ID, "issue", row.Issue, "error", err)
		}
	}
	return nil
}

func (s *Service) issueGoalWake(ctx context.Context, row dueGoalWake, now time.Time) error {
	tx, err := s.store.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := store.LockOwner(ctx, tx, store.IssueOwner(row.Issue)); err != nil {
		return err
	}
	wake := model.GoalWake{Issue: row.Issue, WakeID: row.ID}
	var terminal bool
	var holder, kind, ref string
	err = tx.QueryRow(ctx, `
		select w.goal_id::text, w.item_id::text, w.revision, w.terminal, coalesce(w.reason, ''),
		       i.holder_session, i.waits_on->>'kind', coalesce(i.waits_on->>'ref', '')
		from plan_goal_wakes w
		join plan_owner_items i on i.item_id = w.item_id and i.revision = w.revision
		join dispatch_goals g on g.goal_id = w.goal_id and g.ended_at is null
		where w.wake_id = $1 and w.issue_key = $2 and w.event_id is null and w.due_at <= $3
		  and i.state = 'waiting' and i.archived_at is null
		for update of w`, row.ID, row.Issue, now).Scan(&wake.GoalID, &wake.ItemID, &wake.Revision, &terminal, &wake.Reason, &holder, &kind, &ref)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	if err == nil && terminal && wake.Reason == "" {
		wake.Reason, err = terminalGoalWakeReason(ctx, tx, kind, ref)
		if err != nil {
			return err
		}
		if wake.Reason == "" {
			// Keep the probe parked so a later terminal input can arm it, even after an unrelated edit.
			if _, err := tx.Exec(ctx, `update plan_goal_wakes set due_at = null where wake_id = $1`, row.ID); err != nil {
				return err
			}
			return tx.Commit(ctx)
		}
	}
	if wake.Reason == "" {
		_, err := tx.Exec(ctx, `delete from plan_goal_wakes where wake_id = $1 and event_id is null and due_at <= $2`, row.ID, now)
		if err != nil {
			return err
		}
		return tx.Commit(ctx)
	}
	architect, err := store.IsLegionManaged(ctx, tx, row.Issue)
	if err != nil {
		return err
	}
	payload := wake
	if terminal {
		// Readers of the source issue's event log may not see the wait target.
		payload.Reason = ""
	}
	event, err := s.events.Append(ctx, tx, model.Event{
		IssueKey: &wake.Issue, Type: "goal.wake", Actor: model.Actor{Kind: "system", ID: "dispatch"}, Payload: payload,
	})
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `update plan_goal_wakes set event_id = $2, reason = $3,
		holder_session = $4, architect_route = $5,
		target_kind = case when terminal then $6::text end,
		target_ref = case when terminal then $7::text end
		where wake_id = $1`, row.ID, event.ID, wake.Reason, holder, architect, kind, ref); err != nil {
		return err
	}
	if !terminal {
		if _, err := tx.Exec(ctx, `insert into plan_goal_wakes (goal_id, issue_key, item_id, revision, terminal, reason, due_at)
			values ($1, $2, $3, $4, false, 'check_repeat', $5)`, wake.GoalID, wake.Issue, wake.ItemID, wake.Revision, now.Add(goalWakeRepeat)); err != nil {
			return err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	s.events.Publish(event)
	return nil
}

var terminalAskGoalWake = `select case ` + asks.NodeStateOf("a") + `
	when 'answered' then 'ask_answered' when 'resolved' then 'ask_resolved' end from asks a where a.id = $1`

func terminalGoalWakeReason(ctx context.Context, tx pgx.Tx, kind, ref string) (string, error) {
	var read pgx.Row
	switch kind {
	case "ask":
		read = tx.QueryRow(ctx, terminalAskGoalWake, ref)
	case "issue":
		read = tx.QueryRow(ctx, `select 'issue_done' where exists (select 1 from issues where key = $1 and status = 'done')`, ref)
	case "pull_request":
		repo, raw, ok := strings.Cut(ref, "#")
		number, err := strconv.ParseInt(raw, 10, 32)
		if !ok || err != nil || number < 1 {
			return "", nil
		}
		read = tx.QueryRow(ctx, `select case state when 'merged' then 'pr_merged' when 'closed' then 'pr_closed' end
			from pull_request_heads where lower(repo) = $1 and number = $2 order by repo limit 1`, repo, int32(number))
	default:
		return "", nil
	}
	var reason *string
	if err := read.Scan(&reason); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return "", nil
		}
		return "", err
	}
	if reason == nil {
		return "", nil
	}
	return *reason, nil
}
