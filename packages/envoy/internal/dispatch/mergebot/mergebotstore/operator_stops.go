package mergebotstore

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const operatorStopState = `select s.cleared_at is null, case when s.cleared_at is null then s.reason else s.cleared_reason end,
	case when s.cleared_at is null then s.stopped_by else s.cleared_by end, coalesce(s.cleared_at, s.stopped_at)
	from merge_bot_operator_stops s where s.repo = $1
	order by (s.cleared_at is null) desc, coalesce(s.cleared_at, s.stopped_at) desc, s.id desc limit 1`

const (
	claimOperatorStopFence  = `insert into merge_bot_operator_stop_fences (repo) values ($1) on conflict (repo) do nothing`
	shareOperatorStopFence  = `select from merge_bot_operator_stop_fences where repo = $1 for share`
	changeOperatorStopFence = `select from merge_bot_operator_stop_fences where repo = $1 for update`
)

const operatorStopSendLimit = time.Minute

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

// SetOperatorStops makes each change as the operator by, all in one transaction, in the order of
// the repositories' names. It answers each repository's stop as it stands after the changes, and
// whether each change changed it, in the order of changes: a change that asks for the state that
// stands changes nothing and records nothing.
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
		for _, at := range order {
			if err := holdOperatorStopFence(ctx, tx, changes[at].Repo, true); err != nil {
				return err
			}
		}
		for _, at := range order {
			change := changes[at]
			write := `update merge_bot_operator_stops set cleared_by = $2, cleared_at = clock_timestamp(), cleared_reason = $3
				where repo = $1 and cleared_at is null`
			if change.Stopped {
				write = `insert into merge_bot_operator_stops (repo, stopped_by, reason, stopped_at)
					values ($1, $2, $3, clock_timestamp()) on conflict (repo) where cleared_at is null do nothing`
			}
			tag, err := tx.Exec(ctx, write, change.Repo, actor, change.Reason)
			if err != nil {
				return err
			}
			changed[at] = tag.RowsAffected() == 1
		}
		for _, at := range order {
			stop, err := readOperatorStop(ctx, tx.QueryRow, changes[at].Repo)
			if err != nil {
				return err
			}
			stops[at] = stop
		}
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	return stops, changed, nil
}

// SendUnlessStopped runs send unless an operator's stop of repo stands, and answers the stop that it
// read (mergebot.LandStore). It holds repo's stop fence shared from that read until send returns,
// and SetOperatorStops holds the fence of each repository that it changes exclusive before its
// first write, so a stop that is set while send runs commits only once send has returned. send runs
// on ctx bounded to the merge window's pass, a minute at most, and the transaction that holds the
// fence may sit idle that long while send runs. The error is send's where send ran, and the store's
// where it did not.
func (s *Store) SendUnlessStopped(ctx context.Context, repo string, send func(context.Context) error) (mergebot.OperatorStop, error) {
	limit := operatorStopSendLimit
	if deadline, ok := ctx.Deadline(); ok {
		limit = min(limit, time.Until(deadline))
	}
	var stop mergebot.OperatorStop
	var ran bool
	var sent error
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if err := holdOperatorStopFence(ctx, tx, repo, false); err != nil {
			return err
		}
		var err error
		if stop, err = readOperatorStop(ctx, tx.QueryRow, repo); err != nil || stop.Stopped {
			return err
		}
		return store.AllowIdleDuring(ctx, tx, limit, func() {
			bounded, cancel := context.WithTimeout(ctx, limit)
			defer cancel()
			ran, sent = true, send(bounded)
		})
	})
	switch {
	case ran:
		return stop, sent
	case err != nil:
		return mergebot.OperatorStop{}, fmt.Errorf("read the operator's stop of %s under its fence: %w", repo, err)
	}
	return stop, nil
}

func holdOperatorStopFence(ctx context.Context, tx pgx.Tx, repo string, change bool) error {
	if _, err := store.ExecLockWaitTag(ctx, tx, claimOperatorStopFence, repo); err != nil {
		return fmt.Errorf("claim the stop fence of %s: %w", repo, err)
	}
	hold := shareOperatorStopFence
	if change {
		hold = changeOperatorStopFence
	}
	tag, err := store.ExecLockWaitTag(ctx, tx, hold, repo)
	if err != nil {
		return fmt.Errorf("hold the stop fence of %s: %w", repo, err)
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("the stop fence of %s holds no row", repo)
	}
	return nil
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
