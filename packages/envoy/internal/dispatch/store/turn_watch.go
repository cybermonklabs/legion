//go:build testhooks

package store

import (
	"context"
	"fmt"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

type turnWatch struct {
	report  func(TurnSighting)
	openers sync.Map
}

// TurnSighting is a transaction that waited for an owner's lock without the owner's turn, or for an
// advisory lock or a row's lock while its opening ran, or, where InTurn, one that BeginInTurn opened,
// or, where Unchecked, one that committed in a step that repeats (KeepPlaceForRepeat) and not through
// CommitChecked (WatchOwnerLocksForTest). Opener is the function that opened the transaction, as
// package path, a dot and the function's name.
type TurnSighting struct {
	Database  string
	Opener    string
	What      string
	InTurn    bool
	Unchecked bool
}

var watchedTurns atomic.Pointer[turnWatch]

// WatchOwnerLocksForTest reports each transaction of this process that waits for an owner's lock
// without the owner's turn (Pool.BeginInTurn), each that waits for an advisory lock or a row's lock
// while its opening runs, each that BeginInTurn opens, and each read-write one that a step that
// repeats (KeepPlaceForRepeat) commits without a last check (CommitChecked). The last call's report is
// the one in force.
func WatchOwnerLocksForTest(report func(TurnSighting)) {
	watchedTurns.Store(&turnWatch{report: report})
}

type watchedTx struct {
	pgx.Tx
	watch     *turnWatch
	opener    string
	test      bool
	opening   bool
	unchecked func()
}

func watchOpened(ctx context.Context, tx pgx.Tx, options pgx.TxOptions) pgx.Tx {
	watch := watchedTurns.Load()
	if watch == nil {
		return tx
	}
	opened := &watchedTx{Tx: tx, watch: watch}
	opened.opener, opened.test = turnOpener(turnFrames)
	watch.openers.Store(tx.Conn().PgConn(), opened)
	if turnRepeatOf(ctx) == nil || options.AccessMode == pgx.ReadOnly {
		return opened
	}
	if opener, test := turnOpener(stepFrames); !test {
		database := tx.Conn().Config().Database
		opened.unchecked = func() { watch.report(TurnSighting{Database: database, Opener: opener, Unchecked: true}) }
	}
	return opened
}

func unwatched(tx pgx.Tx) pgx.Tx {
	if watched, ok := tx.(*watchedTx); ok {
		return watched.Tx
	}
	return tx
}

func (t *watchedTx) forget() { t.watch.openers.CompareAndDelete(t.Conn().PgConn(), t) }

func (t *watchedTx) Commit(ctx context.Context) error {
	t.forget()
	if t.unchecked != nil && ctx.Value(commitCheckKey{}) == nil {
		t.unchecked()
	}
	return t.Tx.Commit(ctx)
}

func (t *watchedTx) Rollback(ctx context.Context) error {
	t.forget()
	return t.Tx.Rollback(ctx)
}

func (t *watchedTx) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	t.watchRows(sql)
	return t.Tx.Exec(ctx, sql, args...)
}

func (t *watchedTx) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	t.watchRows(sql)
	return t.Tx.Query(ctx, sql, args...)
}

func (t *watchedTx) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	t.watchRows(sql)
	return t.Tx.QueryRow(ctx, sql, args...)
}

func (t *watchedTx) SendBatch(ctx context.Context, batch *pgx.Batch) pgx.BatchResults {
	for _, queued := range batch.QueuedQueries {
		t.watchRows(queued.SQL)
	}
	return t.Tx.SendBatch(ctx, batch)
}

func (t *watchedTx) watchRows(sql string) {
	if t.opening && waitsForRows(sql) {
		t.watch.fault(t, "waits in its opening for a row's lock, which store.LockRows only tries: "+strings.Join(strings.Fields(sql), " "))
	}
}

var rowLockClause = regexp.MustCompile(`(?i)\bfor\s+(no\s+key\s+)?(update|share|key\s+share)\b(\s+of\s+[\w.]+(\s*,\s*[\w.]+)*)?(\s+(nowait|skip\s+locked)\b)?`)

func waitsForRows(sql string) bool {
	for _, clause := range rowLockClause.FindAllStringSubmatch(sql, -1) {
		if clause[len(clause)-1] == "" {
			return true
		}
	}
	return false
}

func watchOpening(tx pgx.Tx, runs bool) {
	if watch := watchedTurns.Load(); watch != nil {
		if opened, ok := watch.openers.Load(tx.Conn().PgConn()); ok {
			opened.(*watchedTx).opening = runs
		}
	}
}

func watchInTurn(p *Pool) {
	watch := watchedTurns.Load()
	if watch == nil {
		return
	}
	if opener, test := turnOpener(turnFrames); !test {
		watch.report(TurnSighting{Database: p.pool.Config().ConnConfig.Database, Opener: opener, InTurn: true})
	}
}

func watchLocks(q any, owners []Owner) {
	watch := watchedTurns.Load()
	if watch == nil {
		return
	}
	turn := turnOf(q)
	for _, owner := range owners {
		if turn == nil {
			watch.fault(q, "locks "+owner.LockKey()+" outside the queue")
		} else if !turn.writer.queue.holds(turn.writer.turn, turnLock{owner: owner}) {
			watch.fault(q, "locks "+owner.LockKey()+", which its opening did not lock")
		}
	}
}

// WatchDocument reports a write in its turn that changes a document which its opening did not claim
// (ClaimDocument).
func WatchDocument(tx pgx.Tx, document string) {
	watch := watchedTurns.Load()
	turn := turnOf(tx)
	if watch != nil && turn != nil && !turn.writer.queue.claimed(turn.writer.turn, document) {
		watch.fault(tx, "changes a document, which its opening did not claim (store.ClaimDocument)")
	}
}

func (q *turnQueue) claimed(t *turn, document string) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	for lock := range t.claims {
		if lock.load == document {
			return true
		}
	}
	return false
}

func watchWaits(q any, queued []*pgx.QueuedQuery) {
	watch := watchedTurns.Load()
	if watch == nil || openingTurn(q) == nil {
		return
	}
	for _, query := range queued {
		if strings.Contains(query.SQL, "pg_advisory") {
			watch.fault(q, "waits in its opening for "+query.SQL)
		}
	}
}

type queuedLocks struct{ owners []Owner }

func (l *queuedLocks) add(owners ...Owner) {
	if watchedTurns.Load() != nil {
		l.owners = append(l.owners, owners...)
	}
}

func (l *queuedLocks) sent(tx pgx.Tx) {
	watchLocks(tx, l.owners)
	l.owners = nil
}

func (w *turnWatch) fault(q any, what string) {
	on, ok := q.(interface{ Conn() *pgx.Conn })
	if !ok {
		return
	}
	known, ok := w.openers.Load(on.Conn().PgConn())
	if !ok {
		return
	}
	if opened := known.(*watchedTx); !opened.test {
		w.report(TurnSighting{Database: on.Conn().Config().Database, Opener: opened.opener, What: what})
	}
}

func (q *turnQueue) holds(t *turn, lock turnLock) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	return t.claims[lock] != 0
}

var (
	turnFrames  = regexp.MustCompile(`^(internal/dispatch/(store|events)\.|internal/dispatch/asof\.decorator\.|internal/dispatch/duty\.BeginFenced$|poolguard\.|internal/dispatch/api/core\.\(\*Server\)\.(Begin|BeginInTurn|BeginInTurnLoading|beginWith)$|internal/dispatch/api/core\.fencedInTurn$)`)
	stepFrames  = regexp.MustCompile(turnFrames.String() + `|^internal/dispatch/duty\.`)
	turnClosure = regexp.MustCompile(`(\.func\d+|\.gowrap\d+|\.\d+|-range\d+|-fm)+$`)
)

var turnTestCode = regexp.MustCompile(`_test\.go$|test/[^/]+\.go$|/(storetest|apitest)/`)

func turnOpener(passed *regexp.Regexp) (opener string, test bool) {
	callers := make([]uintptr, 64)
	frames := runtime.CallersFrames(callers[:runtime.Callers(2, callers)])
	for {
		frame, more := frames.Next()
		name, ours := strings.CutPrefix(frame.Function, "github.com/sjawhar/envoy/")
		name = turnClosure.ReplaceAllString(name, "")
		if test := turnTestCode.MatchString(frame.File); test || ours && !passed.MatchString(name) {
			return name, test
		}
		if !more {
			return fmt.Sprintf("a function outside the module (%s)", frame.Function), false
		}
	}
}
