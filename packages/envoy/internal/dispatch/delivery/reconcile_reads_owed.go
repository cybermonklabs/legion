package delivery

// reconcile_reads_owed.go is the delivery reconcile's repair of the reads the GitHub intake owed
// (repairOwedReads, reads_owed.go), and its count of what the pass's fallback scans, the merged-PR
// search and the two run listings, store that neither an event nor an owed read brought
// (scanRecoveries): the comparison a scan is removed on.

import (
	"context"
	"log/slog"
	"sync/atomic"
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
		attempt := int64(0)
		if row.runAttempt != nil {
			attempt = *row.runAttempt
		}
		slog.Error("dispatch delivery: dropped an owed read no read finished within the timeline's window",
			"repo", row.repo, "subject", row.subject, "number", row.number, "reason", row.reason, "reads", row.reads,
			"owed_at", row.owedAt, "last_owed_at", row.lastOwedAt, "delivery_guid", row.deliveryID, "run_attempt", attempt)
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
					"delivery_guid", row.deliveryID, "error", err)
			}
		}
		held, err := settleOwedRead(ctx, r.pool, row.owedReadKey, row.revision, again, row.reads, now)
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
		case !unowned:
			c.settled++
		}
	}
	return nil
}

// readOwedRow reads what row names as the intake would have read it: a merge through readMerge
// under the settings in force, and a run through readDeliveryRun, as the kind it was owed as, under
// the production rule in force, held to the completion an owing envelope reported. A repository
// name GitHub does not allow is an error that leaves nothing owed, since no read can have it.
func (r *Reconcile) readOwedRow(ctx context.Context, settings DeliverySettings, row owedReadRow) (bool, OwedReadReason, error) {
	owner, repo, err := refs.SplitGitHubRepo(row.repo)
	if err != nil {
		return false, "", err
	}
	if row.subject == OwedReadMerge {
		return r.attributor.readMerge(ctx, r.clock, r.pool, r.github, settings, owner, repo, row.repo, int(row.number), nil)
	}
	return readDeliveryRun(ctx, r.clock, r.pool, r.github, owner, repo, row.repo, row.runKind, settings.Production(), row.number, row.completed)
}

// scanRecoveryGrace is how old a fact a scan stores must be before the scan counts it as one no
// event brought: the intake's ack wait (intakeTuning.ackWait at production's tuning), the longest
// an envelope of it can wait for its handler before NATS hands it again. A younger fact may be one
// whose event the intake has not handled yet.
const scanRecoveryGrace = intakeMaxAckPending*intakeMessageTimeout + intakeAckLanding

// scanRecoveries counts, for one pass, the facts its fallback scans stored that neither an event
// nor an owed read had brought: a merged pull request of the population the merged-PR search found
// with no row stored and no read owed, and a run a listing named whose attempt, or whose
// completion, no stored row and no owed read held. Only a fact older than scanRecoveryGrace is
// counted. unknown counts the facts whose check Postgres did not answer, so a count it could not
// make never reads as none. A pass logs the counts once (log) and each fact as it is counted, so
// a comparison over days names each fact the scans alone brought before a scan is removed. The
// first pass of a deployment backfills BackfillWindow and counts what it imports; the passes after
// it are the comparison. Each PR-checks run of a pull request of the deploy repository's own is
// counted, since the listener publishes no envelope of a run that names a pull request.
type scanRecoveries struct {
	merges, deployRuns, prChecksRuns, unknown atomic.Int64
}

// noteMerge counts a merged pull request of the population the merged-PR search is about to store
// (scanRecoveries), merged at mergedAt, with now the pass's moment. A nil s counts nothing.
func (s *scanRecoveries) noteMerge(ctx context.Context, q store.Queryer, repoFull string, number int, mergedAt, now time.Time) {
	if s == nil || mergedAt.After(now.Add(-scanRecoveryGrace)) {
		return
	}
	var alone bool
	if err := q.QueryRow(ctx, `
		select not exists (select 1 from delivery_pull_requests where repo = $1 and number = $2)
			and not exists (select 1 from delivery_reads_owed where repo = $1 and subject = 'merge' and number = $2)`,
		repoFull, number).Scan(&alone); err != nil {
		s.unknown.Add(1)
		slog.Warn("dispatch delivery: read no record of whether an event brought a merge the scan found", "repo", repoFull, "number", number, "error", err)
		return
	}
	if alone {
		s.merges.Add(1)
		slog.Info("dispatch delivery: a scan stored a fact no event or owed read brought",
			"scan", "merged_pull_requests", "repo", repoFull, "number", number, "merged_at", mergedAt)
	}
}

// noteRun counts a run of kind a run listing is about to store (scanRecoveries), with now the
// pass's moment: its completion, or its start while it runs, is the fact's time. A nil s counts
// nothing.
func (s *scanRecoveries) noteRun(ctx context.Context, q store.Queryer, repoFull string, kind DeliveryRunKind, run FetchedRun, now time.Time) {
	if s == nil {
		return
	}
	at := run.StartedAt
	if run.CompletedAt != nil {
		at = *run.CompletedAt
	}
	if at.After(now.Add(-scanRecoveryGrace)) {
		return
	}
	var alone bool
	if err := q.QueryRow(ctx, `
		select not exists (
				select 1 from delivery_runs
				where repo = $1 and run_id = $2 and run_attempt is not distinct from $3 and (completed_at is not null or not $4))
			and not exists (select 1 from delivery_reads_owed where repo = $1 and subject = 'run' and number = $2)`,
		repoFull, run.RunID, run.RunAttempt, run.CompletedAt != nil).Scan(&alone); err != nil {
		s.unknown.Add(1)
		slog.Warn("dispatch delivery: read no record of whether an event brought a run the scan listed", "repo", repoFull, "run_id", run.RunID, "error", err)
		return
	}
	if !alone {
		return
	}
	scan := "deploy_runs"
	if kind == DeliveryRunKindDeploy {
		s.deployRuns.Add(1)
	} else {
		scan = "pr_checks_runs"
		s.prChecksRuns.Add(1)
	}
	attempt := 0
	if run.RunAttempt != nil {
		attempt = *run.RunAttempt
	}
	slog.Info("dispatch delivery: a scan stored a fact no event or owed read brought",
		"scan", scan, "repo", repoFull, "run_id", run.RunID, "run_attempt", attempt, "completed", run.CompletedAt != nil, "at", at)
}

// log writes the pass's one line of the counts.
func (s *scanRecoveries) log() {
	slog.Info("dispatch delivery: what the scans stored that no event or owed read brought",
		"merged_pull_requests", s.merges.Load(), "deploy_runs", s.deployRuns.Load(), "pr_checks_runs", s.prChecksRuns.Load(),
		"unknown", s.unknown.Load())
}
