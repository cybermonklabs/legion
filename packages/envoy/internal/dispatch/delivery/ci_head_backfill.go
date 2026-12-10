package delivery

import (
	"cmp"
	"context"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// ci_head_backfill.go is the loop of Dispatch's copy of intake's CI evidence (ci_head_copy.go):
// every ciHeadBackfillInterval one process, under the lease ciHeadBackfillLease, asks intake's read
// for the enrolled heads the copy holds no revision of (the backfill), deletes the rows of each
// head the results read cannot read (the retention, ci_head_retention.go), and logs what the pass
// did and what the copy holds in one line, ciHeadBackfillPassLine.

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
// runs under merge-window-reconcile.
const ciHeadBackfillLease = "ci-head-backfill"

// ciHeadBackfillPassLine is the message of the line each pass logs.
const ciHeadBackfillPassLine = "ci_head_backfill_pass"

// ciHeadAskRecordTimeout bounds the record of a pass's asks (MarkCIHeadsAsked), which runs on a
// context of its own: the second the merge window reconcile gives each of its one-statement writes
// on a detached context (answerApprovalCheckAsks).
const ciHeadAskRecordTimeout = time.Second

// CIHeadAsk asks intake's read for head, the read request of intake's contract, which intake
// answers asynchronously with a revision of the head that the revisions' consumer applies
// (ApplyCIHeadRevision). It answers nil once the request is sent, and otherwise the error that kept
// it from being sent. A pass waits for each ask in turn while it holds its lease, so an ask ends
// within a bound of its own.
type CIHeadAsk func(ctx context.Context, head CIHead) error

// CIHeadBackfill is the loop of the copy's backfill and retention (Run). NewCIHeadBackfill makes
// one.
type CIHeadBackfill struct {
	pool *store.Pool
	// attributor is the process's own, of the rename pairs it read at boot, whose relation of
	// the heads the results read can read the retention keeps
	// (Attributor.DeleteCIHeadsTheResultsReadCannotRead).
	attributor *Attributor
	ask        CIHeadAsk
	// clock is what Run's ticks come on (duty.RunLeasedOn) and what each pass reads its moment
	// from: the moment it lists the heads to ask at, records its asks at, and runs the retention
	// and counts the heads at, and the bound of its record of the asks (ciHeadAskRecordTimeout).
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
	return &CIHeadBackfill{pool: pool, attributor: attributor, ask: ask, clock: c, logger: cmp.Or(logger, slog.Default())}
}

// Run makes a pass at its start and one every ciHeadBackfillInterval after, until ctx ends, each
// under ciHeadBackfillLease for the period of that interval (duty.RunLeasedOn) on leases, the
// connection of the lease pool the server reserves for this loop. A tick whose lease another
// process holds, or whose period a pass has served, runs no pass, and duty.Exclusive logs that
// skip. The first pass comes at the start, as the merge window reconcile's does, so a restart puts
// off no enrolled head's ask by a period, and the record of the period keeps a second process that
// starts in the same period from making a second pass.
func (b *CIHeadBackfill) Run(ctx context.Context, leases duty.Leases) {
	duty.RunLeasedOn(ctx, b.clock, b.logger, leases, ciHeadBackfillLease, ciHeadBackfillInterval, duty.TickAtStart, b.pass)
}

// pass is one pass at the clock's present: it asks intake for the heads due an ask (askIntake),
// deletes the rows of each head the retention removes, counts the heads of the copy
// (CIBackfillCounts), and logs one line ciHeadBackfillPassLine at INFO with the heads enrolled, the
// heads held, the heads asked, the heads that wait for a revision more than CIHeadLateAfter and the
// heads deleted. The line is the pass's record, logged whatever the pass found, which a reader with
// no read of the database reads to see whether the backfill has caught up, and no fault, so it logs
// at the level of the parity run's other lines (ci_parity_hour). The counts are read after the
// retention, so they are of the copy the pass leaves.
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
// the head again; a head whose asks keep failing counts among the pass line's waiting heads. A
// failed list or record is logged at ERROR (stepFailed): a statement of Dispatch's own database
// failed, a fault of Dispatch's, and the next pass makes it again. A record that fails leaves the
// heads it sent to be asked again at the next pass, at most ciHeadsAskedAPass asks more. The record
// runs on a context detached from ctx's end and bounded by ciHeadAskRecordTimeout, so a shutdown
// that ends the asks still records those sent before it, and no process asks for them again within
// CIHeadAskAgainAfter.
func (b *CIHeadBackfill) askIntake(ctx context.Context, now time.Time) int {
	heads, err := CIHeadsToAsk(ctx, b.pool, now, ciHeadsAskedAPass)
	if err != nil {
		b.stepFailed(ctx, "list the heads to ask intake for", err)
		return 0
	}
	sent := make([]CIHead, 0, len(heads))
	for _, head := range heads {
		if ctx.Err() != nil {
			break
		}
		if err := b.ask(ctx, head); err != nil {
			if ctx.Err() == nil {
				b.logger.Warn("dispatch: CI head backfill: ask intake for a head the copy holds no revision of; the next pass asks again",
					"repo", head.Repo, "head", head.HeadSHA, "error", err)
			}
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
