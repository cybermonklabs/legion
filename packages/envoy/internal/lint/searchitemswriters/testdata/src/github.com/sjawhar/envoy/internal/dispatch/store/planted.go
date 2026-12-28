package store

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// plantedUpdate is the control's update across lines, in capitals.
const plantedUpdate = `UPDATE  search_items
	   SET project_key = $2 WHERE id = $1`

// WritesUnderTheLock takes the lock, then calls the writer that writes for it.
func (s *Store) WritesUnderTheLock(ctx context.Context) error {
	if err := s.Tx.Exec(ctx, lockSearchItemsQuery); err != nil {
		return err
	}
	return writesForItsCaller(ctx, s.Tx)
}

// writesForItsCaller writes for its one caller, which takes the lock first: no report.
func writesForItsCaller(ctx context.Context, tx pgx.Tx) error {
	return tx.Exec(ctx, upsertSearchItemsQuery)
}

func (s *Store) WritesBeforeTheLock(ctx context.Context) {
	s.Tx.Exec(ctx, "DELETE FROM search_items WHERE kind = $1", "issue") // want `^searchitemswriters: Store\.WritesBeforeTheLock writes search_items outside the search items lock: "delete from search_items where kind = \$1"\. Every writer of search_items takes the search items lock \(store\.lockSearchItemsQuery\) in its transaction before it writes`
	s.Tx.Exec(ctx, lockSearchItemsQuery)
}

func (s *Store) WritesWithNoLock(ctx context.Context) {
	s.Tx.Exec(ctx, plantedUpdate) // want `^searchitemswriters: Store\.WritesWithNoLock writes search_items outside the search items lock: "update search_items set project_key = \$2 where id = \$1"\.`
}

// writesForAnUnlockedCaller is unexported, and its one caller takes no lock.
func writesForAnUnlockedCaller(ctx context.Context, tx pgx.Tx) {
	tx.Exec(ctx, "truncate search_items") // want `^searchitemswriters: writesForAnUnlockedCaller writes search_items outside the search items lock: "truncate search_items"\.`
}

func (s *Store) CallsTheWriterBare(ctx context.Context) {
	writesForAnUnlockedCaller(ctx, s.Tx)
}

// ExportedUnderItsCallersLock is called under the lock, but it is exported, so a caller of
// another package can call it without.
func (s *Store) ExportedUnderItsCallersLock(ctx context.Context) {
	s.Tx.Exec(ctx, "insert into public.search_items (kind, id) values ('issue', 'A-1')") // want `^searchitemswriters: Store\.ExportedUnderItsCallersLock writes search_items outside the search items lock: "insert into public\.search_items`
}

func (s *Store) CallsTheExportedWriterUnderTheLock(ctx context.Context) {
	s.Tx.Exec(ctx, lockSearchItemsQuery)
	s.ExportedUnderItsCallersLock(ctx)
}

// writesHandedAsAValue is handed to a call under the lock, never called by name.
func writesHandedAsAValue(ctx context.Context, tx pgx.Tx) error {
	return tx.Exec(ctx, "delete from search_items") // want `^searchitemswriters: writesHandedAsAValue writes search_items outside the search items lock: "delete from search_items"\.`
}

func (s *Store) HandsTheWriterUnderTheLock(ctx context.Context) {
	s.Tx.Exec(ctx, lockSearchItemsQuery)
	_ = handOn(ctx, s.Tx, writesHandedAsAValue)
}

func handOn(ctx context.Context, tx pgx.Tx, write func(context.Context, pgx.Tx) error) error {
	return write(ctx, tx)
}

func (s *Store) Copies(ctx context.Context) {
	s.Pool.CopyFrom(ctx, pgx.Identifier{"public", "search_items"}, nil, nil) // want `^searchitemswriters: Store\.Copies writes search_items outside the search items lock: "a copy into search_items"\.`
}

// writesAsAValue is a function literal a package-level declaration holds, which no call names.
var writesAsAValue = func(ctx context.Context, tx pgx.Tx) {
	tx.Exec(ctx, "update only search_items as s set id = $2 where s.id = $1") // want `^searchitemswriters: writesAsAValue writes search_items outside the search items lock: "update only search_items as s set id = \$2 where s\.id = \$1"\.`
}

// lockInItsAnswer takes the lock in its one result: its callers hold it once it answers.
func lockInItsAnswer(ctx context.Context, tx pgx.Tx) error {
	return ExecLockWait(ctx, tx, lockSearchItemsQuery)
}

func (s *Store) WritesAfterALockInAnAnswer(ctx context.Context) error {
	if err := lockInItsAnswer(ctx, s.Tx); err != nil {
		return err
	}
	return s.Tx.Exec(ctx, "delete from search_items where kind = 'ask'")
}

// lockAsAStatement takes the lock as a statement of its own: its callers hold it once it answers.
func lockAsAStatement(ctx context.Context, tx pgx.Tx) {
	ExecLockWait(ctx, tx, lockSearchItemsQuery)
}

func (s *Store) WritesAfterALockAsAStatement(ctx context.Context) {
	lockAsAStatement(ctx, s.Tx)
	s.Tx.Exec(ctx, "truncate search_items")
}

// lockNothing answers as a lock's helper does, but takes no lock.
func lockNothing(ctx context.Context, tx pgx.Tx) error {
	return tx.Exec(ctx, "select 1")
}

func (s *Store) WritesAfterAHelperThatTakesNoLock(ctx context.Context) error {
	if err := lockNothing(ctx, s.Tx); err != nil {
		return err
	}
	return s.Tx.Exec(ctx, "delete from search_items where kind = 'issue'") // want `^searchitemswriters: Store\.WritesAfterAHelperThatTakesNoLock writes search_items outside the search items lock: "delete from search_items where kind = 'issue'"\.`
}

// lockWhen takes the lock on a branch alone.
func lockWhen(ctx context.Context, tx pgx.Tx, take bool) error {
	if take {
		return ExecLockWait(ctx, tx, lockSearchItemsQuery)
	}
	return nil
}

func (s *Store) WritesAfterALockOnABranch(ctx context.Context) error {
	if err := lockWhen(ctx, s.Tx, false); err != nil {
		return err
	}
	return s.Tx.Exec(ctx, "update search_items set kind = 'ask'") // want `^searchitemswriters: Store\.WritesAfterALockOnABranch writes search_items outside the search items lock: "update search_items set kind = 'ask'"\.`
}

// lockUnlessCancelled can answer before it takes the lock.
func lockUnlessCancelled(ctx context.Context, tx pgx.Tx) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return ExecLockWait(ctx, tx, lockSearchItemsQuery)
}

func (s *Store) WritesAfterALockThatCanAnswerFirst(ctx context.Context) error {
	if err := lockUnlessCancelled(ctx, s.Tx); err != nil {
		return err
	}
	return s.Tx.Exec(ctx, "insert into search_items (kind, id) values ('ask', 'a-3')") // want `^searchitemswriters: Store\.WritesAfterALockThatCanAnswerFirst writes search_items outside the search items lock: "insert into search_items \(kind, id\) values \('ask', 'a-3'\)"\.`
}

// lockTheRowsQuery is another lock: a share lock on rows of search_items, as the BM25 fill's batch
// takes.
const lockTheRowsQuery = `select 1 from search_items s join unnest($1::text[]) k (id) on s.id = k.id for share of s`

// lockTheRows takes the other lock alone, first.
func lockTheRows(ctx context.Context, tx pgx.Tx, ids []string) error {
	if err := ExecLockWait(ctx, tx, lockTheRowsQuery, ids); err != nil {
		return err
	}
	return nil
}

func (s *Store) WritesAfterAnotherLock(ctx context.Context) error {
	if err := lockTheRows(ctx, s.Tx, []string{"a-1"}); err != nil {
		return err
	}
	return s.Tx.Exec(ctx, "delete from search_items where id = 'a-1'") // want `^searchitemswriters: Store\.WritesAfterAnotherLock writes search_items outside the search items lock: "delete from search_items where id = 'a-1'"\.`
}

// lockSpelledOut runs the lock's SQL spelled out, not the store's constant.
func lockSpelledOut(ctx context.Context, tx pgx.Tx) error {
	return ExecLockWait(ctx, tx, `select pg_advisory_xact_lock(hashtext('dispatch-search-items'), 0)`)
}

func (s *Store) WritesAfterTheLocksSQLSpelledOut(ctx context.Context) error {
	if err := lockSpelledOut(ctx, s.Tx); err != nil {
		return err
	}
	return s.Tx.Exec(ctx, "delete from search_items where id = 'a-2'") // want `^searchitemswriters: Store\.WritesAfterTheLocksSQLSpelledOut writes search_items outside the search items lock: "delete from search_items where id = 'a-2'"\.`
}

func (s *Store) WritesBeforeTheHelper(ctx context.Context) error {
	s.Tx.Exec(ctx, "delete from search_items where id = 'a-4'") // want `^searchitemswriters: Store\.WritesBeforeTheHelper writes search_items outside the search items lock: "delete from search_items where id = 'a-4'"\.`
	return lockSearchItems(ctx, s.Tx)
}
