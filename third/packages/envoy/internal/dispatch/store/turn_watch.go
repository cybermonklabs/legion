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
)

type turnWatch struct {
	report  func(TurnSighting)
	openers sync.Map
}

// TurnSighting is a transaction that waited for an owner's lock without the owner's turn, or for an
// advisory lock while its opening ran, or, where InTurn, one that BeginInTurn opened, or, where
// Unchecked, one that committed in a step that repeats (KeepPlaceForRepeat) and not through
// CommitChecked (WatchOwnerLocksForTest). Opener is the function that opened the transaction, as
// package path, a dot and the function's name.
type TurnSighting struct {
	Database  string
	Opener    string
	What      string
	InTurn    bool
	Unchecked bool
}

type turnOpening struct {
	opener string
	test   bool
}

var watchedTurns atomic.Pointer[turnWatch]

// WatchOwnerLocksForTest reports each transaction of this process that waits for an owner's lock
// without the owner's turn (Pool.BeginInTurn), each that waits for an advisory lock while its
// opening runs, each that BeginInTurn opens, and each read-write one that a step that repeats
// (KeepPlaceForRepeat) commits without a last check (CommitChecked). The last call's report is the
// one in force.
func WatchOwnerLocksForTest(report func(TurnSighting)) {
	watchedTurns.Store(&turnWatch{report: report})
}

func watchOpened(ctx context.Context, tx pgx.Tx, options pgx.TxOptions) pgx.Tx {
	if watch := watchedTurns.Load(); watch != nil {
		return watch.opened(ctx, tx, options)
	}
	return tx
}

func unwatched(tx pgx.Tx) pgx.Tx {
	if watched, ok := tx.(*watchedTx); ok {
		return watched.Tx
	}
	return tx
}

func watchInTurn(p *Pool) {
	if watch := watchedTurns.Load(); watch != nil {
		watch.inTurn(p.pool.Config().ConnConfig.Database)
	}
}

func watchLocks(q any, owners []Owner) {
	if watch := watchedTurns.Load(); watch != nil {
		watch.locks(q, owners)
	}
}

func watchWait(q any, sql string) {
	if watch := watchedTurns.Load(); watch != nil {
		watch.waits(q, sql)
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

type watchedTx struct {
	pgx.Tx
	forget    func()
	unchecked func()
}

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

func (w *turnWatch) opened(ctx context.Context, tx pgx.Tx, options pgx.TxOptions) pgx.Tx {
	opening, conn := new(turnOpening), tx.Conn().PgConn()
	opening.opener, opening.test = turnOpener(turnFrames)
	w.openers.Store(conn, opening)
	watched := &watchedTx{Tx: tx, forget: func() { w.openers.CompareAndDelete(conn, opening) }}
	if turnRepeatOf(ctx) == nil || options.AccessMode == pgx.ReadOnly {
		return watched
	}
	if opener, test := turnOpener(stepFrames); !test {
		database := tx.Conn().Config().Database
		watched.unchecked = func() { w.report(TurnSighting{Database: database, Opener: opener, Unchecked: true}) }
	}
	return watched
}

func (w *turnWatch) locks(q any, owners []Owner) {
	turn := turnOf(q)
	for _, owner := range owners {
		if turn == nil {
			w.fault(q, "locks "+owner.LockKey()+" outside the queue")
		} else if !turn.writer.queue.holds(turn.writer.turn, turnLock{owner: owner}) {
			w.fault(q, "locks "+owner.LockKey()+", which its opening did not lock")
		}
	}
}

func (w *turnWatch) waits(q any, sql string) {
	if openingTurn(q) != nil && strings.Contains(sql, "pg_advisory") {
		w.fault(q, "waits in its opening for "+sql)
	}
}

func (w *turnWatch) inTurn(database string) {
	if opener, test := turnOpener(turnFrames); !test {
		w.report(TurnSighting{Database: database, Opener: opener, InTurn: true})
	}
}

func (w *turnWatch) fault(q any, what string) {
	on, ok := q.(interface{ Conn() *pgx.Conn })
	if !ok {
		return
	}
	known, ok := w.openers.Load(on.Conn().PgConn())
	if !ok || known.(*turnOpening).test {
		return
	}
	w.report(TurnSighting{Database: on.Conn().Config().Database, Opener: known.(*turnOpening).opener, What: what})
}

func (q *turnQueue) holds(t *turn, lock turnLock) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	return t.claims[lock] != 0
}

var (
	turnFrames  = regexp.MustCompile(`^(internal/dispatch/(store|events)\.|internal/dispatch/asof\.decorator\.|internal/dispatch/duty\.BeginFenced$|poolguard\.|internal/dispatch/api/core\.\(\*Server\)\.(Begin|BeginInTurn|beginWith)$)`)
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
