package delivery

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"strings"
	"time"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// ciHeadBackfillInterval is the loop's period: WindowReconcileInterval, the period at
// which Dispatch's merge window recovers the events it missed. Run attempts a pass at start and
// at the first registry-prune tick after each due moment; held leases and budget can defer asks.
const ciHeadBackfillInterval = WindowReconcileInterval

// ciHeadAsksAPass is the most heads one pass asks intake for, so 120 an hour. Each ask makes
// intake read the head whole from GitHub as Dispatch's App, on the installation that also serves
// the results reads and the CI reconcile. That read was measured in production at 3.59 REST
// requests on average (p99 6, largest 10), with about one page more for intake's answer, so 120
// asks cost about 550 requests an hour at the mean. No age limits the heads asked (CIHeadsToAsk):
// the results read selects open heads, a repository's newest merged head and an older merged head
// named with ?at= at any age, and a head asked once is not asked again within CIHeadAskAgainAfter.
const ciHeadAsksAPass = 10

// ciHeadHoldBackAbove is the share of its REST core limit, in percent, that an installation's
// newest reading since its counter's last reset may have used for the backfill to still ask for
// the installation's heads (lowOnBudget): the 20% left, 3,000 of 15,000, keeps the results reads
// and the CI reconcile answered until the reset. The rate reading reads each installation every
// githubrate.Interval. A missing or stale reading holds nothing back, because the bound
// of ciHeadAsksAPass already keeps the backfill's cost small.
const ciHeadHoldBackAbove = 80

// ciHeadsToAskAPage is how many heads one statement of a pass lists (CIHeadsToAsk). A pass reads
// on, page after page, past the heads it holds back, so the heads of an installation low on
// budget, ahead in the order, keep no other installation's heads from their asks, and it holds no
// more than a page of heads at once however many wait.
const ciHeadsToAskAPage = 100

// ciHeadBackfillLease is the lease each pass runs under, so one process at a time asks intake and
// deletes rows, and one process serves each period (duty.Exclusive), as the merge window reconcile
// runs under merge-window-reconcile. It is taken on the lease connection of the pass the loop runs
// beside (Run), so it needs no connection of the lease pool of its own.
const ciHeadBackfillLease = "ci-head-backfill"

// ciHeadBackfillPassLine is the message of the line each pass logs.
const ciHeadBackfillPassLine = "ci_head_backfill_pass"

// ciHeadBackfillCaller is the caller kind of every call to GitHub a pass makes
// (githubrate.WithCaller), by which the rate reading and the GitHub series on /metrics count the
// process's calls: the lookups of the installations whose budget it reads (holdsBack).
const ciHeadBackfillCaller = "ci_head_backfill"

// ciHeadAskRecordTimeout bounds each record of an ask and each restore after a failed ask.
// Each write runs on its own detached context, as the merge window reconcile's one-statement
// writes do (answerApprovalCheckAsks).
const ciHeadAskRecordTimeout = time.Second

// CIHeadAsk asks intake's read for head at now, the pass's moment, with the read request of
// intake's contract, which intake answers asynchronously with a revision of the head that the
// revisions' consumer applies (ApplyCIHeadRevision); the server's is CIHeadReads.AskForBackfill. It
// answers nil once the request is sent, or a request for the head already waits, and otherwise the
// error that kept it from being sent. A pass waits for each ask in turn while it holds its lease,
// so an ask ends within a bound of its own, and one that ends at that bound (an error that is
// context.DeadlineExceeded) ends the pass's asks (askIntake).
type CIHeadAsk func(ctx context.Context, head CIHead, now time.Time) error

// CIHeadBudget is what the backfill reads of an installation's GitHub budget, to hold back the
// heads of an installation low on it (CIHeadBackfill.HoldBackBy). InstallationOf answers the
// installation of the App that covers the repository owner/name; the server's is
// githubapp.Client.RepositoryInstallation, which caches it. A pass waits for each lookup in turn
// while it holds its lease, and one that ends at a bound (an error that is
// context.DeadlineExceeded) ends the pass's lookups (holdsBack). NewestCore answers the newest
// REST core reading of an installation that the process's GitHub rate reading holds, and whether
// it holds one; the server's is cmd/dispatch's rate reading's. The backfill asks GitHub for no
// rate of its own.
type CIHeadBudget struct {
	InstallationOf func(ctx context.Context, owner, name string) (int64, error)
	NewestCore     func(installation int64) (githubrate.Bucket, bool)
}

// CIHeadBackfill is the loop of the copy's backfill and retention (Run). Every server process
// with NATS runs it. It reserves no connection of its own: it runs on the goroutine and the lease
// connection reserved for the process registry prune (server-processes), each pass under its
// own lease and period.
type CIHeadBackfill struct {
	pool *store.Pool
	// attributor is the process's own, whose relation of the heads the results read can read the
	// retention keeps (Attributor.DeleteCIHeadsTheResultsReadCannotRead).
	attributor *Attributor
	ask        CIHeadAsk
	// interval is the loop's period: ciHeadBackfillInterval, or the shorter one a test process
	// sets (Every).
	interval time.Duration
	// budget is what each pass reads of a head's installation's budget to hold the head back
	// (HoldBackBy): none, which holds nothing back, unless the server set one.
	budget CIHeadBudget
	// clock is what Run's ticks and the backfill's due moments come on, and what each pass reads
	// its moment from: the moment it lists the heads to ask at, records its asks at, and runs the
	// retention and counts the heads at, and the bounds of each record and restore of an ask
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

// HoldBackBy makes each pass hold back the heads of an installation low on budget, as budget reads
// it (holdsBack). A budget missing either function holds nothing back, as a backfill given none
// does: the server gives one only where it has the GitHub App, whose rate reading it reads.
func (b *CIHeadBackfill) HoldBackBy(budget CIHeadBudget) *CIHeadBackfill {
	b.budget = budget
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
// then runs retention through Attributor.DeleteCIHeadsTheResultsReadCannotRead. Retention keeps
// every physical head in the results read's issue_heads relation at any age. It deletes each
// other head from ci_heads, ci_head_checks and ci_head_statuses together once its newest revision
// is older than CIHeadRetainedFor; a head with no revision remains pending. In a statement of its
// own, it deletes each row of ci_parity_mismatches that no read has seen for
// CIParityMismatchRetainedFor (DeleteCIParityMismatchesUnseen).
// It then counts the heads (CIBackfillCounts) and logs one ci_head_backfill_pass line at INFO:
// enrolled, held, held_back (budget), asked, waiting (enrolled more than CIHeadLateAfter ago with
// no revision), deleted (heads) and mismatches_deleted. The line is the pass's record for a reader
// with no read of the database, and no fault, so it logs at the level of the parity run's
// ci_parity_hour. Counts are read after retention and describe the copy the pass leaves.
//
// A step that fails is logged and the steps after it still run: a failed list asks nothing, and a
// failed deletion or count leaves its fields out of the line, which never holds a count it did not
// read. A shutdown, which ends ctx, is no failure: the pass stops where it sees it, logs no line,
// and duty.Exclusive leaves its period unserved.
func (b *CIHeadBackfill) pass(ctx context.Context) {
	ctx = githubrate.WithCaller(ctx, ciHeadBackfillCaller)
	now := b.clock.Now()
	asked, heldBack := b.askIntake(ctx, now)
	deleted, deleteErr := b.attributor.DeleteCIHeadsTheResultsReadCannotRead(ctx, b.pool, now)
	b.stepFailed(ctx, "delete the rows of the heads the results read cannot read", deleteErr)
	unseen, unseenErr := DeleteCIParityMismatchesUnseen(ctx, b.pool, now)
	b.stepFailed(ctx, "delete the parity mismatches past their retention", unseenErr)
	counts, countErr := CIBackfillCounts(ctx, b.pool, now)
	b.stepFailed(ctx, "count the heads of the copy", countErr)
	if ctx.Err() != nil {
		return
	}
	line := make([]slog.Attr, 0, 7)
	if countErr == nil {
		line = append(line, slog.Int64("enrolled", counts.Enrolled), slog.Int64("held", counts.Held))
	}
	line = append(line, slog.Int("held_back", heldBack), slog.Int("asked", asked))
	if countErr == nil {
		line = append(line, slog.Int64("waiting", counts.Waiting))
	}
	if deleteErr == nil {
		line = append(line, slog.Int64("deleted", deleted))
	}
	if unseenErr == nil {
		line = append(line, slog.Int64("mismatches_deleted", unseen))
	}
	b.logger.LogAttrs(ctx, slog.LevelInfo, ciHeadBackfillPassLine, line...)
}

// askIntake asks intake through Dispatch's one sender, CIHeadReads.AskForBackfill, for at most
// ciHeadAsksAPass enrolled heads with no revision, at any age. CIHeadsToAsk lists them due
// longest first: a never-asked head is due from enrollment, another CIHeadAskAgainAfter after its
// last ask, with repository and head SHA breaking ties. Once a revision is held the
// head is not asked again. Each head waits behind those due before it, budget holds aside.
// The pass asks one after another and commits now as each head's asked_at before sending
// (markCIHeadAsked), remembering its previous nullable timestamp. The first revision can log
// ci_head_backfilled even if it arrives before the send returns. No transaction or row lock spans
// the send. The pass lists heads ciHeadsToAskAPage at a time until it uses its ask limit or
// no head is left, passing over heads held back for budget (holdsBack), so one busy installation
// keeps no other installation's heads from their asks. A held-back head is not recorded as asked;
// a later pass asks once its installation's reading allows. It answers how many asks were sent
// and how many heads it held back on its way.
//
// An ask that fails restores its previous nullable asked_at (restoreCIHeadAsk), but only while
// the row still holds this attempt's now, so a newer ask keeps its record. A successful restore
// lets the next pass ask for the head again. Unless ctx ended, the failure is logged at WARN
// with its head. A head whose asks keep failing counts among the pass line's waiting heads.
// An ask that runs out of ciHeadAskTimeout, which includes opening the bucket handle, ends the
// pass's asks: a CI store that does not answer holds the prune's goroutine for one ask's bound,
// not one per remaining head. The heads left are asked at the next pass. An installation lookup
// that runs out of time ends the pass's lookups in the same way (holdsBack), so a GitHub that does
// not answer holds the shared goroutine for one lookup's bound.
//
// A failed list, record or restore is logged at ERROR. A failed list or record ends the pass's
// asks with those already sent, without sending an ask whose record failed. A failed restore
// leaves the stored asked_at to decide when the head is due again. Each record and restore runs
// on its own context detached from ctx's end and bounded by ciHeadAskRecordTimeout, so a
// failed send, including caller cancellation, still attempts restoration. A successful ask keeps
// its pre-recorded timestamp.
func (b *CIHeadBackfill) askIntake(ctx context.Context, now time.Time) (asked, heldBack int) {
	lowByRepo := map[string]bool{}
	lookupsEnded := false
	tries := 0
	var after CIHeadAskCursor
asks:
	for tries < ciHeadAsksAPass {
		heads, next, err := CIHeadsToAsk(ctx, b.pool, now, after, ciHeadsToAskAPage)
		if err != nil {
			b.stepFailed(ctx, "list the heads to ask intake for", err)
			break
		}
		for _, head := range heads {
			if tries == ciHeadAsksAPass || ctx.Err() != nil {
				break asks
			}
			if b.holdsBack(ctx, lowByRepo, &lookupsEnded, head, now) {
				heldBack++
				continue
			}
			recordCtx, cancel := b.clock.WithTimeout(context.WithoutCancel(ctx), ciHeadAskRecordTimeout)
			previous, err := markCIHeadAsked(recordCtx, b.pool, head, now)
			cancel()
			if err != nil {
				b.logger.Error("dispatch: CI head backfill: record an ask of intake; the pass asks for no more heads and the next pass tries again",
					"repo", head.Repo, "head", head.HeadSHA, "error", err)
				break asks
			}
			tries++
			if err := b.ask(ctx, head, now); err != nil {
				restoreCtx, cancel := b.clock.WithTimeout(context.WithoutCancel(ctx), ciHeadAskRecordTimeout)
				restoreErr := restoreCIHeadAsk(restoreCtx, b.pool, head, now, previous)
				cancel()
				if restoreErr != nil {
					b.logger.Error("dispatch: CI head backfill: restore the previous record of a failed ask of intake",
						"repo", head.Repo, "head", head.HeadSHA, "error", restoreErr)
				}
				if ctx.Err() != nil {
					break asks
				}
				if errors.Is(err, context.DeadlineExceeded) {
					b.logger.Warn("dispatch: CI head backfill: ask intake for a head the copy holds no revision of; the ask ran out of time, so the pass asks for no more heads and the next pass asks again",
						"repo", head.Repo, "head", head.HeadSHA, "asks_left", ciHeadAsksAPass-tries, "error", err)
					break asks
				}
				b.logger.Warn("dispatch: CI head backfill: ask intake for a head the copy holds no revision of; the next pass asks again",
					"repo", head.Repo, "head", head.HeadSHA, "error", err)
				continue
			}
			asked++
		}
		if len(heads) < ciHeadsToAskAPage {
			break
		}
		after = next
	}
	return asked, heldBack
}

// holdsBack is whether the pass at now holds head back: whether the newest core reading of its
// repository's installation is low on budget (lowOnBudget). lowByRepo is the pass's answers by
// repository, which it fills, so a pass looks up each repository's installation once. With no
// budget (HoldBackBy), no reading of the installation, or a lookup that fails, the head is not
// held back; a failed lookup is logged at WARN with the repository, once a pass.
//
// A lookup that ran out of its bound (context.DeadlineExceeded) sets lookupsEnded, the pass's
// own, which ends the pass's lookups: GitHub did not answer, and each lookup after it could wait
// as long, holding the goroutine the pass shares with another loop's (Run) for one lookup's bound
// a repository, as an ask that runs out of time ends the pass's asks (askIntake). For the rest of
// the pass a head of a repository the pass has not looked up is not held back, as a failed lookup
// holds back nothing, and a repository already answered keeps its answer.
func (b *CIHeadBackfill) holdsBack(ctx context.Context, lowByRepo map[string]bool, lookupsEnded *bool, head CIHead, now time.Time) bool {
	if b.budget.InstallationOf == nil || b.budget.NewestCore == nil {
		return false
	}
	if low, ok := lowByRepo[head.Repo]; ok || *lookupsEnded {
		return low
	}
	low := false
	owner, name, _ := strings.Cut(head.Repo, "/")
	installation, err := b.budget.InstallationOf(ctx, owner, name)
	switch {
	case err == nil:
		core, read := b.budget.NewestCore(installation)
		low = read && lowOnBudget(core, now)
	case ctx.Err() != nil:
		// A shutdown cut the lookup short, which is no fault, and the pass stops at its next head.
	case errors.Is(err, context.DeadlineExceeded):
		*lookupsEnded = true
		b.logger.Warn("dispatch: CI head backfill: look up the installation of a repository to read its budget; the lookup ran out of time, so the pass looks up no more installations and holds back no head of a repository it has not looked up",
			"repo", head.Repo, "error", err)
	default:
		b.logger.Warn("dispatch: CI head backfill: look up the installation of a repository to read its budget; the pass holds back none of its heads",
			"repo", head.Repo, "error", err)
	}
	lowByRepo[head.Repo] = low
	return low
}

// lowOnBudget is whether core, an installation's newest core reading, holds the installation's
// heads back at now: its counter has not reset since the reading, whose reset is still ahead of
// now, and it has used more than ciHeadHoldBackAbove percent of its limit. A reading whose reset
// has passed says nothing of the counter now, and holds nothing back.
func lowOnBudget(core githubrate.Bucket, now time.Time) bool {
	return core.Reset.After(now) && core.Limit > 0 && core.Used*100 > core.Limit*ciHeadHoldBackAbove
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
