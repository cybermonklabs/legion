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
	callers []uintptr
}

var watchedTurns atomic.Pointer[turnWatch]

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
	opening, conn := &turnOpening{callers: turnCallers()}, tx.Conn().PgConn()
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
	if opener, test := turnOpener(turnCallers()); !test {
		w.report(TurnSighting{Database: database, Opener: opener, InTurn: true})
	}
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
	if opener, test := turnOpener(known.(*turnOpening).callers); !test {
		w.report(TurnSighting{Database: on.Conn().Config().Database, Opener: opener, What: what})
	}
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

type turnFrame struct {
	function, file string
}

type judgedTurnFrame struct {
	name        string
	opens, test bool
}

var judgedTurnFrames sync.Map

func judgeTurnFrame(frame turnFrame) judgedTurnFrame {
	if known, ok := judgedTurnFrames.Load(frame); ok {
		return known.(judgedTurnFrame)
	}
	name, ours := strings.CutPrefix(frame.function, "github.com/sjawhar/envoy/")
	name = turnClosure.ReplaceAllString(name, "")
	test := turnTestCode.MatchString(frame.file)
	judged := judgedTurnFrame{name: name, opens: test || ours && !turnFrames.MatchString(name), test: test}
	judgedTurnFrames.Store(frame, judged)
	return judged
}

func turnCallers() []uintptr {
	callers := make([]uintptr, 64)
	return callers[:runtime.Callers(2, callers)]
}

func turnOpener(callers []uintptr) (opener string, test bool) {
	frames := runtime.CallersFrames(callers)
	for {
		frame, more := frames.Next()
		if judged := judgeTurnFrame(turnFrame{function: frame.Function, file: frame.File}); judged.opens {
			return judged.name, judged.test
		}
		if !more {
			return fmt.Sprintf("a function outside the module (%s)", frame.Function), false
		}
	}
}
