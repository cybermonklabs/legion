package mergebotstore

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
)

// OperatorStopSendsChannel is notified with the repository when a send record settles or is removed.
const OperatorStopSendsChannel = "dispatch_merge_bot_operator_stop_sends"

const (
	operatorStopSendLimit  = time.Minute
	operatorStopSendMargin = 5 * time.Second
	operatorStopSendClose  = 10 * time.Second
)

type operatorStopSends struct {
	limit, margin time.Duration
	waits         func(repos []string, sends int)
	recorded      func(repo string)
	rechecked     func(pending int)
}

func (s operatorStopSends) bound() (limit, margin time.Duration) {
	return min(cmp.Or(s.limit, operatorStopSendLimit), operatorStopSendLimit), cmp.Or(s.margin, operatorStopSendMargin)
}

const openOperatorStopSend = `insert into merge_bot_operator_stop_sends (repo, instance)
	values ($1, nullif($2, '')::uuid) returning id::text`

const deleteOperatorStopSend = `with settled as (
	delete from merge_bot_operator_stop_sends where id = $1 returning repo
) select pg_notify($2, repo) from settled`

const markOperatorStopSendUnanswered = `with settled as (
	update merge_bot_operator_stop_sends set unanswered = true where id = $1 returning repo
) select pg_notify($2, repo) from settled`

// SendUnlessStopped records a send before reading the operator's stop. It calls send with a bounded
// context only when the stop allows it, and answers the stop it read and the result of the call.
func (s *Store) SendUnlessStopped(ctx context.Context, repo string, send func(context.Context) error) (mergebot.OperatorStop, error) {
	limit, _ := s.sends.bound()
	bounded, cancel := s.clock.WithTimeout(ctx, limit)
	defer cancel()
	var id string
	if err := s.pool.QueryRow(bounded, openOperatorStopSend, repo, s.instance).Scan(&id); err != nil {
		return mergebot.OperatorStop{}, fmt.Errorf("record a send to %s before reading its operator's stop: %w", repo, err)
	}
	settle := markOperatorStopSendUnanswered
	defer func() {
		settling, finish := s.clock.WithTimeout(context.WithoutCancel(ctx), operatorStopSendClose)
		defer finish()
		if _, err := s.pool.Exec(settling, settle, id, OperatorStopSendsChannel); err != nil {
			slog.Warn("dispatch: settle a merge bot send record", "repo", repo, "id", id, "error", err)
		}
	}()
	if s.sends.recorded != nil {
		s.sends.recorded(repo)
	}
	stop, err := s.OperatorStop(bounded, repo)
	if err != nil {
		settle = deleteOperatorStopSend
		return mergebot.OperatorStop{}, fmt.Errorf("read the operator's stop of %s: %w", repo, err)
	}
	if stop.Stopped {
		settle = deleteOperatorStopSend
		return stop, nil
	}
	if err := bounded.Err(); err != nil {
		settle = deleteOperatorStopSend
		return stop, err
	}
	err = send(bounded)
	if bounded.Err() == nil && !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) &&
		!errors.Is(err, mergebot.ErrSendUnanswered) {
		settle = deleteOperatorStopSend
	}
	return stop, err
}

const selectOperatorStopSends = `select
	coalesce((select sum(discarded_sends)::bigint from merge_bot_operator_stop_fences where repo = any($1)), 0),
	coalesce(array_agg(id::text), '{}'), coalesce(array_agg(id::text) filter (where unanswered or gone), '{}'),
	count(*) filter (where unanswered), count(*) filter (where gone), count(*) filter (where not unanswered and not gone)
	from (select s.id, s.unanswered, s.instance is not null and not exists (
		select from server_processes p where p.instance = s.instance
	) as gone from merge_bot_operator_stop_sends s `

const readOperatorStopSends = selectOperatorStopSends + `where s.repo = any($1)) sends`
const rereadOperatorStopSends = selectOperatorStopSends + `where s.id = any($2::uuid[])) sends`

const earlierMergeBotBuilds = `select count(*) from server_processes p where not exists (
	select from server_process_merge_bot_stop_protocols s where s.instance = p.instance and s.stop_protocol >= $1
)`

const discardOperatorStopSends = `with discarded as (
	delete from merge_bot_operator_stop_sends s where s.id = any($1::uuid[]) and
		(s.unanswered or (s.instance is not null and not exists (select from server_processes p where p.instance = s.instance)))
	returning repo
), locked as materialized (
	select f.repo from merge_bot_operator_stop_fences f where f.repo in (select repo from discarded)
	order by f.repo for update
), marked as (
	update merge_bot_operator_stop_fences f set discarded_sends = f.discarded_sends + 1
	from locked where f.repo = locked.repo returning f.repo
) select pg_notify($2, repo) from marked`

type operatorStopSendRead struct {
	ids, terminal             []string
	discarded                 int64
	unanswered, gone, pending int
}

func (s *Store) readStopSends(ctx context.Context, query string, args ...any) (operatorStopSendRead, error) {
	var sends operatorStopSendRead
	err := s.pool.QueryRow(ctx, query, args...).Scan(&sends.discarded, &sends.ids, &sends.terminal,
		&sends.unanswered, &sends.gone, &sends.pending)
	return sends, err
}

func (s *Store) confirmOperatorStops(ctx context.Context, committedAt time.Time, outcome *OperatorStopsUnconfirmed) {
	terminal := s.waitForOperatorStopSends(ctx, committedAt, outcome)
	registry, finish := s.clock.WithTimeout(context.WithoutCancel(ctx), operatorStopSendClose)
	err := s.pool.QueryRow(registry, earlierMergeBotBuilds, processes.MergeBotStopProtocol).Scan(&outcome.EarlierBuilds)
	finish()
	if err != nil {
		outcome.Unread = true
		outcome.Err = errors.Join(outcome.Err, fmt.Errorf("read the merge bot stop protocols: %w", err))
	}
	if err := ctx.Err(); err != nil && !outcome.Ended {
		outcome.Ended = true
		outcome.Err = errors.Join(outcome.Err, err)
	}
	if len(terminal) != 0 {
		cleanup, finish := s.clock.WithTimeout(context.WithoutCancel(ctx), operatorStopSendClose)
		defer finish()
		if _, err := s.pool.Exec(cleanup, discardOperatorStopSends, terminal, OperatorStopSendsChannel); err != nil {
			outcome.Err = errors.Join(outcome.Err, fmt.Errorf("remove reported send records: %w", err))
			slog.Warn("dispatch: remove reported merge bot send records", "repos", outcome.Repos, "ids", terminal, "error", err)
		}
	}
}

func (s *Store) waitForOperatorStopSends(ctx context.Context, committedAt time.Time, outcome *OperatorStopsUnconfirmed) []string {
	limit, margin := s.sends.bound()
	bound := limit + margin
	reading, finishRead := s.clock.WithDeadline(ctx, committedAt.Add(bound))
	defer finishRead()
	listener, err := s.listenForStopSends(reading)
	if err != nil {
		outcome.Unread = true
		outcome.Err = err
		return nil
	}
	defer func() { s.closeStopListener(ctx, listener) }()
	first, err := s.readStopSends(reading, readOperatorStopSends, outcome.Repos)
	finishRead()
	if err != nil {
		outcome.Unread = true
		outcome.Err = fmt.Errorf("read merge bot send records: %w", err)
		return nil
	}
	waiting, finishWait := s.clock.WithTimeout(ctx, bound)
	defer finishWait()
	if s.sends.waits != nil {
		s.sends.waits(outcome.Repos, len(first.ids))
	}
	current := first
	for {
		if s.sends.rechecked != nil {
			s.sends.rechecked(current.pending)
		}
		outcome.Unanswered, outcome.Gone = current.unanswered, current.gone
		if current.discarded != first.discarded {
			outcome.Unread = true
			outcome.Err = errors.New("another stop removed unconfirmed send records during confirmation")
			return current.terminal
		}
		if current.pending == 0 || len(current.terminal) != 0 {
			return current.terminal
		}

		_, err = listener.WaitForNotification(waiting)
		if err != nil && waiting.Err() == nil {
			s.closeStopListener(waiting, listener)
			listener, err = s.listenForStopSends(waiting)
		}
		if err == nil {
			var next operatorStopSendRead
			next, err = s.readStopSends(waiting, rereadOperatorStopSends, outcome.Repos, first.ids)
			if err == nil {
				current = next
				continue
			}
		}
		if errors.Is(waiting.Err(), context.DeadlineExceeded) && ctx.Err() == nil {
			outcome.Pending = current.pending
		} else if ctx.Err() == nil {
			outcome.Unread = true
		}
		outcome.Err = fmt.Errorf("wait for merge bot send records: %w", err)
		return nil
	}
}

func (s *Store) listenForStopSends(ctx context.Context) (*pgx.Conn, error) {
	listener, err := s.pool.Listener(ctx)
	if err != nil {
		return nil, fmt.Errorf("open the merge bot send listener: %w", err)
	}
	if _, err := listener.Exec(ctx, `listen `+OperatorStopSendsChannel+`; listen `+processes.MembershipChannel); err != nil {
		s.closeStopListener(ctx, listener)
		return nil, fmt.Errorf("listen for merge bot sends and process membership: %w", err)
	}
	return listener, nil
}

func (s *Store) closeStopListener(ctx context.Context, listener *pgx.Conn) {
	if listener != nil {
		closing, finish := s.clock.WithTimeout(context.WithoutCancel(ctx), operatorStopSendClose)
		defer finish()
		_ = listener.Close(closing)
	}
}
