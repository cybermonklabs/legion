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
// advisory lock while its opening ran, or, where InTurn, one that BeginInTurn opened
// (WatchOwnerLocksForTest). Opener is the function that opened the transaction, as package path, a
// dot and the function's name.
type TurnSighting struct {
	Database string
	Opener   string
	What     string
	InTurn   bool
}

type turnOpening struct {
	opener string
	test   bool
}

var watchedTurns atomic.Pointer[turnWatch]

// watchedTx is a transaction whose opener the watch knows until it ends. Its connection's next
// transaction can come from elsewhere than the pool's BeginTx, which would note an opener of its own.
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
	opening, conn := new(turnOpening), tx.Conn().PgConn()
	opening.opener, opening.test = turnOpener()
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
	if opener, test := turnOpener(); !test {
		w.report(TurnSighting{Database: database, Opener: opener, InTurn: true})
	}
}

// fault reports what a transaction of the pool's does. One that the server opens by hand on a
// connection locks no owner, so such a transaction is a test's own, with no opener to name.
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
	turnFrames  = regexp.MustCompile(`^(internal/dispatch/(store|events)\.|internal/dispatch/asof\.decorator\.|internal/dispatch/duty\.BeginFenced$|poolguard\.|internal/dispatch/api\.\(\*server\)\.(begin|beginInTurn)$)`)
	turnClosure = regexp.MustCompile(`(\.func\d+|\.gowrap\d+|\.\d+|-range\d+|-fm)+$`)
)

var turnTestCode = regexp.MustCompile(`_test\.go$|test/[^/]+\.go$|/storetest/`)

// turnOpener is the function that opened the transaction, and whether it is a test's own, such as a
// helper that holds a lock for a test: a file of a test, or a package whose name ends in test or
// that is below storetest.
func turnOpener() (opener string, test bool) {
	callers := make([]uintptr, 64)
	frames := runtime.CallersFrames(callers[:runtime.Callers(2, callers)])
	for {
		frame, more := frames.Next()
		name, ours := strings.CutPrefix(frame.Function, "github.com/sjawhar/envoy/")
		name = turnClosure.ReplaceAllString(name, "")
		if test := turnTestCode.MatchString(frame.File); ours && (test || !turnFrames.MatchString(name)) {
			return name, test
		}
		if !more {
			return fmt.Sprintf("a function outside the module (%s)", frame.Function), false
		}
	}
}
