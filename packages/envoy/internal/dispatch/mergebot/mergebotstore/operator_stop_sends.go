package mergebotstore

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/puddle/v2"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/retry"
	"github.com/sjawhar/envoy/internal/dispatch/sendgate"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// OperatorStopSendsChannel is notified, with no message, when a send record settles or is removed.
const OperatorStopSendsChannel = "dispatch_merge_bot_operator_stop_sends"

const (
	operatorStopSendLimit    = time.Minute
	operatorStopSendMargin   = 5 * time.Second
	operatorStopSendClose    = 10 * time.Second
	operatorStopListenerName = "dispatch-merge-bot-stop-sends"
)

var (
	operatorStopSettleRetry = retry.Backoff{Base: time.Second, Cap: time.Minute}
	operatorStopSaveRetry   = retry.Backoff{Base: 100 * time.Millisecond, Cap: 5 * time.Second}
	errRemovedAfterCommit   = errors.New("another stop removed send records of these repositories after this stop's commit")
)

type operatorStopSends struct {
	limit, margin time.Duration
	waits         func(repos []string, sends int)
	recorded      func(repo string)
	rechecked     func(pending int)
	committed     func(repos []string)
	saved         func(what string) error
}

func (s operatorStopSends) bound() (limit, margin time.Duration) {
	return min(cmp.Or(s.limit, operatorStopSendLimit), operatorStopSendLimit), cmp.Or(s.margin, operatorStopSendMargin)
}

const openOperatorStopSend = `insert into merge_bot_operator_stop_sends (id, repo, instance)
	select $1::uuid, $2, $3::uuid
	where exists (select from server_processes p where p.instance = $3::uuid)
	on conflict (id) do update set repo = excluded.repo
	returning id::text`

const deleteOperatorStopSend = `with settled as (
	delete from merge_bot_operator_stop_sends where id = $1 returning repo
) select pg_notify($2, '') from settled`

const markOperatorStopSendUnanswered = `with settled as (
	update merge_bot_operator_stop_sends set unanswered = true where id = $1 returning repo
) select pg_notify($2, '') from settled`

// SendUnlessStopped records a send before reading the operator's stop. It calls send with a bounded
// context only when the stop allows it, and answers the stop it read last and the result of the
// call. The context carries a check (sendgate) that reads the stop again right before each attempt
// to send: a stop that stands then refuses the attempt, and SendUnlessStopped answers that stop. A
// send whose check never allowed an attempt sent nothing, so its record goes whatever send answers;
// each writer that send calls must run the check before each attempt. A send that answers success,
// a *mergebot.MergeRefusal (GitHub's refusal) or a *mergebot.MergeNotSent (the call never reached
// GitHub) has ended, so its record goes also after its bound. It records and sends nothing where
// the store has no server process, or where the process registry does not hold the store's
// process.
func (s *Store) SendUnlessStopped(ctx context.Context, repo string, send func(context.Context) error) (mergebot.OperatorStop, error) {
	limit, _ := s.sends.bound()
	bounded, cancel := s.clock.WithTimeout(ctx, limit)
	defer cancel()
	instance := s.processInstance()
	if instance == "" {
		return mergebot.OperatorStop{}, fmt.Errorf("record a send to %s: the store has no server process, so a stop could not tell whether the send returned", repo)
	}
	id := uuid.NewString()
	err := s.saveAgain(bounded, "record a merge bot send", func(ctx context.Context) error {
		attempt, finish := s.clock.WithTimeout(ctx, operatorStopSendClose)
		defer finish()
		var recorded string
		return s.pool.QueryRow(attempt, openOperatorStopSend, id, repo, instance).Scan(&recorded)
	})
	if err != nil {
		s.settleSend(ctx, repo, id, false)
		if errors.Is(err, pgx.ErrNoRows) {
			return mergebot.OperatorStop{}, fmt.Errorf("record a send to %s: the server process %s is not in the process registry, so a stop could not tell whether the send returned", repo, instance)
		}
		return mergebot.OperatorStop{}, fmt.Errorf("record a send to %s before reading its operator's stop: %w", repo, err)
	}
	unanswered := true
	defer func() { s.settleSend(ctx, repo, id, unanswered) }()
	if s.sends.recorded != nil {
		s.sends.recorded(repo)
	}
	stop, err := s.OperatorStop(bounded, repo)
	if err != nil {
		unanswered = false
		return mergebot.OperatorStop{}, fmt.Errorf("read the operator's stop of %s: %w", repo, err)
	}
	if stop.Stopped {
		unanswered = false
		return stop, nil
	}
	if err := bounded.Err(); err != nil {
		unanswered = false
		return stop, err
	}
	var mu sync.Mutex
	latest, attempted := stop, false
	err = send(sendgate.With(bounded, func(ctx context.Context) error {
		read, err := s.OperatorStop(ctx, repo)
		if err != nil {
			return fmt.Errorf("read the operator's stop of %s right before the send: %w", repo, err)
		}
		mu.Lock()
		defer mu.Unlock()
		if !read.Stopped {
			attempted = true
			return nil
		}
		latest = read
		return fmt.Errorf("an operator stopped the merge bot's landings in %s", repo)
	}))
	mu.Lock()
	stop = latest
	began := attempted
	mu.Unlock()
	var refused *sendgate.Refused
	var answered *mergebot.MergeRefusal
	var unsent *mergebot.MergeNotSent
	if !began || err == nil || errors.As(err, &refused) || errors.As(err, &answered) || errors.As(err, &unsent) ||
		bounded.Err() == nil && !errors.Is(err, context.Canceled) &&
			!errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, mergebot.ErrSendUnanswered) {
		unanswered = false
	}
	return stop, err
}

func (s *Store) saveAgain(ctx context.Context, what string, save func(context.Context) error) error {
	var wait time.Duration
	for {
		err := save(ctx)
		if err == nil && s.sends.saved != nil {
			err = s.sends.saved(what)
		}
		if err == nil || !failedSave(err) || ctx.Err() != nil {
			return err
		}
		wait = operatorStopSaveRetry.Next(wait)
		slog.Warn("dispatch: "+what+": trying again", "wait", wait, "error", err)
		if s.clock.Sleep(ctx, wait) != nil {
			return err
		}
	}
}

func failedSave(err error) bool {
	if errors.Is(err, puddle.ErrClosedPool) {
		return false
	}
	var database *pgconn.PgError
	if errors.As(err, &database) {
		if len(database.Code) != 5 {
			return false
		}
		switch database.Code[:2] {
		case "08", "40", "53", "57", "58":
			return true
		}
		switch database.Code {
		case "55P03", "25P03", store.TransactionTimeout:
			return true
		}
		return false
	}
	var connect *pgconn.ConnectError
	var network net.Error
	return errors.As(err, &connect) || errors.As(err, &network) || pgconn.SafeToRetry(err) || pgconn.Timeout(err) ||
		errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF)
}

func (s *Store) settleSend(ctx context.Context, repo, id string, unanswered bool) {
	life := s.life
	if life == nil {
		life = ctx
	}
	var wait time.Duration
	for {
		settling, finish := s.clock.WithTimeout(context.WithoutCancel(ctx), operatorStopSendClose)
		var err error
		if unanswered {
			_, err = s.pool.Exec(settling, markOperatorStopSendUnanswered, id, OperatorStopSendsChannel)
		} else {
			_, err = s.pool.Exec(settling, deleteOperatorStopSend, id, OperatorStopSendsChannel)
		}
		finish()
		if err == nil {
			return
		}
		if !failedSave(err) {
			slog.Warn("dispatch: settle a merge bot send record: stopped trying, since another try would fail the same way; the record stays for a stop to report",
				"repo", repo, "id", id, "error", err)
			return
		}
		if life.Err() != nil {
			slog.Warn("dispatch: settle a merge bot send record: stopped trying, since the process stops", "repo", repo, "id", id, "error", err)
			return
		}
		wait = operatorStopSettleRetry.Next(wait)
		slog.Warn("dispatch: settle a merge bot send record: trying again", "repo", repo, "id", id, "wait", wait, "error", err)
		if s.clock.Sleep(life, wait) != nil {
			slog.Warn("dispatch: settle a merge bot send record: stopped trying, since the process stops", "repo", repo, "id", id, "error", err)
			return
		}
	}
}

const selectOperatorStopSends = `select
	coalesce(array_agg(id::text), '{}'), coalesce(array_agg(id::text) filter (where unanswered or gone), '{}'),
	count(*) filter (where unanswered), count(*) filter (where gone), count(*) filter (where not unanswered and not gone)
	from (select s.id, s.unanswered, not s.unanswered and not exists (
		select from server_processes p where p.instance = s.instance
	) as gone from merge_bot_operator_stop_sends s `

const readOperatorStopSends = selectOperatorStopSends + `where s.repo = any($1)) sends`
const rereadOperatorStopSends = selectOperatorStopSends + `where s.id = any($1::uuid[])) sends`

const discardedOperatorStopSends = `select coalesce(sum(discarded_sends), 0)::bigint from merge_bot_operator_stop_fences where repo = any($1)`

const earlierMergeBotBuilds = `select count(*), coalesce((
	select sum(discarded_sends)::bigint from merge_bot_operator_stop_fences where repo = any($2)
), 0) from server_processes p where not exists (
	select from server_process_merge_bot_stop_protocols s where s.instance = p.instance and s.stop_protocol >= $1
)`

const discardOperatorStopSends = `with discarded as (
	delete from merge_bot_operator_stop_sends s where s.id = any($1::uuid[]) and
		(s.unanswered or not exists (select from server_processes p where p.instance = s.instance))
	returning s.repo, s.unanswered
), counted as (
	select repo, count(*) filter (where unanswered) as unanswered, count(*) filter (where not unanswered) as gone
	from discarded group by repo
), marked as (
	update merge_bot_operator_stop_fences f set discarded_sends = f.discarded_sends + 1
	from counted c where f.repo = c.repo returning f.repo
), reported as (
	update merge_bot_operator_stops s set removed_unanswered = s.removed_unanswered + c.unanswered,
		removed_gone = s.removed_gone + c.gone, removed_at = clock_timestamp()
	from counted c where s.repo = c.repo
		and s.last_change = (select max(l.last_change) from merge_bot_operator_stops l where l.repo = c.repo)
) select pg_notify($2, '') from marked`

type operatorStopSendRead struct {
	ids, terminal             []string
	unanswered, gone, pending int
}

func (s *Store) readStopSends(ctx context.Context, query string, args ...any) (operatorStopSendRead, error) {
	var sends operatorStopSendRead
	err := s.pool.QueryRow(ctx, query, args...).Scan(&sends.ids, &sends.terminal, &sends.unanswered, &sends.gone, &sends.pending)
	return sends, err
}

func (s *Store) confirmOperatorStops(ctx context.Context, committedAt time.Time, discarded int64, outcome *OperatorStopsUnconfirmed) {
	if s.sends.committed != nil {
		s.sends.committed(outcome.Repos)
	}
	terminal := s.waitForOperatorStopSends(ctx, committedAt, outcome)
	registry, finish := s.clock.WithTimeout(context.WithoutCancel(ctx), operatorStopSendClose)
	var earlier int
	var removals int64
	err := s.pool.QueryRow(registry, earlierMergeBotBuilds, processes.MergeBotStopProtocol, outcome.Repos).Scan(&earlier, &removals)
	finish()
	outcome.EarlierBuilds = max(outcome.EarlierBuilds, earlier)
	switch {
	case err != nil:
		outcome.Unread = true
		outcome.Err = errors.Join(outcome.Err, fmt.Errorf("read the merge bot stop protocols: %w", err))
	case removals != discarded:
		outcome.Removed = true
		outcome.Err = errors.Join(outcome.Err, errRemovedAfterCommit)
	}
	if err := ctx.Err(); err != nil && !outcome.Ended {
		outcome.Ended = true
		outcome.Err = errors.Join(outcome.Err, err)
	}
	if len(terminal) != 0 {
		cleanup, finish := s.clock.WithTimeout(context.WithoutCancel(ctx), operatorStopSendClose)
		defer finish()
		if err := s.discardOperatorStopSends(cleanup, outcome.Repos, terminal); err != nil {
			outcome.Err = errors.Join(outcome.Err, fmt.Errorf("remove reported send records: %w", err))
			slog.Warn("dispatch: remove reported merge bot send records", "repos", outcome.Repos, "ids", terminal, "error", err)
		}
	}
}

func (s *Store) discardOperatorStopSends(ctx context.Context, repos, ids []string) error {
	return s.saveAgain(ctx, "remove reported merge bot send records", func(ctx context.Context) error {
		return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
			if err := holdOperatorStopFences(ctx, tx, repos); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, discardOperatorStopSends, ids, OperatorStopSendsChannel)
			return err
		})
	})
}

func holdOperatorStopFences(ctx context.Context, tx pgx.Tx, repos []string) error {
	for _, repo := range repos {
		if _, err := store.ExecLockWaitTag(ctx, tx, holdOperatorStopFence, repo); err != nil {
			return fmt.Errorf("hold the stop fence of %s: %w", repo, err)
		}
	}
	return nil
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
		if current.pending == 0 {
			return current.terminal
		}

		_, err = listener.WaitForNotification(waiting)
		if err != nil && waiting.Err() == nil {
			s.closeStopListener(waiting, listener)
			listener, err = s.listenForStopSends(waiting)
		}
		if err == nil {
			var next operatorStopSendRead
			next, err = s.readStopSends(waiting, rereadOperatorStopSends, first.ids)
			if err == nil {
				current = next
				continue
			}
		}
		if errors.Is(waiting.Err(), context.DeadlineExceeded) && ctx.Err() == nil {
			outcome.Pending = current.pending
			outcome.Err = fmt.Errorf("wait for merge bot send records: %w", err)
			return current.terminal
		}
		if ctx.Err() == nil {
			outcome.Unread = true
		}
		outcome.Err = fmt.Errorf("wait for merge bot send records: %w", err)
		return current.terminal
	}
}

func (s *Store) listenForStopSends(ctx context.Context) (*pgx.Conn, error) {
	listener, err := s.pool.Dedicated(ctx, operatorStopListenerName)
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
