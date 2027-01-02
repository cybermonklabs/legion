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
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const operatorStopState = `select s.cleared_at is null, case when s.cleared_at is null then s.reason else s.cleared_reason end,
	case when s.cleared_at is null then s.stopped_by else s.cleared_by end, coalesce(s.cleared_at, s.stopped_at),
	s.removed_unanswered, s.removed_gone, s.removed_at
	from merge_bot_operator_stops s where s.repo = $1 order by s.last_change desc limit 1`

const (
	claimOperatorStopFence = `insert into merge_bot_operator_stop_fences (repo) values ($1) on conflict (repo) do nothing`
	holdOperatorStopFence  = `select from merge_bot_operator_stop_fences where repo = $1 for update`
	readOperatorStopFence  = `select changes from merge_bot_operator_stop_fences where repo = $1`
	countOperatorStopFence = `update merge_bot_operator_stop_fences set changes = $2 where repo = $1`
	dueStagingStep         = `update merge_bot_marks set claimed_at = '-infinity' where repo = $1 and kind = 'staging'`
)

// OperatorStopsChannel is notified when a transaction stops or resumes the merge bot.
const OperatorStopsChannel = "dispatch_merge_bot_operator_stops"

// OperatorStopsUnconfirmed reports a saved change whose stop could not be confirmed.
// Changed tells, for each change, whether it changed its stop. Repos names the repositories
// that had a stop after the change. EarlierBuilds counts the registered server processes without
// the stop protocol, the greater of the counts at the change's commit and at the stop's last read
// of the registry. Removed is true where another stop removed send records of those repositories
// after this change committed, so this stop cannot tell whether those sends returned.
type OperatorStopsUnconfirmed struct {
	Changed                                  []bool
	Repos                                    []string
	Pending, Unanswered, Gone, EarlierBuilds int
	Unread, Removed, Ended                   bool
	Err                                      error
}

func (e *OperatorStopsUnconfirmed) Error() string {
	message := fmt.Sprintf("merge bot stop unconfirmed for %v (pending=%d unanswered=%d gone=%d earlier_builds=%d unread=%t removed=%t ended=%t)",
		e.Repos, e.Pending, e.Unanswered, e.Gone, e.EarlierBuilds, e.Unread, e.Removed, e.Ended)
	if e.Err != nil {
		return message + ": " + e.Err.Error()
	}
	return message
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
// state that stands changes, counts and records nothing. A change that resumes a repository's
// landings makes the repository's next staging step due at once, in the same transaction, and the
// commit wakes the merge bot. It runs the transaction once: a transaction that fails answers its
// error, and a caller that tries again does so under its request's key, whose mark commits with the
// change, so a change whose reply was lost is not made twice. Where a stop stands after the changes,
// it checks the sends recorded at the time of its first read after the commit and the protocol of
// each registered server process, and it takes any removal of send records by another stop after
// its commit as no proof. If it cannot confirm the stop, it returns an *OperatorStopsUnconfirmed that
// tells which changes changed a stop and gives the evidence it found.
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
	var result operatorStopsChanged
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var err error
		result, err = changeOperatorStops(ctx, tx, actor, changes, order)
		return err
	})
	if err != nil {
		return nil, nil, err
	}
	committedAt := s.clock.Now()
	if len(result.stopped) != 0 {
		outcome := &OperatorStopsUnconfirmed{Changed: result.changed, Repos: result.stopped, EarlierBuilds: result.earlier}
		s.confirmOperatorStops(ctx, committedAt, result.discarded, outcome)
		if outcome.Pending != 0 || outcome.Unanswered != 0 || outcome.Gone != 0 || outcome.EarlierBuilds != 0 ||
			outcome.Unread || outcome.Removed || outcome.Ended || outcome.Err != nil {
			return nil, nil, outcome
		}
	}
	return result.stops, result.changed, nil
}

type operatorStopsChanged struct {
	stops     []mergebot.OperatorStop
	changed   []bool
	stopped   []string
	discarded int64
	earlier   int
}

func changeOperatorStops(ctx context.Context, tx pgx.Tx, actor []byte, changes []OperatorStopChange, order []int) (operatorStopsChanged, error) {
	result := operatorStopsChanged{stops: make([]mergebot.OperatorStop, len(changes)), changed: make([]bool, len(changes))}
	counts := make(map[string]int64, len(changes))
	for _, at := range order {
		repo := changes[at].Repo
		if _, held := counts[repo]; held {
			continue
		}
		count, err := lockOperatorStopFence(ctx, tx, repo)
		if err != nil {
			return result, err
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
			return result, fmt.Errorf("change the stop of %s: %w", change.Repo, err)
		}
		if result.changed[at] = tag.RowsAffected() == 1; !result.changed[at] {
			continue
		}
		if _, err := tx.Exec(ctx, countOperatorStopFence, change.Repo, next); err != nil {
			return result, fmt.Errorf("count the change of the stop of %s: %w", change.Repo, err)
		}
		counts[change.Repo] = next
	}
	for _, at := range order {
		repo := changes[at].Repo
		stop, err := readOperatorStop(ctx, tx.QueryRow, repo)
		if err != nil {
			return result, fmt.Errorf("read the stop of %s as the changes left it: %w", repo, err)
		}
		result.stops[at] = stop
		if stop.Stopped {
			result.stopped = append(result.stopped, repo)
		} else if result.changed[at] {
			if _, err := tx.Exec(ctx, dueStagingStep, repo); err != nil {
				return result, fmt.Errorf("make the next staging step of %s due: %w", repo, err)
			}
		}
	}
	result.stopped = slices.Compact(result.stopped)
	if len(result.stopped) != 0 {
		if err := tx.QueryRow(ctx, discardedOperatorStopSends, result.stopped).Scan(&result.discarded); err != nil {
			return result, fmt.Errorf("read how many send records the stop fences of %v count as removed: %w", result.stopped, err)
		}
		var removals int64
		if err := tx.QueryRow(ctx, earlierMergeBotBuilds, processes.MergeBotStopProtocol, result.stopped).Scan(&result.earlier, &removals); err != nil {
			return result, fmt.Errorf("read the merge bot stop protocols of the registered processes: %w", err)
		}
	}
	if slices.Contains(result.changed, true) {
		if _, err := tx.Exec(ctx, `select pg_notify($1, '')`, OperatorStopsChannel); err != nil {
			return result, fmt.Errorf("wake the merge bot: %w", err)
		}
	}
	return result, nil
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
// Repo, when and why, once it is cleared, who cleared it, when and why, and the send records that a
// stop's confirmation removed while it was the repository's latest change (Removed).
type OperatorStopRecord struct {
	ID            string
	Repo          string
	StoppedBy     model.Actor
	Reason        string
	StoppedAt     time.Time
	ClearedBy     *model.Actor
	ClearedAt     *time.Time
	ClearedReason *string
	Removed       mergebot.OperatorStopRemoval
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
		rows, err := tx.Query(ctx, `select id::text, repo, stopped_by, reason, stopped_at, cleared_by, cleared_at, cleared_reason,
				removed_unanswered, removed_gone, removed_at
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
	var removedAt *time.Time
	if err := row.Scan(&record.ID, &record.Repo, &stoppedBy, &record.Reason, &record.StoppedAt, &clearedBy,
		&record.ClearedAt, &record.ClearedReason, &record.Removed.Unanswered, &record.Removed.Gone, &removedAt); err != nil {
		return OperatorStopRecord{}, err
	}
	if removedAt != nil {
		record.Removed.At = *removedAt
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
	var removedAt *time.Time
	err := queryRow(ctx, operatorStopState, repo).Scan(&stop.Stopped, &stop.Reason, &by, &stop.At,
		&stop.Removed.Unanswered, &stop.Removed.Gone, &removedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return stop, nil
	}
	if err != nil {
		return mergebot.OperatorStop{}, err
	}
	if removedAt != nil {
		stop.Removed.At = *removedAt
	}
	if err := json.Unmarshal(by, &stop.By); err != nil {
		return mergebot.OperatorStop{}, fmt.Errorf("decode the operator of the stop of %s: %w", repo, err)
	}
	return stop, nil
}
