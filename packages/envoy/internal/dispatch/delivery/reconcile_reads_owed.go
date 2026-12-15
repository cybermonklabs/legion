package delivery

// reconcile_reads_owed.go is the delivery reconcile's repair of the reads the GitHub intake owed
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

// owedReadCounts is what one pass's repair did, as its one INFO line reports it. read counts the
// rows it read; of those, stored the rows whose read stored the fact, settled those whose read
// finished and stored none (a pull request outside the population), again those left owed for a
// later read, superseded those an owe made during the read kept as that owe wrote them, and failed
// those whose settle Postgres did not take. unowned counts the runs of a repository the settings
// no longer name the deploy repository, which it deletes unread, and expired the rows it dropped
// past BackfillWindow.
type owedReadCounts struct {
	read, stored, settled, again, superseded, failed, unowned, expired int
}

// repairOwedReads reads the delivery facts failed reads of the intake left owed, as of now, by
// settings, and logs one INFO line of what it did: how many rows were owed as it began and how many
// remain as it ends, and its counts (owedReadCounts), with whether a rate limit ended it.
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
	r.dropExpiredOwedReads(ctx, &c, now)
	limited := r.readOwedRows(ctx, settings, &c, now)
	slog.Info("dispatch delivery: read the delivery facts failed reads left owed",
		"owed", owed, "remain", countOwedReads(ctx, r.pool), "expired", c.expired, "read", c.read, "stored", c.stored,
		"settled", c.settled, "again", c.again, "superseded", c.superseded, "failed", c.failed, "unowned", c.unowned,
		"rate_limited", limited != nil)
}

// dropExpiredOwedReads deletes each row first owed before BackfillWindow ago, past the window the
// timeline shows, and names each at ERROR, since no read finished the fact it was owed for.
func (r *Reconcile) dropExpiredOwedReads(ctx context.Context, c *owedReadCounts, now time.Time) {
	dropped, err := dropOwedReadsBefore(ctx, r.pool, now.Add(-BackfillWindow))
	for _, row := range dropped {
		slog.Error("dispatch delivery: dropped an owed read no read finished within the timeline's window",
			"repo", row.repo, "subject", row.subject, "number", row.number, "reason", row.reason, "reads", row.reads,
			"owed_at", row.owedAt, "last_owed_at", row.lastOwedAt, "delivery_guid", row.deliveryID,
			"run_attempt", attemptText(row.need.attempt), "completed", row.need.completed)
	}
	c.expired += len(dropped)
	if err != nil && ctx.Err() == nil {
		slog.Warn("dispatch delivery: dropped no expired owed delivery reads", "error", err)
		githubreads.NoteFailuref(ctx, "drop the expired owed delivery reads: %w", err)
	}
}

// readOwedRows reads each row due at now, at most owedReadsPerPass of them, the longest due first
// (readOwedRow), and settles each by what its read found (settleOwedRead): a read that finished
// deletes the row, and one that did not keeps it for a read owedReadBackoff later with the reason
// it found. A row an owe changed while it was read is left as that owe wrote it. A run of a
// repository the settings no longer name the deploy repository is no fact of the timeline, and its
// row is deleted unread. A rate limit, one GitHub answers or one the shared ledger holds, ends the
// repair at the row it reached, which stays due, and it answers that limit; the end of ctx ends it
// where it stands.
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
			stored bool
			again  OwedReadReason
		)
		unowned := row.subject == OwedReadRun && row.repo != settings.DeployRepo
		if unowned {
			c.unowned++
		} else {
			var err error
			stored, again, err = r.readOwedRow(ctx, settings, row)
			if limited, ok := githubapp.AsRateLimit(err); ok {
				slog.Warn("dispatch delivery: stopped reading owed delivery reads: rate limit",
					"repo", row.repo, "subject", row.subject, "number", row.number, "error", err)
				r.advanceUnsettled(ctx, row, now)
				return limited
			}
			if ctx.Err() != nil {
				r.advanceUnsettled(ctx, row, now)
				return nil
			}
			c.read++
			if err != nil {
				if again == OwedReadFailure {
					githubreads.NoteFailure(ctx, err)
				}
				slog.Warn("dispatch delivery: an owed delivery read did not finish",
					"repo", row.repo, "subject", row.subject, "number", row.number, "reason", again, "reads", row.reads+1,
					"delivery_guid", row.deliveryID, "error", err)
			}
		}
		held, err := settleOwedRead(ctx, r.pool, row.owedReadKey, row.state(), again, row.reads, now)
		switch {
		case err != nil:
			c.failed++
			r.advanceUnsettled(ctx, row, now)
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
		case !unowned:
			c.settled++
		}
	}
	return nil
}

// advanceUnsettled advances row's obligation to the stored run where the read the pass stopped on,
// at a rate limit or as it was cancelled, or whose settling failed, as one a cancellation cut
// short, stored a later version before it stopped (advanceOwedRun), on a context that ctx's end
// does not end: the pass leaves the row unsettled, and the re-run it stored would otherwise keep
// the row's old obligation and age.
func (r *Reconcile) advanceUnsettled(ctx context.Context, row owedReadRow, now time.Time) {
	advanceCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), owedReadWriteTimeout)
	defer cancel()
	if err := advanceOwedRun(advanceCtx, r.pool, row.owedReadKey, now); err != nil {
		slog.Warn("dispatch delivery: did not advance an owed read to the stored run; it stays owed as it was",
			"repo", row.repo, "subject", row.subject, "number", row.number, "error", err)
	}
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
// scanRecoveryGrace (lagging), and those whose check Postgres did not answer (unknown). The
// merged-PR search also counts the stored rows it deleted, finding the pull request outside the
// population, while no read of it was owed (removed). A run scan also counts the concluded runs
// whose jobs it read because no final listing covered the stored ones (jobsRead), the runs among
// them whose job rows its read inserted or changed while no read of the run was owed
// (jobsRecovered), and those whose owed read Postgres did not answer (jobsUnknown).
type scanTally struct {
	status, reason                                          string
	from                                                    time.Time
	windows, examined, recovered, lagging, unknown, removed int64
	jobsRead, jobsRecovered, jobsUnknown                    int64
}

// scanRecoveries counts, for one pass, what each fallback scan stored or removed that neither an
// event nor an owed read had brought: a merged pull request of the population the merged-PR search
// found with no row stored and no read owed, a stored row of a pull request the search found outside
// the population with no read owed, which it deleted, a run a listing named whose attempt, or whose
// completion, no stored row and no owed read held, and the job rows of a run a listing named that
// its read inserted or changed while no read of the run was owed. Each window is checked in one
// statement before any of it is written, so an event that lands during the write, or a write that
// fails and is counted again at the pass that stores it, counts a fact the scan did not alone
// bring: the counts err high. They
// do not tell a job fact an event would have brought later from one it never would: a run whose
// event stored its row and whose jobs no read stored is counted where the scan stores them. Each
// recovery log includes the fact's age. The summary distinguishes a failed or skipped scan from one
// that found nothing. The first pass of a deployment backfills BackfillWindow and counts what it
// imports; the passes after it are the comparison a scan is removed on. Each PR-checks run of a pull
// request of the deploy repository's own is counted, since the listener publishes no envelope of a
// run that names a pull request.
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

// The boolean arrays follow the listing order, including repeated IDs: alone, whether the fact is
// one no stored row and no owed read held, and unowed, for a run, whether no read of it was owed. A
// failed comparison makes every visited fact unknown, not a zero recovery.
type scanWindow struct {
	finds         *scanRecoveries
	kind          scanKind
	alone, unowed []bool
	err           error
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
			order by x.pos),
		array(
			select not exists (select 1 from delivery_reads_owed o where o.repo = $1 and o.subject = 'run' and o.number = x.id)
			from unnest($2::bigint[]) with ordinality as x(id, pos)
			order by x.pos)`, repo, ids, attempts, completed).Scan(&w.alone, &w.unowed)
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

// noteJobs counts the read of the jobs of run, the window's i-th, which reconcileRun made because no
// final listing covered the stored ones, and whose write inserted or changed changed job rows.
func (w scanWindow) noteJobs(i int, repoFull string, run FetchedRun, changed int64) {
	if w.finds == nil {
		return
	}
	s, scan := w.finds, w.kind
	unknown := w.err != nil && changed > 0
	recovered := w.err == nil && changed > 0 && w.unowed[i]
	s.mu.Lock()
	tally := &s.scans[scan]
	tally.jobsRead++
	switch {
	case unknown:
		tally.jobsUnknown++
	case recovered:
		tally.jobsRecovered++
	}
	s.mu.Unlock()
	if recovered {
		slog.Info("dispatch delivery: a scan stored jobs no event or owed read brought",
			"scan", scanNames[scan], "repo", repoFull, "run_id", run.RunID, "run_attempt", attemptText(run.RunAttempt), "jobs_changed", changed)
	}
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

// noteRemoval counts the merged-PR search's deletion of a pull request it found outside the
// population, where its delete's transaction removed a row while no read of it was owed
// (deletePullRequestAsRead): a row a read that began before the search inserted after the
// window's check is counted too, as the check, made before the insert, could not.
func (w scanWindow) noteRemoval(removed bool, at time.Time, fields ...any) {
	if w.finds == nil || !removed {
		return
	}
	s, scan := w.finds, w.kind
	s.mu.Lock()
	s.scans[scan].removed++
	s.mu.Unlock()
	slog.Info("dispatch delivery: a scan removed a row no event or owed read removed",
		append([]any{"scan", scanNames[scan], "at", at}, fields...)...)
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
			"recovered", tally.recovered, "lagging", tally.lagging, "unknown", tally.unknown, "removed", tally.removed,
			"jobs_read", tally.jobsRead, "jobs_recovered", tally.jobsRecovered, "jobs_unknown", tally.jobsUnknown))
	}
	slog.Info("dispatch delivery: what the scans stored that no event or owed read brought", attrs...)
}
