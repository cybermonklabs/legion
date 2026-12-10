package delivery

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// ci_head_backfill.go is the loop of Dispatch's copy of intake's CI evidence (ci_head_copy.go):
// every ciHeadBackfillInterval one process, under the lease ciHeadBackfillLease, asks intake's read
// for the enrolled heads the copy holds no revision of (the backfill, through CIHeadReads), deletes
// the rows of each head the results read cannot read (the retention, ci_head_retention.go), and
// logs what the pass did and what the copy holds in one line, ciHeadBackfillPassLine. It runs on
// the goroutine and the lease connection of another loop's pass (LeasedPass, Run).

// ciHeadBackfillInterval is the loop's period: WindowReconcileInterval, the period at which
// Dispatch's merge window recovers the events it missed, so a head a results read enrolls is asked
// for within one such period, as a missed event of the window is read again within one.
const ciHeadBackfillInterval = WindowReconcileInterval

// ciHeadsAskedAPass is the most heads one pass asks intake for, so 600 an hour: intake reads GitHub
// for each head it does not hold with the App's installation, which GitHub gives at least 5,000
// REST requests an hour (cmd/dispatch/README.md), and 600 is 12% of that. No age limits the heads
// asked (CIHeadsToAsk): the results read selects open heads, a repository's newest merged head and
// an older merged head named with ?at= at any age, and a head asked once is not asked again within
// CIHeadAskAgainAfter.
const ciHeadsAskedAPass = 50

// ciHeadBackfillLease is the lease each pass runs under, so one process at a time asks intake and
// deletes rows, and one process serves each period (duty.Exclusive), as the merge window reconcile
// runs under merge-window-reconcile. It is taken on the lease connection of the pass the loop runs
// beside (Run), so it needs no connection of the lease pool of its own.
const ciHeadBackfillLease = "ci-head-backfill"

// ciHeadBackfillPassLine is the message of the line each pass logs.
const ciHeadBackfillPassLine = "ci_head_backfill_pass"

// ciHeadAskRecordTimeout bounds the record of a pass's asks (MarkCIHeadsAsked), which runs on a
// context of its own: the second the merge window reconcile gives each of its one-statement writes
// on a detached context (answerApprovalCheckAsks).
const ciHeadAskRecordTimeout = time.Second

// CIHeadAsk asks intake's read for head at now, the pass's moment, with the read request of
// intake's contract, which intake answers asynchronously with a revision of the head that the
// revisions' consumer applies (ApplyCIHeadRevision); the server's is CIHeadReads.AskForBackfill. It
// answers nil once the request is sent, or a request for the head already waits, and otherwise the
// error that kept it from being sent. A pass waits for each ask in turn while it holds its lease,
// so an ask ends within a bound of its own, and one that ends at that bound (an error that is
// context.DeadlineExceeded) ends the pass's asks (askIntake).
type CIHeadAsk func(ctx context.Context, head CIHead, now time.Time) error

// CIHeadBackfill is the loop of the copy's backfill and retention (Run). NewCIHeadBackfill makes
// one.
type CIHeadBackfill struct {
	pool *store.Pool
	// attributor is the process's own, of the rename pairs it read at boot, whose relation of
	// the heads the results read can read the retention keeps
	// (Attributor.DeleteCIHeadsTheResultsReadCannotRead).
	attributor *Attributor
	ask        CIHeadAsk
	// interval is the loop's period: ciHeadBackfillInterval, or the shorter one a test process
	// sets (Every).
	interval time.Duration
	// clock is what Run's ticks and the backfill's due moments come on, and what each pass reads
	// its moment from: the moment it lists the heads to ask at, records its asks at, and runs the
	// retention and counts the heads at, and the bound of its record of the asks
	// (ciHeadAskRecordTimeout).
	clock  clock.Clock
	logger *slog.Logger
}

// NewCIHeadBackfill makes the loop of the copy on pool. Its retention keeps the heads attributor's
// relation names, and it asks intake for each head through ask, which is required. A nil c is
// clock.Real(), and a nil logger the default logger.
func NewCIHeadBackfill(pool *store.Pool, attributor *Attributor, ask CIHeadAsk, c clock.Clock, logger *slog.Logger) *CIHeadBackfill {
	if c == nil {
		c = clock.Real()
	}
	return &CIHeadBackfill{pool: pool, attributor: attributor, ask: ask, interval: ciHeadBackfillInterval, clock: c, logger: cmp.Or(logger, slog.Default())}
}

// Every makes the loop's period d rather than ciHeadBackfillInterval, for an end-to-end test that
// waits for a pass in seconds rather than minutes (DISPATCH_TEST_CI_HEAD_BACKFILL_INTERVAL, under
// the test hooks). A non-positive d leaves the period in place. A deployment never sets it. The
// pass still runs after the pass of the loop it runs beside (Run), so a period shorter than that
// loop's comes at each of its ticks.
func (b *CIHeadBackfill) Every(d time.Duration) *CIHeadBackfill {
	if d > 0 {
		b.interval = d
	}
	return b
}

// LeasedPass is a pass of another loop, made under a lease of its own every Interval: the loop
// whose goroutine and lease connection the backfill runs on (CIHeadBackfill.Run). Pass is handed
// unchanged, so that loop's pass does what it does on its own.
type LeasedPass struct {
	// Lease is the lease each pass runs under, and Interval the loop's period, which is the
	// period of its lease (duty.Exclusive) and is no longer than ciHeadBackfillInterval, a
	// deployment's period of the backfill.
	Lease    string
	Interval time.Duration
	Pass     func(context.Context)
}

// Run runs beside's pass and the backfill's pass on this goroutine and on leases, one connection
// of the lease pool, until ctx ends: the server reserves no connection for the backfill and runs
// it beside the registry prune, whose pass is one statement a minute (cmd/dispatch's
// joinRegistry). Each pass takes its own lease through duty.Exclusive, one after the other, so the
// two never hold two connections at once, and each keeps its own period in duty_passes, so a tick
// whose lease another process holds, or whose period a pass has served, runs no pass, and
// duty.Exclusive logs that skip.
//
// beside's pass runs at each tick of a ticker of beside.Interval, the first one interval after
// the start, under beside.Lease for that period, as duty.RunLeased runs a loop's pass; its lines
// go to the default logger, as that loop's do. The backfill's pass falls due at the start and every
// period of the backfill (ciHeadBackfillInterval, or Every's) after, and runs at the start and
// after beside's pass at each tick that finds a due moment reached and its period not served: so
// it comes at most beside.Interval after it falls due, after beside's pass, however that pass
// ended, and a slow pass puts it off to that pass's end. Each try hands duty.Exclusive the latest
// due moment reached, so a pass that comes late serves the period it fell due in, and two due
// moments one period apart fall in two periods, so one process serves each period however many
// run. A try whose lease another process holds leaves the moment owed, and the next tick tries it
// again, until a pass of this process runs or the period's record says another process served it
// (duty.PeriodServed). The first pass comes at the start, so a restart puts off no enrolled head's
// ask by a period, and the record of the period keeps a second process that starts in the same
// period from making a second pass. A backfill pass that fails costs beside's pass nothing: its
// next tick comes as it would.
func (b *CIHeadBackfill) Run(ctx context.Context, leases duty.Leases, beside LeasedPass) {
	ticks := clock.NewTicker(b.clock, beside.Interval, false)
	defer ticks.Stop()
	// next is the backfill's next due moment; owed is a due moment reached whose period no pass
	// has served, the zero time for none.
	next := b.clock.Now()
	var owed time.Time
	backfill := func() {
		for now := b.clock.Now(); !next.After(now); next = next.Add(b.interval) {
			owed = next
		}
		if owed.IsZero() || ctx.Err() != nil {
			return
		}
		if duty.Exclusive(ctx, b.logger, leases, ciHeadBackfillLease, owed, b.interval, b.pass) {
			owed = time.Time{}
			return
		}
		served, err := duty.PeriodServed(ctx, b.pool, ciHeadBackfillLease, owed, b.interval)
		b.stepFailed(ctx, "read whether another process served the period", err)
		if served {
			owed = time.Time{}
		}
	}
	backfill()
	for {
		select {
		case <-ctx.Done():
			return
		case due := <-ticks.C():
			if ctx.Err() != nil {
				return
			}
			ticks.Took()
			duty.Exclusive(ctx, nil, leases, beside.Lease, due, beside.Interval, beside.Pass)
			backfill()
			ticks.Next()
		}
	}
}

// pass is one pass at the clock's present: it asks intake for the heads due an ask (askIntake),
// deletes the rows of each head the retention removes, counts the heads of the copy
// (CIBackfillCounts), and logs one line ciHeadBackfillPassLine at INFO with the heads enrolled, the
// heads held, the heads asked, the heads that wait for a revision more than CIHeadLateAfter and the
// heads deleted. The line is the pass's record, logged whatever the pass found, which a reader with
// no read of the database reads to see whether the backfill has caught up, and no fault, so it logs
// at INFO, as the revisions reader's hour line is (ciRevisionsHourLine). The counts are read after
// the retention, so they are of the copy the pass leaves.
//
// A step that fails is logged and the steps after it still run: a failed list asks nothing, and a
// failed deletion or count leaves its fields out of the line, which never holds a count it did not
// read. A shutdown, which ends ctx, is no failure: the pass stops where it sees it, logs no line,
// and duty.Exclusive leaves its period unserved.
func (b *CIHeadBackfill) pass(ctx context.Context) {
	now := b.clock.Now()
	asked := b.askIntake(ctx, now)
	deleted, deleteErr := b.attributor.DeleteCIHeadsTheResultsReadCannotRead(ctx, b.pool, now)
	b.stepFailed(ctx, "delete the rows of the heads the results read cannot read", deleteErr)
	counts, countErr := CIBackfillCounts(ctx, b.pool, now)
	b.stepFailed(ctx, "count the heads of the copy", countErr)
	if ctx.Err() != nil {
		return
	}
	line := make([]slog.Attr, 0, 5)
	if countErr == nil {
		line = append(line, slog.Int64("enrolled", counts.Enrolled), slog.Int64("held", counts.Held))
	}
	line = append(line, slog.Int("asked", asked))
	if countErr == nil {
		line = append(line, slog.Int64("waiting", counts.Waiting))
	}
	if deleteErr == nil {
		line = append(line, slog.Int64("deleted", deleted))
	}
	b.logger.LogAttrs(ctx, slog.LevelInfo, ciHeadBackfillPassLine, line...)
}

// askIntake asks intake for each head CIHeadsToAsk lists at now, at most ciHeadsAskedAPass, one
// after the other, and records now as the time of each ask that was sent (MarkCIHeadsAsked). It
// answers how many asks were sent.
//
// An ask that fails is logged at WARN with its head, and is not recorded, so the next pass asks for
// the head again; a head whose asks keep failing counts among the pass line's waiting heads. An
// ask that ran out of its bound (context.DeadlineExceeded) ends the pass's asks as well: the store
// did not answer, and each ask after it would wait as long for nothing, holding the goroutine the
// pass shares with another loop's (Run) for one ask's bound a head; the heads left are asked at the
// next pass. A failed list or record is logged at ERROR (stepFailed): a statement of Dispatch's own
// database failed, a fault of Dispatch's, and the next pass makes it again. A record that fails
// leaves the heads it sent to be asked again at the next pass, at most ciHeadsAskedAPass asks more.
// The record runs on a context detached from ctx's end and bounded by ciHeadAskRecordTimeout, so a
// shutdown that ends the asks still records those sent before it, and no process asks for them
// again within CIHeadAskAgainAfter.
func (b *CIHeadBackfill) askIntake(ctx context.Context, now time.Time) int {
	heads, err := CIHeadsToAsk(ctx, b.pool, now, ciHeadsAskedAPass)
	if err != nil {
		b.stepFailed(ctx, "list the heads to ask intake for", err)
		return 0
	}
	sent := make([]CIHead, 0, len(heads))
	for i, head := range heads {
		if ctx.Err() != nil {
			break
		}
		if err := b.ask(ctx, head, now); err != nil {
			if ctx.Err() != nil {
				continue
			}
			if errors.Is(err, context.DeadlineExceeded) {
				b.logger.Warn("dispatch: CI head backfill: ask intake for a head the copy holds no revision of; the ask ran out of time, so the pass asks for no more heads and the next pass asks again",
					"repo", head.Repo, "head", head.HeadSHA, "heads_left", len(heads)-i-1, "error", err)
				break
			}
			b.logger.Warn("dispatch: CI head backfill: ask intake for a head the copy holds no revision of; the next pass asks again",
				"repo", head.Repo, "head", head.HeadSHA, "error", err)
			continue
		}
		sent = append(sent, head)
	}
	recordCtx, cancel := b.clock.WithTimeout(context.WithoutCancel(ctx), ciHeadAskRecordTimeout)
	defer cancel()
	if err := MarkCIHeadsAsked(recordCtx, b.pool, sent, now); err != nil {
		b.logger.Error("dispatch: CI head backfill: record the asks of intake; the next pass asks for those heads again",
			"heads", len(sent), "error", err)
	}
	return len(sent)
}

// stepFailed logs at ERROR that the pass's step what failed with err, where err is not nil and ctx
// has not ended: a statement that a shutdown cut short is no fault, as duty.Exclusive says nothing
// of one either.
func (b *CIHeadBackfill) stepFailed(ctx context.Context, what string, err error) {
	if err == nil || ctx.Err() != nil {
		return
	}
	b.logger.Error("dispatch: CI head backfill: "+what+"; the next pass does it again", "error", err)
}
