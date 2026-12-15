package delivery

// reconcile_reads_owed.go is the delivery reconcile's repair of the reads the intakes owed
// (repairOwedReads, reads_owed.go), and its count of what the pass's fallback scans, the merged-PR
// search and the two run listings, store that neither an event nor an owed read brought
// (scanRecoveries): the comparison a scan is removed on.

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// owedReadsPerPass is the most owed rows one pass reads (repairOwedReads): a read is a few requests
// (the pull request, its first commit and its commit pages, or the run and its jobs pages), so a
// pass after an outage that left many reads owed would otherwise spend the App's shared budget on
// them alone. The rows it leaves are the next pass's.
const owedReadsPerPass = 100

// owedReadRepairCaller is the caller kind of every call to GitHub the repair makes
// (githubrate.WithCaller), so the rate reading counts its calls apart from the rest of the pass.
const owedReadRepairCaller = "delivery_read_repair"

// ciFactsDropped begins the one line the delivery timeline logs, at ERROR, for each drop of a fact
// no read or write can bring any more, followed by why (logCIFactsDropped): the repair's drop of the
// jobs held for a run attempt no write stored within BackfillWindow, with no read of their run owed
// (dropExpiredHeldJobs), and the GitHub intake's acknowledgement of an envelope whose owe Postgres
// refused (Intake.notStoredHandBack). An alert on lost facts matches it, so no other line carries
// it.
const ciFactsDropped = "dispatch delivery: CI facts dropped: "

// logCIFactsDropped logs on log, at ERROR, the line of one drop of facts no read or write can bring
// any more: ciFactsDropped, then why, with attrs.
func logCIFactsDropped(log *slog.Logger, why string, attrs ...any) {
	log.Error(ciFactsDropped+why, attrs...)
}

// owedReadCounts is what one pass's repair did, as its one INFO line reports it. read counts the
// rows it read; of those, stored the rows whose read stored the fact, settled those whose read
// finished and stored none (a pull request outside the population), again those left owed for a
// later read, superseded those an owe made during the read kept as that owe wrote them, and failed
// those whose settle Postgres did not take. met counts the runs it settled unread because the
// stored run already met the owe (storedRunMeets), and failed those whose comparison Postgres did
// not answer too, which stay due. unowned counts the runs of a repository the settings no longer
// name the deploy repository, which it deletes unread.
type owedReadCounts struct {
	read, stored, settled, met, again, superseded, failed, unowned int
}

// repairOwedReads reads the delivery facts the intakes left owed, as of now, by settings
// (readOwedRows), then drops the held jobs no write can take any more (dropExpiredHeldJobs), and
// logs one INFO line of what it did: how many rows were owed as it began and how many remain as it
// ends, and its counts (owedReadCounts), with whether a rate limit ended it.
//
// It runs once in each pass, after the deploy repository's permission check and before the
// merged-PR search and the run listings (runOnce), so a fact it stores is one those scans then find
// stored and do not count as theirs alone (scanRecoveries). Its failures are its own: each is
// logged, a failed read of GitHub is noted on the pass's attempt (githubreads), and none reaches
// delivery_settings.last_error, since each row it did not finish stays owed, with its reason, for
// a later pass.
func (r *Reconcile) repairOwedReads(ctx context.Context, settings DeliverySettings, now time.Time) {
	ctx = githubrate.WithCaller(ctx, owedReadRepairCaller)
	var c owedReadCounts
	owed := countOwedReads(ctx, r.pool)
	limited := r.readOwedRows(ctx, settings, &c, now)
	r.dropExpiredHeldJobs(ctx, settings, now)
	slog.Info("dispatch delivery: read the delivery facts failed reads left owed",
		"owed", owed, "remain", countOwedReads(ctx, r.pool), "read", c.read, "stored", c.stored,
		"settled", c.settled, "met", c.met, "again", c.again, "superseded", c.superseded, "failed", c.failed, "unowned", c.unowned,
		"rate_limited", limited != nil)
}

// dropExpiredHeldJobs drops the jobs the CI intake held before BackfillWindow ago (holdRunJob) that
// no write can take any more. It first writes those whose attempt their run's row now holds
// (applyHeldJobs), since a write that stored the attempt may have stopped short of them, and keeps
// every job of a run whose read is still owed, since that read stores the attempt GitHub reports,
// whose write takes them; a failure of either leaves every held job for a later pass. What it drops
// is of an attempt no write stored within the window, with no read of its run owed: each run
// attempt of the deploy repository is named with how many jobs (logCIFactsDropped), and a run of a
// repository the settings no longer name the deploy repository is no fact of the timeline, and goes
// unnamed.
func (r *Reconcile) dropExpiredHeldJobs(ctx context.Context, settings DeliverySettings, now time.Time) {
	floor := now.Add(-BackfillWindow)
	runs, err := heldRunsBefore(ctx, r.pool, floor)
	for i := 0; err == nil && i < len(runs); i++ {
		err = applyHeldJobs(ctx, r.pool, runs[i].repo, runs[i].runID)
	}
	var dropped []heldJobsDropped
	if err == nil {
		dropped, err = dropHeldJobsBefore(ctx, r.pool, floor)
	}
	for _, held := range dropped {
		if held.repo == settings.DeployRepo {
			logCIFactsDropped(slog.Default(), "the jobs held for a run attempt no write stored within the timeline's window",
				"repo", held.repo, "run_id", held.runID, "run_attempt", held.attempt, "jobs", held.jobs)
		}
	}
	if err != nil && ctx.Err() == nil {
		slog.Warn("dispatch delivery: dropped no expired held jobs", "error", err)
		githubreads.NoteFailuref(ctx, "drop the expired held jobs: %w", err)
	}
}

// readOwedRows reads each row due at now, at most owedReadsPerPass of them, the longest due first
// (readOwedRow), and settles each by what its read found (settleOwedRead): a read that finished
// deletes the row, and one that did not keeps it for a read owedReadBackoff later with the reason
// it found. A run the stored run already meets (storedRunMeets) is settled with no read, as a read
// that finished is, and one whose comparison Postgres did not answer stays due as it is. A row an
// owe changed while it was read is left as that owe wrote it. A run of a repository the settings no
// longer name the deploy repository is no fact of the timeline, and its row is deleted unread.
// Whatever its age, a row stays owed until a read finishes it or the stored run meets it: a read
// GitHub fails, refuses or answers behind the envelope can finish later, a repository the App
// regains or a pull request labeled at last, and a row that never finishes costs a read each
// owedReadBackoffLimit. Each read that does not finish is logged at WARN with the row's owed_at, by
// which an alert sees a fact the timeline has gone without for long. A rate limit, one GitHub
// answers or one the shared ledger holds, ends the repair at the row it reached, which stays due,
// and it answers that limit; the end of ctx ends it where it stands.
func (r *Reconcile) readOwedRows(ctx context.Context, settings DeliverySettings, c *owedReadCounts, now time.Time) *githubapp.RateLimitError {
	rows, err := dueOwedReads(ctx, r.pool, now, owedReadsPerPass)
	if err != nil {
		if ctx.Err() == nil {
			slog.Warn("dispatch delivery: read no owed delivery reads", "error", err)
			githubreads.NoteFailuref(ctx, "read the owed delivery reads: %w", err)
		}
		return nil
	}
	for _, row := range rows {
		if ctx.Err() != nil {
			return nil
		}
		var (
			stored, met bool
			again       OwedReadReason
			err         error
		)
		unowned := row.subject == OwedReadRun && row.repo != settings.DeployRepo
		if unowned {
			c.unowned++
		} else if met, err = storedRunMeets(ctx, r.pool, settings.Production(), row); err != nil {
			c.failed++
			if ctx.Err() == nil {
				slog.Warn("dispatch delivery: compared no stored run with an owed read; a later pass compares it again",
					"repo", row.repo, "number", row.number, "error", err)
				githubreads.NoteFailuref(ctx, "compare the stored run %s #%d with its owed read: %w", row.repo, row.number, err)
			}
			continue
		} else if !met {
			stored, again, err = r.readOwedRow(ctx, settings, row)
			if limited, ok := githubapp.AsRateLimit(err); ok {
				slog.Warn("dispatch delivery: stopped reading owed delivery reads: rate limit",
					"repo", row.repo, "subject", row.subject, "number", row.number, "owed_at", row.owedAt, "error", err)
				return limited
			}
			if ctx.Err() != nil {
				return nil
			}
			c.read++
			if err != nil {
				if again == OwedReadFailure {
					githubreads.NoteFailure(ctx, err)
				}
				slog.Warn("dispatch delivery: an owed delivery read did not finish",
					"repo", row.repo, "subject", row.subject, "number", row.number, "reason", again, "reads", row.reads+1,
					"owed_at", row.owedAt, "delivery_guid", row.deliveryID, "error", err)
			}
		}
		held, err := settleOwedRead(ctx, r.pool, row.owedReadKey, row.state(), again, row.reads, now)
		switch {
		case err != nil:
			c.failed++
			if ctx.Err() == nil {
				slog.Warn("dispatch delivery: did not settle an owed delivery read; a later pass reads it again",
					"repo", row.repo, "subject", row.subject, "number", row.number, "error", err)
				githubreads.NoteFailuref(ctx, "settle the owed read of %s %s #%d: %w", row.subject, row.repo, row.number, err)
			}
		case !held:
			c.superseded++
		case again != "":
			c.again++
		case stored:
			c.stored++
		case met:
			c.met++
		case !unowned:
			c.settled++
		}
	}
	return nil
}

// readOwedRow reads what row names as the intake would have read it: a merge through readMerge
// under the settings in force, and a run through readDeliveryRun, as the kind it was owed as, under
// the production rule in force, held to the attempt and the completion the owing envelopes
// reported (owedRead.need). A repository name GitHub does not allow is an error that leaves nothing
// owed, since no read can have it.
func (r *Reconcile) readOwedRow(ctx context.Context, settings DeliverySettings, row owedReadRow) (bool, OwedReadReason, error) {
	owner, repo, err := refs.SplitGitHubRepo(row.repo)
	if err != nil {
		return false, "", err
	}
	if row.subject == OwedReadMerge {
		return r.attributor.readMerge(ctx, r.clock, r.pool, r.github, settings, owner, repo, row.repo, int(row.number), nil)
	}
	return readDeliveryRun(ctx, r.clock, r.pool, r.github, owner, repo, row.repo, row.runKind, settings.Production(), row.number, row.need)
}

// scanRecoveryGrace is the age under which a fact a scan alone brought is counted as lagging too
// (scanRecoveries): the intake's ack wait (intakeTuning.ackWait at production's tuning), the
// longest an envelope of it can wait for its handler before NATS hands it again. Such a fact may be
// one whose event the intake had not handled yet, so the lagging count tells the intake's lag
// apart from a loss; both are counted.
const scanRecoveryGrace = intakeMaxAckPending*intakeMessageTimeout + intakeAckLanding

// scanKind is one of the pass's fallback scans, as its counts name it (scanRecoveries).
type scanKind int

const (
	scanMergedPullRequests scanKind = iota
	scanDeployRuns
	scanPRChecksRuns
	scanKinds
)

// scanNames name the scans in the counts' line, by scanKind.
var scanNames = [scanKinds]string{"merged_pull_requests", "deploy_runs", "pr_checks_runs"}

// runScan is the scan that lists the runs of kind.
func runScan(kind DeliveryRunKind) scanKind {
	if kind == DeliveryRunKindDeploy {
		return scanDeployRuns
	}
	return scanPRChecksRuns
}

// scanTally is what one scan did in one pass: its status, skipped until it ends, then finished or
// failed, with why (reason: why it was skipped, or what failed); what it covered, the earliest start
// of the windows it read (from, zero for none), the windows it visited and the facts it examined;
// and of those, the facts it alone brought (recovered), those of them younger than
// scanRecoveryGrace (lagging), and those whose check Postgres did not answer (unknown).
type scanTally struct {
	status, reason                                 string
	from                                           time.Time
	windows, examined, recovered, lagging, unknown int64
}

// scanRecoveries counts, for one pass, what each fallback scan stored that neither an event nor an
// owed read had brought: a merged pull request of the population the merged-PR search found with no
// row stored and no read owed, and a run a listing named whose attempt, or whose completion, no
// stored row and no owed read held. Snapshot the whole window in one statement before
// writing it. An event arriving during the write, or a failed write, can overcount
// a recovery. This is conservative: the counts decide when a scan may stop.
// Each recovery log includes the fact's age. The summary distinguishes
// a failed or skipped scan from one that found nothing. The first pass of a
// deployment backfills BackfillWindow and counts what it imports; the passes after it are the
// comparison a scan is removed on. Each PR-checks run of a pull request of the deploy repository's
// own is counted, since the listener publishes no envelope of a run that names a pull request.
//
// The merged-PR search visits its installations' windows on goroutines of its own, so every
// method takes mu. A nil *scanRecoveries counts nothing.
type scanRecoveries struct {
	mu    sync.Mutex
	until time.Time
	scans [scanKinds]scanTally
}

func newScanRecoveries(until time.Time) *scanRecoveries {
	s := &scanRecoveries{until: until}
	for kind := range s.scans {
		s.scans[kind] = scanTally{status: "skipped", reason: "the pass ended before the scan ran"}
	}
	return s
}

func (s *scanRecoveries) skipAll(reason string) {
	for kind := range scanKinds {
		s.skip(kind, reason)
	}
}

func (s *scanRecoveries) skip(scan scanKind, reason string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.scans[scan].status, s.scans[scan].reason = "skipped", reason
}

func (s *scanRecoveries) finish(scan scanKind, err error) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err != nil {
		s.scans[scan].status, s.scans[scan].reason = "failed", err.Error()
		return
	}
	s.scans[scan].status, s.scans[scan].reason = "finished", ""
}

func (s *scanRecoveries) reads(scan scanKind, since time.Time) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if from := s.scans[scan].from; from.IsZero() || since.Before(from) {
		s.scans[scan].from = since
	}
}

func (s *scanRecoveries) visited(scan scanKind, facts int) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.scans[scan].windows++
	s.scans[scan].examined += int64(facts)
}

// The boolean array follows the listing order, including repeated IDs. A
// failed comparison makes every visited fact unknown, not a zero recovery.
type scanWindow struct {
	finds *scanRecoveries
	kind  scanKind
	alone []bool
	err   error
}

func (s *scanRecoveries) mergeWindow(ctx context.Context, q store.Queryer, repos []string, numbers []int) scanWindow {
	w := scanWindow{finds: s, kind: scanMergedPullRequests}
	if s != nil && len(repos) > 0 {
		w.err = q.QueryRow(ctx, `
			select array(
				select not exists (select 1 from delivery_pull_requests p where p.repo = x.repo and p.number = x.number)
					and not exists (select 1 from delivery_reads_owed o where o.repo = x.repo and o.subject = 'merge' and o.number = x.number)
				from unnest($1::text[], $2::bigint[]) with ordinality as x(repo, number, pos)
				order by x.pos)`, repos, numbers).Scan(&w.alone)
	}
	return w
}

func (s *scanRecoveries) runWindow(ctx context.Context, q store.Queryer, repo string, kind DeliveryRunKind, runs []FetchedRun) scanWindow {
	w := scanWindow{finds: s, kind: runScan(kind)}
	if s == nil || len(runs) == 0 {
		return w
	}
	ids := make([]int64, len(runs))
	attempts := make([]*int, len(runs))
	completed := make([]bool, len(runs))
	for i := range runs {
		ids[i], attempts[i], completed[i] = runs[i].RunID, runs[i].RunAttempt, runs[i].CompletedAt != nil
	}
	w.err = q.QueryRow(ctx, `
		select array(
			select not exists (
					select 1 from delivery_runs r
					where r.repo = $1 and r.run_id = x.id and r.run_attempt is not distinct from x.attempt
						and (r.completed_at is not null or not x.completed))
				and not exists (select 1 from delivery_reads_owed o where o.repo = $1 and o.subject = 'run' and o.number = x.id)
			from unnest($2::bigint[], $3::integer[], $4::boolean[]) with ordinality as x(id, attempt, completed, pos)
			order by x.pos)`, repo, ids, attempts, completed).Scan(&w.alone)
	return w
}

func (w scanWindow) noteRun(i int, repoFull string, run FetchedRun) {
	at := run.StartedAt
	if run.CompletedAt != nil {
		at = *run.CompletedAt
	}
	w.note(i, at, "repo", repoFull, "run_id", run.RunID, "run_attempt", attemptText(run.RunAttempt),
		"completed", run.CompletedAt != nil)
}

func (w scanWindow) note(i int, at time.Time, fields ...any) {
	if w.finds == nil {
		return
	}
	s, scan, err := w.finds, w.kind, w.err
	alone := err == nil && w.alone[i]
	age := s.until.Sub(at)
	s.mu.Lock()
	tally := &s.scans[scan]
	switch {
	case err != nil:
		tally.unknown++
	case alone:
		tally.recovered++
		if age < scanRecoveryGrace {
			tally.lagging++
		}
	}
	s.mu.Unlock()
	switch {
	case err != nil:
		slog.Warn("dispatch delivery: read no record of whether an event brought a fact a scan found",
			append([]any{"scan", scanNames[scan], "error", err}, fields...)...)
	case alone:
		slog.Info("dispatch delivery: a scan stored a fact no event or owed read brought",
			append([]any{"scan", scanNames[scan], "at", at, "age", age.Round(time.Second).String(), "lagging", age < scanRecoveryGrace}, fields...)...)
	}
}

func (s *scanRecoveries) log() {
	s.mu.Lock()
	defer s.mu.Unlock()
	attrs := []any{"until", s.until}
	for kind, tally := range s.scans {
		var from any = "none"
		if !tally.from.IsZero() {
			from = tally.from
		}
		attrs = append(attrs, slog.Group(scanNames[kind],
			"status", tally.status, "reason", tally.reason, "from", from, "windows", tally.windows, "examined", tally.examined,
			"recovered", tally.recovered, "lagging", tally.lagging, "unknown", tally.unknown))
	}
	slog.Info("dispatch delivery: what the scans stored that no event or owed read brought", attrs...)
}
