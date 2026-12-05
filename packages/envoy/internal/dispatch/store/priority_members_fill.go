package store

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock"
)

// ErrPriorityMembersProgressGone is the progress row 20261203101734 creates for the
// priority_members fill not being there to read: the row absent from the table, or the table
// absent from the database. Every read of that row below wraps Postgres's own error in this
// sentinel so the boot loop (api.RunPriorityMembersFill) stops for good rather than retrying
// forever.
var ErrPriorityMembersProgressGone = errors.New("the priority_members fill has no progress row to read")

// ErrPriorityMembersFieldsProgressGone is ErrPriorityMembersProgressGone for the progress row
// 20261205102002 creates for the fill of the fields priority_members stores
// (FillPriorityMembersFields), which api.RunPriorityMembersFieldsFill stops on for good.
var ErrPriorityMembersFieldsProgressGone = errors.New("the priority_members fields fill has no progress row to read")

// PriorityMembersBatch is how many issues one transaction of FillPriorityMembers recomputes.
// Each batch takes the advisory transaction lock every writer of priority_members takes, exclusive,
// reads the cursor row for update, recomputes priority_members for at most this many issues in key
// order, and advances the cursor.
// At 500 issues per batch, production's ~17,646 issues finish in ~36 short transactions, each
// holding the advisory lock for milliseconds so concurrent writers wait at most one batch.
// FillPriorityMembersFields takes batches of the same size.
const PriorityMembersBatch = 500

// priorityMembersBatchSize is the batch size both fills use. It is a variable only so a test can
// force multi-batch passes over a small fixture without seeding thousands of issues.
var priorityMembersBatchSize = PriorityMembersBatch

// priorityMembersProgressEvery is how often a running fill logs where it has got to. It is a
// variable only so a test can observe progress lines without seeding a large deployment.
var priorityMembersProgressEvery = 30 * time.Second

// priorityMembersXidPoll is how often a fill checks whether every transaction older than its
// progress row's migration has ended before running its first batch.
const priorityMembersXidPoll = 50 * time.Millisecond

const (
	priorityMembersFillBeganLine    = "dispatch: the priority_members fill began"
	priorityMembersFillWaitingLine  = "dispatch: the priority_members fill is waiting for transactions older than the migration"
	priorityMembersFillFillingLine  = "dispatch: the priority_members fill is filling"
	priorityMembersFillFinishedLine = "dispatch: the priority_members fill finished"
	priorityMembersFillNothingLine  = "dispatch: the priority_members fill has nothing to do: every issue stored before this release has its membership"

	priorityMembersFieldsFillBeganLine    = "dispatch: the priority_members fields fill began"
	priorityMembersFieldsFillWaitingLine  = "dispatch: the priority_members fields fill is waiting for transactions older than the migration"
	priorityMembersFieldsFillFillingLine  = "dispatch: the priority_members fields fill is filling"
	priorityMembersFieldsFillFinishedLine = "dispatch: the priority_members fields fill finished"
	priorityMembersFieldsFillNothingLine  = "dispatch: the priority_members fields fill has nothing to do: every row stored before this release has its issue's fields"
)

// lockPriorityMembersQuery takes the one transaction-scoped advisory lock every writer of
// priority_members takes, exclusive, as every recompute takes it, so a batch runs after every
// writer that held the lock before it and beside none (cmd/dispatch/README.md, "Database
// migrations", says which writer takes it in which mode). Migration 20261203101732's
// priority_members_lock spells the key.
const lockPriorityMembersQuery = `select public.priority_members_lock()`

// fillPriorityMembersNextKeysQuery reads the next keyset page of issues above the cursor.
const fillPriorityMembersNextKeysQuery = `
	select key
	from issues
	where key > $1
	order by key
	limit $2`

// priorityMembersPass is one of the two boot fills of priority_members, each recording its place
// in a progress row of its own and running its batch statement over every issue in key order:
//
//   - the fill of the membership (priority_members_fill, 20261203101734), which writes the rows of
//     every issue and relation stored before the membership's triggers existed, through
//     priority_members_recompute, the table's one writer of rows: each batch recomputes its
//     issues' own rows (no descendants), which leaves each issue's membership as the walk holds it
//     and each row with its issue's values;
//   - the fill of the fields (priority_members_fields_fill, 20261205102002), which writes the seven
//     issue values 20261205102000 stores on each row into the rows stored before the recompute
//     wrote them and before 20261205102001's triggers kept them, updating each row of its issues
//     in place where it holds other values, and inserting none. Its last batch, the one that finds
//     no issue left and records the pass done, deletes every row whose issue is gone: the rows of
//     an issue deleted before 20261205102001 created the trigger that deletes a deleted issue's
//     rows, which hold null values the update above never writes, since it writes rows from their
//     issue. The read over the stored values counts priority_members with no join to issues
//     (api/priority_queries.go, priorityStoredFieldTerms), so once the pass is done it would count
//     such a row under no status, where the walk counts nothing of an issue that is gone.
//
// table is the progress table, gone the sentinel a missing row answers, name what an error calls
// the fill, migration what the wait's error calls its migration, batch the statement each batch
// runs over its keys ($1), batchDoes what a batch's error says it did, last the statement the last
// batch runs before it records the pass done (none where empty), lastDoes what its error says it
// did, and the lines what it logs.
type priorityMembersPass struct {
	table, name, migration                     string
	gone                                       error
	batch, batchDoes                           string
	last, lastDoes                             string
	began, waiting, filling, finished, nothing string
}

var (
	priorityMembersFill = priorityMembersPass{
		table: "priority_members_fill", name: "priority_members fill", migration: "priority_members migration",
		gone:  ErrPriorityMembersProgressGone,
		batch: `select public.priority_members_recompute($1::text[], null, false)`, batchDoes: "recompute priority_members",
		began: priorityMembersFillBeganLine, waiting: priorityMembersFillWaitingLine, filling: priorityMembersFillFillingLine,
		finished: priorityMembersFillFinishedLine, nothing: priorityMembersFillNothingLine,
	}
	priorityMembersFieldsFill = priorityMembersPass{
		table: "priority_members_fields_fill", name: "priority_members fields fill", migration: "priority_members fields migration",
		gone: ErrPriorityMembersFieldsProgressGone,
		batch: `
			update priority_members m
			set project_key = i.project_key, status = i.status, closed_at = i.closed_at, claimed = i.claimed_by is not null,
			    last_seq = i.last_seq, last_event_at = i.last_event_at, last_event_at_seq = i.last_event_at_seq
			from issues i
			where m.issue_key = any($1::text[]) and i.key = m.issue_key
				and (m.project_key, m.status, m.closed_at, m.claimed, m.last_seq, m.last_event_at, m.last_event_at_seq)
				    is distinct from (i.project_key, i.status, i.closed_at, i.claimed_by is not null, i.last_seq, i.last_event_at, i.last_event_at_seq)`,
		batchDoes: "write the issue values onto priority_members",
		last: `
			delete from priority_members m
			where not exists (select from issues i where i.key = m.issue_key)`,
		lastDoes: "delete the rows of priority_members whose issue is gone",
		began:    priorityMembersFieldsFillBeganLine, waiting: priorityMembersFieldsFillWaitingLine, filling: priorityMembersFieldsFillFillingLine,
		finished: priorityMembersFieldsFillFinishedLine, nothing: priorityMembersFieldsFillNothingLine,
	}
)

// PriorityMembersFillDone answers whether the priority_members boot fill has recorded itself
// finished. It reads the table's one row and takes no lock.
func (s *Store) PriorityMembersFillDone(ctx context.Context) (bool, error) {
	return s.priorityMembersPassDone(ctx, priorityMembersFill)
}

// PriorityMembersFieldsFillDone answers whether the boot fill of the fields priority_members
// stores (FillPriorityMembersFields) has recorded itself finished. It reads the table's one row
// and takes no lock.
func (s *Store) PriorityMembersFieldsFillDone(ctx context.Context) (bool, error) {
	return s.priorityMembersPassDone(ctx, priorityMembersFieldsFill)
}

func (s *Store) priorityMembersPassDone(ctx context.Context, pass priorityMembersPass) (bool, error) {
	var done bool
	if err := s.Pool.QueryRow(ctx, "select done from "+pass.table).Scan(&done); err != nil {
		return false, fmt.Errorf("read whether the %s is finished: %w", pass.name, progressRowGone(pass.gone, err))
	}
	return done, nil
}

// FillPriorityMembers populates priority_members for every issue stored before migrations
// 20261203101732 and 20261203101733 installed their triggers, and answers how many issues its own
// batches processed.
//
// Why it takes no lease: each batch is a short transaction on the shared pool that acquires
// lockPriorityMembersQuery first and then locks priority_members_fill for update. Two processes
// booting together therefore serialize batch by batch, share the remaining cursor range without
// repeating work, and stop as soon as done reads true.
//
// Before its first batch, it waits until pg_snapshot_xmin(pg_current_snapshot()) is past
// priority_members_fill.migration_xid (recorded by 20261203101734, strictly after both trigger
// migrations committed), so every transaction that could have written a source row without firing
// the triggers has already ended and its rows are visible to the fill.
func (s *Store) FillPriorityMembers(ctx context.Context) (int64, error) {
	return s.fillPriorityMembersPass(ctx, priorityMembersFill)
}

// FillPriorityMembersFields writes into priority_members the seven issue values 20261205102000
// stores on each row (the project, the status, the close, whether the issue is claimed, its
// last_seq and its newest-event pair) for every row stored before that migration's recompute wrote
// them and 20261205102001's triggers kept them, by updating every issue's rows in place where they
// hold other values than the issue's, and answers how many issues its own batches processed. It
// takes no lease, for FillPriorityMembers' reason, and records its place in
// priority_members_fields_fill (20261205102002), whose migration_xid it waits past before its
// first batch, as FillPriorityMembers waits past its own: a recompute that ran the function before
// 20261205102000, and an update of a value that fired no trigger, have then ended and their rows
// are visible to it.
func (s *Store) FillPriorityMembersFields(ctx context.Context) (int64, error) {
	return s.fillPriorityMembersPass(ctx, priorityMembersFieldsFill)
}

func (s *Store) fillPriorityMembersPass(ctx context.Context, pass priorityMembersPass) (int64, error) {
	fromKey, alreadyDone, err := s.waitForPriorityMembersMigrationXid(ctx, pass)
	if err != nil {
		return 0, err
	}
	if alreadyDone {
		slog.Info(pass.nothing)
		return 0, nil
	}

	started := time.Now()
	batchSize := priorityMembersBatchSize
	slog.Info(pass.began, "from_key", fromKey, "batch", batchSize)
	var processed, batches int64
	said := started
	for {
		rows, finished, err := s.fillPriorityMembersBatch(ctx, pass, batchSize)
		if err != nil {
			return processed, err
		}
		processed += rows
		batches++
		if finished {
			slog.Info(pass.finished,
				"issues", processed, "batches", batches, "duration", time.Since(started))
			return processed, nil
		}
		if now := time.Now(); now.Sub(said) >= priorityMembersProgressEvery {
			said = now
			slog.Info(pass.filling,
				"issues", processed, "batches", batches, "elapsed", now.Sub(started))
		}
	}
}

// waitForPriorityMembersMigrationXid waits until every transaction with an xid at or below the
// pass's progress row's migration_xid has ended (pg_snapshot_xmin(pg_current_snapshot()) >
// migration_xid), or until another process records done = true. It answers the cursor its last
// read of the row found, which is where the first batch starts unless another process's batch
// moves it first.
func (s *Store) waitForPriorityMembersMigrationXid(ctx context.Context, pass priorityMembersPass) (cursor string, alreadyDone bool, err error) {
	loggedWait := false
	for {
		var past, done bool
		if err := s.Pool.QueryRow(ctx, `
			select cursor, pg_snapshot_xmin(pg_current_snapshot()) > migration_xid, done
			from `+pass.table).Scan(&cursor, &past, &done); err != nil {
			return "", false, fmt.Errorf("check whether transactions older than the %s have ended: %w",
				pass.migration, progressRowGone(pass.gone, err))
		}
		if done {
			return cursor, true, nil
		}
		if past {
			return cursor, false, nil
		}
		if !loggedWait {
			loggedWait = true
			slog.Info(pass.waiting)
		}
		if err := clock.Real().Sleep(ctx, priorityMembersXidPoll); err != nil {
			return "", false, err
		}
	}
}

// fillPriorityMembersBatch runs one batch of the pass in a short transaction on the shared pool
// and commits it, answering how many issues it recomputed and whether the pass is finished. It
// takes lockPriorityMembersQuery first and then locks the pass's progress row for update, so two
// processes running the pass at once serialize cleanly and share the remaining keyset without
// deadlocking. The batch that finds no issue left runs the pass's last statement under the same
// lock, in the transaction that records the pass done, so a read that reads the pass done reads
// what that statement left.
func (s *Store) fillPriorityMembersBatch(ctx context.Context, pass priorityMembersPass, batchSize int) (int64, bool, error) {
	ctx = WithTransactionTracking(ctx)
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return 0, false, fmt.Errorf("begin a %s batch: %w", pass.name, err)
	}
	defer tx.Rollback(ctx)

	if _, err := tx.Exec(ctx, lockPriorityMembersQuery); err != nil {
		return 0, false, fmt.Errorf("take the priority_members lock: %w", err)
	}
	var cursor string
	var done bool
	if err := tx.QueryRow(ctx, `select cursor, done from `+pass.table+` for update`).Scan(&cursor, &done); err != nil {
		return 0, false, fmt.Errorf("take the %s's cursor: %w", pass.name, progressRowGone(pass.gone, err))
	}
	if done {
		if err := tx.Commit(ctx); err != nil {
			return 0, false, fmt.Errorf("commit an already-finished %s batch: %w", pass.name, err)
		}
		return 0, true, nil
	}

	rows, err := tx.Query(ctx, fillPriorityMembersNextKeysQuery, cursor, batchSize)
	if err != nil {
		return 0, false, fmt.Errorf("read the next batch of issues for priority_members: %w", err)
	}
	keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return 0, false, fmt.Errorf("read the issue keys for priority_members: %w", err)
	}

	finished := len(keys) == 0
	nextCursor := cursor
	if len(keys) > 0 {
		if _, err := tx.Exec(ctx, pass.batch, keys); err != nil {
			return 0, false, fmt.Errorf("%s for a batch of %d issues: %w", pass.batchDoes, len(keys), err)
		}
		nextCursor = keys[len(keys)-1]
	}
	if finished && pass.last != "" {
		if _, err := tx.Exec(ctx, pass.last); err != nil {
			return 0, false, fmt.Errorf("%s: %w", pass.lastDoes, err)
		}
	}
	if _, err := tx.Exec(ctx, `
		update `+pass.table+`
		set cursor = $1,
		    done = $2,
		    completed_at = case when $2 then now() end
	`, nextCursor, finished); err != nil {
		return 0, false, fmt.Errorf("advance the %s's cursor: %w", pass.name, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, false, fmt.Errorf("commit a %s batch: %w", pass.name, err)
	}
	return int64(len(keys)), finished, nil
}
