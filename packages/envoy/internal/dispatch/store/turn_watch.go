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
	named   sync.Map
}

// TurnSighting is a transaction that waited for an owner's lock without the owner's turn, or for an
// advisory lock while its opening ran, or, where InTurn, one that BeginInTurn opened
// (WatchOwnerLocksForTest). Opener is the function that opened the transaction, as package path, a
// dot and the function's name.
type TurnSighting struct {
	Database string
	Opener   string
	What     string
	InTurn   bool
}

type turnStack struct {
	callers [64]uintptr
	depth   int
}

type turnOpener struct {
	name string
	test bool
}

var watchedTurns atomic.Pointer[turnWatch]

// WatchOwnerLocksForTest reports each transaction of this process that waits for an owner's lock
// without the owner's turn (Pool.BeginInTurn), each that waits for an advisory lock while its
// opening runs, and each that BeginInTurn opens. The last call's report is the one in force.
func WatchOwnerLocksForTest(report func(TurnSighting)) {
	watchedTurns.Store(&turnWatch{report: report})
}

func watchOpened(tx pgx.Tx) pgx.Tx {
	if watch := watchedTurns.Load(); watch != nil {
		return watch.opened(tx)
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

func (l *queuedLocks) add(owner Owner) {
	if watchedTurns.Load() != nil {
		l.owners = append(l.owners, owner)
	}
}

func (l *queuedLocks) sent(tx pgx.Tx) {
	watchLocks(tx, l.owners)
	l.owners = nil
}

type watchedTx struct {
	pgx.Tx
	forget func()
}

func (t *watchedTx) Commit(ctx context.Context) error {
	t.forget()
	return t.Tx.Commit(ctx)
}

func (t *watchedTx) Rollback(ctx context.Context) error {
	t.forget()
	return t.Tx.Rollback(ctx)
}

func (w *turnWatch) opened(tx pgx.Tx) pgx.Tx {
	opening, conn := new(turnStack), tx.Conn().PgConn()
	opening.depth = runtime.Callers(1, opening.callers[:])
	w.openers.Store(conn, opening)
	return &watchedTx{Tx: tx, forget: func() { w.openers.CompareAndDelete(conn, opening) }}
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
	var opening turnStack
	opening.depth = runtime.Callers(1, opening.callers[:])
	if opener := w.opener(opening); !opener.test {
		w.report(TurnSighting{Database: database, Opener: opener.name, InTurn: true})
	}
}

func (w *turnWatch) fault(q any, what string) {
	on, ok := q.(interface{ Conn() *pgx.Conn })
	if !ok {
		return
	}
	opening, ok := w.openers.Load(on.Conn().PgConn())
	if !ok {
		return
	}
	if opener := w.opener(*opening.(*turnStack)); !opener.test {
		w.report(TurnSighting{Database: on.Conn().Config().Database, Opener: opener.name, What: what})
	}
}

func (w *turnWatch) opener(opening turnStack) turnOpener {
	if known, ok := w.named.Load(opening); ok {
		return known.(turnOpener)
	}
	opener := opening.opener()
	w.named.Store(opening, opener)
	return opener
}

func (q *turnQueue) holds(t *turn, lock turnLock) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	return t.claims[lock] != 0
}

var (
	turnFrames  = regexp.MustCompile(`^(internal/dispatch/(store|events)\.|internal/dispatch/asof\.decorator\.|internal/dispatch/duty\.BeginFenced$|poolguard\.|internal/dispatch/api/core\.\(\*Server\)\.(Begin|BeginInTurn)$)`)
	turnClosure = regexp.MustCompile(`(\.func\d+|\.gowrap\d+|\.\d+|-range\d+|-fm)+$`)
)

var turnTestCode = regexp.MustCompile(`_test\.go$|test/[^/]+\.go$|/(storetest|apitest)/`)

func (s *turnStack) opener() turnOpener {
	frames := runtime.CallersFrames(s.callers[:s.depth])
	for {
		frame, more := frames.Next()
		name, ours := strings.CutPrefix(frame.Function, "github.com/sjawhar/envoy/")
		name = turnClosure.ReplaceAllString(name, "")
		if test := turnTestCode.MatchString(frame.File); test || ours && !turnFrames.MatchString(name) {
			return turnOpener{name: name, test: test}
		}
		if !more {
			return turnOpener{name: fmt.Sprintf("a function outside the module (%s)", frame.Function)}
		}
	}
}
