package api

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"golang.org/x/sync/semaphore"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// This file holds the API's write limit, which every write request and every socket carries on its
// context to the pool's door for it (store.WithWriteLimiter), and the transaction server.begin
// wraps so that the limit is given back exactly when the connection is (server.begin).

// apiWriteLimit is how many of the write transactions a server's callers open may be open at
// once, out of the store.sharedPoolSize connections every request reads and writes through. A
// caller over it waits here, before it has taken a connection or any lock, and the pool keeps the
// rest of its connections for callers that take one without such a transaction: the room workers'
// durable appends (docs' PgVersioned.withRoomLock), the pooled reads a document's text and version
// are answered from (getArtifactText, latestVersionNumber), and every other request's reads.
//
// The limit has one door, the pool's begin (store.WithWriteLimiter). Every write the API serves (a
// row that is not a GET) and every socket carries the serving server's limiter beside its caller's
// mark (routeContext, trackTransactions), so each transaction such a request opens on the pool
// that may write holds a slot, whichever code opens it: server.begin's; one opened on
// s.deps.Store.Pool directly; one of a package handed the pool, such as a deploy's record
// (delivery.RecordDeploy) or an architecture source's sync (Architecture.Sync); and a close's
// document settlement in docs (settleRoomWithin), which then waits on the issue's owner lock. So
// does each connection the request takes with the pool's Acquire or AcquireFunc. A request holds
// one slot at a time, and server.begin takes its slot through the same door (store.HoldWriteSlot),
// so nothing counts twice.
//
// A GET carries no limiter, so a transaction its handler opens outside server.begin, such as the
// search's scan (beginSearchScan), holds no slot and is served from the connections the limit
// leaves for the reads; one it opens through server.begin holds one, as every transaction
// server.begin opens does.
//
// Three kinds of transaction hold no slot at the door. A read-only one, such as the reads of an
// issue's Legion state (readLegionIssue) and of the Legion board (readRecorded): the readers are
// what the rest of the pool is kept for. One of the server's own work, which takes the limiter off
// with the caller's mark where it starts (store.WithoutCallerWriteDeadline: detachedFrom, the
// mention lanes, the delivery sweep), except where it opens its transaction through server.begin,
// which holds a slot of its server's limit for every transaction it opens, the close's ask sweep's
// and a detached delivery's included. And one of a pass that runs on a server built apart from
// the serving one (&server{deps: deps}, as RepairIssueAsks, RunIssueAskRepair and
// RunParentStatusFixAtBoot build): its requests are no caller's, and its server.begin takes a slot
// of its own limiter, of as many slots. So the 48 bound the write transactions of the serving
// server's callers and its server.begin, and not every connection a request or a pass takes.
//
// It is 48 of the pool's 64, leaving 16. The figure is measured rather than apportioned.
// Instrumented over a burst of 320 concurrent API writes to documents of a mebibyte on the
// two-processor pod, with no limit at all: the pool stood at 63 and then 64 of its 64 acquired
// with no connection idle, its waiting acquires climbing past a thousand, and the room worker's
// own append of a person's keystroke waited 58,217 ms of its 58,557 for a connection. Behind
// that wait ygo's 256-deep hand-off channel for the room filled, and the keystroke's apply
// blocked on the hand-off for 9,908 ms - which is the whole of the worst keystroke.
//
// What the 16 have to carry is small and short: one append at a time per resident room, each a
// transaction of a few statements under the document's advisory lock; the two pooled reads a
// text read makes; and the reads every other route makes. They are not what fills a pool - the
// writes are, because a write holds its connection from the transaction it opens until the
// commit or rollback that ends it, across the fork of a whole document and its render. Sixteen
// is over ten times what the drive's own reader and room worker need at once, and 48 is still
// three quarters of the pool.
//
// It is below the pool's size and not equal to it, which is the whole rule: a limit at 64 would
// leave the pool exactly as it was, and a limit over it would bound nothing.
const apiWriteLimit = 48

// writeLimiter is apiWriteLimit held as a counting semaphore, made on first use so a server a
// test builds directly needs no construction step.
type writeLimiter struct {
	once sync.Once
	free *semaphore.Weighted
}

func (l *writeLimiter) semaphore() *semaphore.Weighted {
	l.once.Do(func() { l.free = semaphore.NewWeighted(apiWriteLimit) })
	return l.free
}

// take holds one of the limit for a caller about to open a transaction and answers what gives it
// back.
//
// A free slot is no wait: the first attempt is TryAcquire, which takes a slot when one is free
// and no caller is queued ahead of this one, so it refuses nobody the pod has room for and jumps
// no queue. What the server bounds is waiting, not asking: docs.BoundWriteWait runs from the
// request's start, so a bound around every acquire would refuse a request's second transaction
// SERVICE_BUSY once the request is past it, with all 48 slots free
// (TestASecondTransactionTakesAFreeSlotPastTheRequestsWaitBound).
//
// A wait, when the slot is not free, runs within ctx and within the server's own bound on what a
// caller's request spends waiting for a slot (docs.BoundWriteWait: docs.WriteWaitBound from the
// request's start). Either end is answered 503 SERVICE_BUSY (errWriteLimitFull), which is what
// every other wait a request outlives is answered, and nothing of its write has been opened, read
// or locked. A wait that reaches the server's bound first leaves the caller its patience for the
// retry rather than spending it waiting here - a write left unanswered until its caller gives up
// is resent, which is worse for the pod than a refusal it can act on - and is refused with
// errWriteLimitFull alone. A wait whose ctx ended - its caller gone, or a deadline of ctx's own
// passed - is refused with errWriteLimitFull joined to ctx's error: writeHandlerError still
// answers it the 503 (it finds the *apiError first), and the request line of a caller that closed
// its request while it waited reads 499, since accesslog.ClosedByClient finds the
// context.Canceled it reads that by (TestACallerThatGivesUpWaitingForASlotIsLoggedAs499). A
// handler that reads its own deadline in its error answers that deadline as its own: the
// reference closure's REFERENCES_TIMEOUT (closureBoundHit) for a wait its bound ended. A caller's
// write keeps the mark wherever it runs, its request's context with the client's cancellation
// taken off included, so its wait is bounded there too; a write of the server's own, which
// carries no caller's mark or has taken it off (store.WithoutCallerWriteDeadline), waits on its
// own context alone (docs.BoundWriteWait).
func (l *writeLimiter) take(ctx context.Context) (func(), error) {
	free := l.semaphore()
	if !free.TryAcquire(1) {
		waiting, cancel := docs.BoundWriteWait(ctx)
		defer cancel()
		if err := free.Acquire(waiting, 1); err != nil {
			if ctx.Err() != nil {
				return nil, errors.Join(errWriteLimitFull, ctx.Err())
			}
			return nil, errWriteLimitFull
		}
	}
	return sync.OnceFunc(func() { free.Release(1) }), nil
}

// Take is take for the pool's door (store.WriteLimiter): the pool takes a slot of the request's
// limiter for each transaction that may write and each connection it acquires on the request's
// context, and server.begin a slot of its own server's (store.HoldWriteSlot).
func (l *writeLimiter) Take(ctx context.Context) (func(), error) { return l.take(ctx) }

// probe reports whether the limit has a slot free for a write about to begin, and holds nothing:
// it takes one and gives it straight back, so the answer is what the limit stood at a moment ago
// and nothing waits behind a probe. A request's entry sheds a write the pod has no room for by it
// (holdWriteLimit); the slot such a write goes on to hold is taken by each transaction it opens,
// at the pool's door (store.WithWriteLimiter).
func (l *writeLimiter) probe() bool {
	free := l.semaphore()
	if !free.TryAcquire(1) {
		return false
	}
	free.Release(1)
	return true
}

// errWriteLimitFull refuses a write the pod has no room for, at the request's entry and at the
// transaction alike, so one cause reads as one refusal whichever of the two met it.
var errWriteLimitFull = errorf(apicode.ServiceBusy,
	"the server is serving as many writes at once as its connection pool allows; retry")

// holdWriteLimit sheds, at a request's entry, a write the pod has no room for - before the
// handler resolves its artifact or opens anything - and bounds the arrival of the body the
// handler reads. routeHandler wraps every route that is not a GET in it. It probes the serving
// server's limit, the one its request's transactions hold (apiWriteLimit): a read passes no entry
// probe, and a read that opens a transaction that may write meets the limit at that transaction
// alone.
//
// The entry is where shedding is cheap. Met only at the transaction, the limit refuses a write
// after its handler has read the request's artifact, and that read is not free: measured over 320
// concurrent writes to documents of a mebibyte on the two-processor pod, with the limit taken
// there, every one of the 320 paid 1.34 s at the median for its artifact read before 305 of them
// were refused at the limit, so the writes that would be refused burned the processors the
// admitted ones needed. Refused here, a write the pod has no room for costs the caller's own
// resolution and nothing else: no artifact read, no lock, no copy.
//
// It takes no slot, it only probes for one. A slot taken here would be held for the whole
// handler, the body read included, so 48 signed-in callers whose bodies stopped after a byte
// would hold every one of the 48, and every other write, signed in or not, would be refused 503
// SERVICE_BUSY until those bodies' deadlines ran out. So the slot a write holds is the one its
// transaction takes (apiWriteLimit): a request holds a slot while it has a write transaction open
// or a connection it acquired, and at no other time.
//
// Two rules keep the entry from refusing writes it should not:
//
//   - A request whose caller does not resolve is probed against nothing. It is refused by the
//     handler's own authentication a moment later, and until then it holds nothing. Its caller
//     is resolved once a request all the same, as one that resolves is: this layer carries the
//     resolution on the request's context, its refusal included (withResolvedCaller), and every
//     layer after it and the handler read that rather than resolve it again, so a flood of writes
//     with credentials that do not resolve costs one lookup each.
//   - A body is read under a deadline of its own (deadlinedBody), which ends no later than the
//     caller's write-request bound the request's context carries (store.CallerWriteDeadline), so
//     a client that sends headers and stalls holds its connection and its handler for that
//     deadline and not for as long as it keeps the connection open. The server sets no
//     ReadTimeout of its own, deliberately, because its event stream is long-lived
//     (cmd/dispatch's newHTTPServer).
func (s *server) holdWriteLimit(handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		// The caller is resolved once a request, or read as an earlier layer decided it: every
		// layer below and the handler read what this carries.
		r, err := s.withResolvedCaller(r)
		if err != nil {
			handler(w, r)
			return
		}
		if !s.writes.probe() {
			s.writeHandlerError(w, r, errWriteLimitFull)
			return
		}
		if r.Body == nil || r.Body == http.NoBody {
			handler(w, r)
			return
		}
		// The caller's write-request bound, the zero time for a request that carries no caller's
		// mark, is the body's ceiling wherever it comes before the minute (deadlinedBody).
		bound, _ := store.CallerWriteDeadline(r.Context())
		body := &deadlinedBody{ReadCloser: r.Body, writer: w, clock: s.bodyClock(), idle: s.idleBound(), whole: bodyDrainLimit, bound: bound}
		r.Body = body
		// The drain is this request's writer, and it is what answers a cut body (drainingWriter):
		// routeHandler puts drainBeforeAnswer directly around this layer on every route that is not
		// a GET, and the drain hands on every request with a body under its own writer. Only a
		// chain that lost the drain could hand this layer another, and the assertion refuses it
		// loudly rather than leave a cut body to the 400 that blames the caller's input.
		w.(*drainingWriter).deadlined = body
		handler(w, r)
	}
}

// bodyIdleLimit is how long a handler's read of a request's body waits for the body's next bytes
// before it cuts the body and answers BODY_STALLED (deadlinedBody's idle deadline). Twenty seconds,
// for three reasons:
//
//   - It is the silence Dispatch's own command-line client takes for a dead attempt: an attempt
//     that goes 20 s without progress, none of its body taken by the connection and no answer
//     begun, is cut off and asked again (envoy-client's DISPATCH_WRITE_RETRY.silenceMs). A body
//     silent that long is not a slow link by the measure the client itself uses, and by then the
//     command has given that attempt up.
//   - It sits well under the ceiling over it - the caller's write-request bound,
//     docs.WriteRequestBound's 45 s from the request's arrival, which comes before
//     bodyDrainLimit's minute from the first read - so a body read as its request arrives that
//     stops anywhere in its first 25 s is cut by it and named a stall (deadlinedBody).
//   - A client that stopped sending holds its connection and its handler for 20 s after its last
//     bytes, and no longer.
const bodyIdleLimit = 20 * time.Second

// idleBound is how long a handler's read of a request's body waits for the body's next bytes
// (bodyIdleLimit; readIdleLimit in a test).
func (s *server) idleBound() time.Duration {
	if s.readIdleLimit > 0 {
		return s.readIdleLimit
	}
	return bodyIdleLimit
}

// deadlinedBody is a request's body read under a deadline on the connection it arrives over (the
// drain's own, readFor), read off the body's clock (bodyClock), so a client that sends headers and
// stops does not hold the connection and the handler reading it for as long as it keeps the
// connection open.
//
// The deadline is an IDLE one: every read that brings bytes sets it again, idleBound ahead, so
// what it bounds is a body that has stopped arriving and not a body that is slow. One absolute
// deadline at the first read would cut a body still arriving steadily - 41 bytes sent three at a
// time every 150 ms, 2.0 s in all against a bound of 1 s - and the decode would answer it
// 400 INVALID_JSON with net's "i/o timeout" behind it, which blames the caller's JSON for a read
// the server itself ended (TestABodyThatArrivesSlowlyButSteadilyIsReadToItsEnd).
//
// Over the idle deadline stands an absolute ceiling, so a trickle that sends a byte just inside
// each idle deadline cannot hold a connection for hours. The ceiling is the earlier of two
// instants: the caller's write-request bound, docs.WriteRequestBound after its request arrived
// (store.CallerWriteDeadline, which holdWriteLimit reads off the request's context), and
// bodyDrainLimit, the drain's own minute, from the first read. Every row's request carries the
// caller's mark (routeContext) and is read no earlier than it arrived, so on the deployment's body
// clock, the wall clock, its bound always comes first, and an upload of the 26 MiB its route takes
// (routeBody) arrives whole inside it only over a link of about 610 KB/s or more; the minute is the
// ceiling of a body whose request carries no mark. The bound is marked on the wall clock
// (docs.WithCallerRequest) and the minute is counted on the body's clock, so under a test's fake
// body clock standing months before now the bound lies past the fake's minute, and the minute is
// the ceiling. A bound already past at the first read cuts that read at once.
//
// The ceiling is the caller's bound because a write whose body is still arriving then has no time
// left for what that bound ends from its request's start, whatever its body did: the owner locks
// and the project documents' lock it waits for before its work (store.WithCallerWriteDeadline,
// docs.LockProjectArtifacts) and its document work (docs' Service.Join). Read on past the bound,
// such a body would arrive whole only for its write to be refused 503 DOC_SERVICE_UNAVAILABLE at
// its first lock or at Join, the refusal whose contract is that the caller sends the same call
// again, so the page would send the same body over the same link on every retry until its key was
// spent. Cut at the bound, it is refused BODY_TOO_SLOW and nothing of the request runs
// (TestABodyStillArrivingAtTheWriteRequestBoundIsAnsweredBodyTooSlow): the page ends the write on
// that refusal (packages/contracts' pageRetriesUnderKey), and the `dispatch` command retries it,
// as it does every 5xx, only within its call's own minute. A write that takes no lock and joins no
// document, a direct message, meets no such bound after its body, and its body is cut at the same
// bound all the same: 64 bytes sent a byte every 800 ms, never silent past 0.8 s, are cut 45 s
// after their request arrived and refused BODY_TOO_SLOW.
//
// The idle deadline is a bound only while it falls before the ceiling: an idle deadline at or
// past the ceiling leaves the ceiling the only deadline a read meets, so a body that stopped and a
// body still arriving are cut at the same moment, both answered BODY_TOO_SLOW, and BODY_STALLED
// is unreachable. At bodyIdleLimit under the caller's 45 s bound, a body read as its request
// arrives whose bytes stop arriving in its first 25 s is cut 20 s after its last bytes and named a
// stall. Only one that stops in the bound's last 20 s meets the ceiling first, and the ceiling
// cannot tell that stall from a trickle, which is why its refusal says only that the body had not
// arrived whole. Once a rearm has set the ceiling, a later read leaves the deadline where it
// stands, since any later rearm would set the same instant.
//
// Whichever deadline ended the read, the refusal names it - the idle deadline, the caller's bound
// or the minute - and is a 503 the caller can retry (drainingWriter), in place of the 400 a decode
// makes of a body it never saw.
//
// The deadline lifts at the body's end and nowhere else, which is readFor's own rule and not a
// choice of this type's: a read that failed, or a body that ran past its route's limit, leaves
// the deadline in place, because net/http reads on after the answer - it discards up to 256 KiB
// more before it writes the header, and again when it closes the body - and with the deadline
// those reads end where this one did and the connection closes. Lifted at the handler's return
// instead, it would leave a client that stopped sending holding its connection open after its
// answer (TestADrainStopsWaitingForABodyThatStalls).
type deadlinedBody struct {
	io.ReadCloser
	// writer answers the request, and the connection beneath it is what carries the deadline. A
	// writer with no connection of its own (a test's recorder) bounds nothing.
	writer http.ResponseWriter
	// clock is what each deadline is set past: the server's bodyClock.
	clock clock.Clock
	idle  time.Duration
	whole time.Duration
	// bound is the caller's write-request bound (store.CallerWriteDeadline), which is the ceiling
	// wherever it comes before whole from the first read; the zero time for a request that carries
	// no caller's mark, whose ceiling is whole from the first read.
	bound time.Time

	mu       sync.Mutex
	deadline readDeadline
	begun    bool
	bounded  bool
	ceiling  time.Time
	// ceilingIsBound is whether the ceiling is the caller's bound rather than whole from the
	// first read, which the refusal of a body the ceiling cut names.
	ceilingIsBound bool
	atCeiling      bool
	lifted         bool
	cut            *apiError
}

func (b *deadlinedBody) Read(p []byte) (int, error) {
	b.mu.Lock()
	if !b.begun {
		b.begun = true
		b.deadline = newReadDeadline(b.writer)
		now := b.clock.Now()
		b.ceiling = now.Add(b.whole)
		if !b.bound.IsZero() && b.bound.Before(b.ceiling) {
			b.ceiling, b.ceilingIsBound = b.bound, true
		}
		b.rearm(now)
	}
	b.mu.Unlock()
	n, err := b.ReadCloser.Read(p)
	b.mu.Lock()
	defer b.mu.Unlock()
	switch {
	case errors.Is(err, io.EOF):
		if !b.lifted {
			b.lifted = true
			b.deadline.lift()
		}
	case err == nil && n > 0 && b.bounded && !b.atCeiling:
		b.rearm(b.clock.Now())
	case errors.Is(err, os.ErrDeadlineExceeded) && b.cut == nil:
		switch {
		case b.atCeiling && b.ceilingIsBound:
			b.cut = errorf(apicode.BodyTooSlow,
				"the request's body had not arrived whole %s after the request arrived, which is the longest the server reads a write's body for; send it over a faster link, or in smaller writes, and retry", docs.WriteRequestBound)
		case b.atCeiling:
			b.cut = errorf(apicode.BodyTooSlow,
				"the request's body had not arrived whole %s after the server began reading it, which is the longest the server reads a body for; send it over a faster link, or in smaller writes, and retry", b.whole)
		default:
			b.cut = errorf(apicode.BodyStalled,
				"the request's body stopped arriving for %s; resend the write with the whole of its body behind it", b.idle)
		}
	}
	return n, err
}

// rearm bounds the next read at the idle deadline, or at the ceiling where the idle deadline
// would run past it, and remembers which of the two it set, since that is what the refusal names.
func (b *deadlinedBody) rearm(now time.Time) {
	at := now.Add(b.idle)
	b.atCeiling = !at.Before(b.ceiling)
	if b.atCeiling {
		at = b.ceiling
	}
	b.bounded = b.deadline.set(at)
}

// cutBy is the refusal the deadline that ended a read answers with, and nil while the body is
// still arriving or has arrived whole.
func (b *deadlinedBody) cutBy() *apiError {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.cut
}

// limitedTx is a transaction server.begin opened, holding the request's slot of the API's write
// limit, which it gives back as it ends (store.HoldWriteSlot's release, which gives nothing back
// where the request held its slot already). Commit and Rollback are the only two ways a
// transaction ends, and every caller of server.begin defers one of them, so the limit is held
// exactly as long as the connection beneath it is. Giving it back twice gives back nothing: a
// caller that rolls back a committed transaction - which every handler's deferred Rollback does -
// releases once (take).
type limitedTx struct {
	pgx.Tx
	release func()
}

func (t *limitedTx) Commit(ctx context.Context) error {
	err := t.Tx.Commit(ctx)
	t.release()
	return err
}

func (t *limitedTx) Rollback(ctx context.Context) error {
	err := t.Tx.Rollback(ctx)
	t.release()
	return err
}
