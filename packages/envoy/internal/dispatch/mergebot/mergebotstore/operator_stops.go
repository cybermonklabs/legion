package mergebotstore

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const operatorStopState = `select s.cleared_at is null, case when s.cleared_at is null then s.reason else s.cleared_reason end,
	case when s.cleared_at is null then s.stopped_by else s.cleared_by end, coalesce(s.cleared_at, s.stopped_at)
	from merge_bot_operator_stops s where s.repo = $1 order by s.last_change desc limit 1`

const (
	claimOperatorStopFence = `insert into merge_bot_operator_stop_fences (repo) values ($1) on conflict (repo) do nothing`
	holdOperatorStopFence  = `select from merge_bot_operator_stop_fences where repo = $1 for update`
	readOperatorStopFence  = `select changes from merge_bot_operator_stop_fences where repo = $1`
	countOperatorStopFence = `update merge_bot_operator_stop_fences set changes = $2 where repo = $1`
	openOperatorStopSend   = `insert into merge_bot_operator_stop_sends (repo) values ($1) returning id::text`
	closeOperatorStopSends = `delete from merge_bot_operator_stop_sends where id = any($1::uuid[])`
	readOperatorStopSends  = `select id::text from merge_bot_operator_stop_sends where repo = any($1)`
	countOperatorStopSends = `select count(*) from merge_bot_operator_stop_sends where id = any($1::uuid[])`
)

const (
	operatorStopSendLimit  = time.Minute
	operatorStopSendMargin = 5 * time.Second
	operatorStopSendPoll   = 100 * time.Millisecond
	operatorStopSendClose  = 10 * time.Second
)

type operatorStopSends struct {
	limit, margin time.Duration
	waits         func(repos []string, sends int)
	recorded      func(repo string)
}

func (s operatorStopSends) bound() (limit, margin time.Duration) {
	return cmp.Or(s.limit, operatorStopSendLimit), cmp.Or(s.margin, operatorStopSendMargin)
}

// OperatorStopsUnconfirmed is the error of SetOperatorStops where its changes committed, but its ctx
// ended before no send that the merge bot began before them could begin anything more. Stops and
// Changed are what SetOperatorStops answers where it succeeds; Repos are the repositories whose stop
// stands.
type OperatorStopsUnconfirmed struct {
	Stops   []mergebot.OperatorStop
	Changed []bool
	Repos   []string
	Err     error
}

func (e *OperatorStopsUnconfirmed) Error() string {
	return fmt.Sprintf("the stop of %s stands, but a send that the merge bot began before it may still begin: %v", strings.Join(e.Repos, ", "), e.Err)
}

func (e *OperatorStopsUnconfirmed) Unwrap() error { return e.Err }

// OperatorStopChange is one repository's change of its stop: Stopped true stops its landings and
// false resumes them, for Reason.
type OperatorStopChange struct {
	Repo    string
	Stopped bool
	Reason  string
}

// OperatorStop answers repo's stop as it stands: stopped or not, and the reason, the operator and
// the time of the change that made it so; By and At are zero where nobody ever stopped repo
// (mergebot.LandStore).
func (s *Store) OperatorStop(ctx context.Context, repo string) (mergebot.OperatorStop, error) {
	return readOperatorStop(ctx, s.pool.QueryRow, repo)
}

// SetOperatorStop makes the one change of SetOperatorStops, and answers whether it changed the
// stop that stood.
func (s *Store) SetOperatorStop(ctx context.Context, repo string, by model.Actor, reason string, stopped bool) (mergebot.OperatorStop, bool, error) {
	stops, changed, err := s.SetOperatorStops(ctx, by, []OperatorStopChange{{Repo: repo, Stopped: stopped, Reason: reason}})
	if err != nil {
		return mergebot.OperatorStop{}, false, err
	}
	return stops[0], changed[0], nil
}

// SetOperatorStops makes each change as the operator by, all in one transaction, and takes the
// repositories' fences in the order of their names. It answers each repository's stop as the changes
// left it, and whether each change changed it, in the order of changes: a change that asks for the
// state that stands changes, counts and records nothing. Where a stop stands after the changes, it
// answers only once no send that the merge bot began in the repository before the commit can begin
// anything more: after the commit it reads the sends that SendUnlessStopped recorded there, and waits
// until each of them is deleted, or until a minute and a margin have passed on its own clock since that
// read, and then deletes those that are left. No clock of the database's ends the wait. Where ctx ends
// first, the changes stand all the same, and the error is an *OperatorStopsUnconfirmed.
func (s *Store) SetOperatorStops(ctx context.Context, by model.Actor, changes []OperatorStopChange) ([]mergebot.OperatorStop, []bool, error) {
	actor, err := json.Marshal(by.Recorded())
	if err != nil {
		return nil, nil, fmt.Errorf("encode the operator of the stop: %w", err)
	}
	order := make([]int, len(changes))
	for at := range order {
		order[at] = at
	}
	slices.SortStableFunc(order, func(a, b int) int { return cmp.Compare(changes[a].Repo, changes[b].Repo) })
	stops, changed := make([]mergebot.OperatorStop, len(changes)), make([]bool, len(changes))
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		counts := make(map[string]int64, len(changes))
		for _, at := range order {
			repo := changes[at].Repo
			if _, held := counts[repo]; held {
				continue
			}
			count, err := lockOperatorStopFence(ctx, tx, repo)
			if err != nil {
				return err
			}
			counts[repo] = count
		}
		for _, at := range order {
			change := changes[at]
			write := `update merge_bot_operator_stops set cleared_by = $2, cleared_at = clock_timestamp(), cleared_reason = $3, last_change = $4
				where repo = $1 and cleared_at is null`
			if change.Stopped {
				write = `insert into merge_bot_operator_stops (repo, stopped_by, reason, stopped_at, last_change)
					values ($1, $2, $3, clock_timestamp(), $4) on conflict (repo) where cleared_at is null do nothing`
			}
			next := counts[change.Repo] + 1
			tag, err := tx.Exec(ctx, write, change.Repo, actor, change.Reason, next)
			if err != nil {
				return fmt.Errorf("change the stop of %s: %w", change.Repo, err)
			}
			if changed[at] = tag.RowsAffected() == 1; !changed[at] {
				continue
			}
			if _, err := tx.Exec(ctx, countOperatorStopFence, change.Repo, next); err != nil {
				return fmt.Errorf("count the change of the stop of %s: %w", change.Repo, err)
			}
			counts[change.Repo] = next
		}
		for _, at := range order {
			stop, err := readOperatorStop(ctx, tx.QueryRow, changes[at].Repo)
			if err != nil {
				return fmt.Errorf("read the stop of %s as the changes left it: %w", changes[at].Repo, err)
			}
			stops[at] = stop
		}
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	var stopped []string
	for _, at := range order {
		if stops[at].Stopped {
			stopped = append(stopped, changes[at].Repo)
		}
	}
	stopped = slices.Compact(stopped)
	if err := s.waitOutOperatorStopSends(ctx, stopped); err != nil {
		return nil, nil, &OperatorStopsUnconfirmed{Stops: stops, Changed: changed, Repos: stopped, Err: err}
	}
	return stops, changed, nil
}

// SendUnlessStopped runs send unless an operator's stop of repo stands, and answers the stop that it
// read (mergebot.LandStore). It records the send in merge_bot_operator_stop_sends before it reads the
// stop, and deletes the record once send has returned. SetOperatorStops commits a stop before it reads
// the records, so either the read here sees the stop, or the change sees the record and waits for it.
// send runs on ctx bounded, from before the record, to a minute at most, so a sender that never
// deletes its record can begin nothing more a minute after any read of the record. The error is
// send's where send ran, and the store's where it did not.
func (s *Store) SendUnlessStopped(ctx context.Context, repo string, send func(context.Context) error) (mergebot.OperatorStop, error) {
	limit, _ := s.sends.bound()
	if deadline, ok := ctx.Deadline(); ok {
		limit = min(limit, time.Until(deadline))
	}
	if limit <= 0 {
		return mergebot.OperatorStop{}, fmt.Errorf("record a send to %s: %w", repo, context.DeadlineExceeded)
	}
	bounded, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	var id string
	if err := s.pool.QueryRow(bounded, openOperatorStopSend, repo).Scan(&id); err != nil {
		return mergebot.OperatorStop{}, fmt.Errorf("record a send to %s before reading its operator's stop: %w", repo, err)
	}
	defer s.closeOperatorStopSends(ctx, []string{id})
	if s.sends.recorded != nil {
		s.sends.recorded(repo)
	}
	stop, err := s.OperatorStop(bounded, repo)
	if err != nil {
		return mergebot.OperatorStop{}, fmt.Errorf("read the operator's stop of %s: %w", repo, err)
	}
	if stop.Stopped {
		return stop, nil
	}
	return stop, send(bounded)
}

func (s *Store) closeOperatorStopSends(ctx context.Context, ids []string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), operatorStopSendClose)
	defer cancel()
	_, _ = s.pool.Exec(ctx, closeOperatorStopSends, ids)
}

func (s *Store) waitOutOperatorStopSends(ctx context.Context, repos []string) error {
	if len(repos) == 0 {
		return nil
	}
	limit, margin := s.sends.bound()
	end := time.Now().Add(limit + margin)
	poll := time.NewTicker(operatorStopSendPoll)
	defer poll.Stop()
	var ids []string
	read := false
	for {
		if !read {
			found, err := s.operatorStopSendsOf(ctx, repos)
			if err == nil {
				read, ids, end = true, found, time.Now().Add(limit+margin)
				if len(ids) == 0 {
					return nil
				}
				if s.sends.waits != nil {
					s.sends.waits(repos, len(ids))
				}
			}
		} else {
			var left int
			if err := s.pool.QueryRow(ctx, countOperatorStopSends, ids).Scan(&left); err == nil && left == 0 {
				return nil
			}
		}
		if !time.Now().Before(end) {
			if read {
				s.closeOperatorStopSends(ctx, ids)
			}
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-poll.C:
		}
	}
}

func (s *Store) operatorStopSendsOf(ctx context.Context, repos []string) ([]string, error) {
	rows, err := s.pool.Query(ctx, readOperatorStopSends, repos)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

func lockOperatorStopFence(ctx context.Context, tx pgx.Tx, repo string) (int64, error) {
	if _, err := store.ExecLockWaitTag(ctx, tx, claimOperatorStopFence, repo); err != nil {
		return 0, fmt.Errorf("claim the stop fence of %s: %w", repo, err)
	}
	tag, err := store.ExecLockWaitTag(ctx, tx, holdOperatorStopFence, repo)
	if err != nil {
		return 0, fmt.Errorf("hold the stop fence of %s: %w", repo, err)
	}
	if tag.RowsAffected() != 1 {
		return 0, fmt.Errorf("the stop fence of %s holds no row", repo)
	}
	var count int64
	if err := tx.QueryRow(ctx, readOperatorStopFence, repo).Scan(&count); err != nil {
		return 0, fmt.Errorf("read how many changes the stop fence of %s counts: %w", repo, err)
	}
	return count, nil
}

// OperatorStops answers the stop of each of repos as it stands, in the order of repos.
func (s *Store) OperatorStops(ctx context.Context, repos []string) ([]mergebot.OperatorStop, error) {
	stops := make([]mergebot.OperatorStop, 0, len(repos))
	for _, repo := range repos {
		stop, err := s.OperatorStop(ctx, repo)
		if err != nil {
			return nil, err
		}
		stops = append(stops, stop)
	}
	return stops, nil
}

// OperatorStopRecord is one stop as merge_bot_operator_stops keeps it: who stopped the landings of
// Repo, when and why, and, once it is cleared, who cleared it, when and why.
type OperatorStopRecord struct {
	ID            string
	Repo          string
	StoppedBy     model.Actor
	Reason        string
	StoppedAt     time.Time
	ClearedBy     *model.Actor
	ClearedAt     *time.Time
	ClearedReason *string
}

// OperatorStopPlace is the place of a record in the order of OperatorStopRecords: a page after it
// starts with the next older record.
type OperatorStopPlace struct {
	StoppedAt time.Time
	ID        string
}

// OperatorStopRecords answers at most limit records of repo's stops, or of every repository's where
// repo is empty, newest stop first and by id among stops of one time, starting after the place
// after where it is not nil; limit 0 reads no record. It also answers how many records match repo
// in all, from the snapshot that it reads the records from.
func (s *Store) OperatorStopRecords(ctx context.Context, repo string, after *OperatorStopPlace, limit int) ([]OperatorStopRecord, int, error) {
	var records []OperatorStopRecord
	var total int
	err := pgx.BeginTxFunc(ctx, s.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `select count(*) from merge_bot_operator_stops where $1 = '' or repo = $1`, repo).Scan(&total); err != nil {
			return err
		}
		if limit == 0 {
			return nil
		}
		var at *time.Time
		var id *string
		if after != nil {
			at, id = &after.StoppedAt, &after.ID
		}
		rows, err := tx.Query(ctx, `select id::text, repo, stopped_by, reason, stopped_at, cleared_by, cleared_at, cleared_reason
			from merge_bot_operator_stops
			where ($1 = '' or repo = $1) and ($2::timestamptz is null or (stopped_at, id) < ($2, $3::uuid))
			order by stopped_at desc, id desc limit $4`, repo, at, id, limit)
		if err != nil {
			return err
		}
		records, err = pgx.CollectRows(rows, scanOperatorStopRecord)
		return err
	})
	if err != nil {
		return nil, 0, err
	}
	return records, total, nil
}

func scanOperatorStopRecord(row pgx.CollectableRow) (OperatorStopRecord, error) {
	var record OperatorStopRecord
	var stoppedBy, clearedBy []byte
	if err := row.Scan(&record.ID, &record.Repo, &stoppedBy, &record.Reason, &record.StoppedAt, &clearedBy,
		&record.ClearedAt, &record.ClearedReason); err != nil {
		return OperatorStopRecord{}, err
	}
	if err := json.Unmarshal(stoppedBy, &record.StoppedBy); err != nil {
		return OperatorStopRecord{}, fmt.Errorf("decode the operator of stop %s: %w", record.ID, err)
	}
	if clearedBy != nil {
		record.ClearedBy = new(model.Actor)
		if err := json.Unmarshal(clearedBy, record.ClearedBy); err != nil {
			return OperatorStopRecord{}, fmt.Errorf("decode the operator who cleared stop %s: %w", record.ID, err)
		}
	}
	return record, nil
}

func readOperatorStop(ctx context.Context, queryRow func(context.Context, string, ...any) pgx.Row, repo string) (mergebot.OperatorStop, error) {
	stop := mergebot.OperatorStop{Repo: repo}
	var by []byte
	err := queryRow(ctx, operatorStopState, repo).Scan(&stop.Stopped, &stop.Reason, &by, &stop.At)
	if errors.Is(err, pgx.ErrNoRows) {
		return stop, nil
	}
	if err != nil {
		return mergebot.OperatorStop{}, err
	}
	if err := json.Unmarshal(by, &stop.By); err != nil {
		return mergebot.OperatorStop{}, fmt.Errorf("decode the operator of the stop of %s: %w", repo, err)
	}
	return stop, nil
}
