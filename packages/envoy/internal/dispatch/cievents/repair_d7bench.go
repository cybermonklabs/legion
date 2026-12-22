package cievents

// Scratch, not for merge (INFRA-3663, plan D7's bounded-marks benchmark): where the benchmark has
// installed the candidate (ci-repair-sim d7bench: ci_repair_dirty, ci_repair_head_needs and
// ci_repair_refresh), a pass refreshes the marked heads and reads its gave-up and due needs from the
// cache, all in one REPEATABLE READ transaction, then reads as every pass does. It records each
// pass's start, refresh and due times to ci_repair_bench_passes, so the benchmark can time real
// Dispatch from a pass's start to its first GitHub send.

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
)

// candidateK is the most marks one pass consumes.
const candidateK = 200000

// candidateFilter keeps the cache's rows at member heads and leaves out any head that holds a
// visible mark the pass did not consume.
const candidateFilter = `ci_repair_member(n.class, n.repo_lower, n.head_sha)
				and (exists (select 1 from ci_repair_pass_heads p where p.repo = n.repo_lower and p.head_sha = n.head_sha)
					or not exists (select 1 from ci_repair_dirty x where x.repo_lower = n.repo_lower and x.head_sha = n.head_sha))`

// repairQuerier is a pool or a transaction.
type repairQuerier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// CandidateQueries are dueNeedsSQL and gaveUpSQL over the cache.
func CandidateQueries() (due, gaveUp string, err error) {
	swap := func(query, from, to string) (string, error) {
		if strings.Count(query, from) != 1 {
			return "", fmt.Errorf("the query does not hold %q once", from)
		}
		return strings.Replace(query, from, to, 1), nil
	}
	due, err = swap(dueNeedsSQL, "from ci_repair_needs n\n\t\t\twhere n.gave_up_at is null or n.gave_up_at > $5",
		"from ci_repair_head_needs n\n\t\t\twhere coalesce(n.gave_up_at, 'infinity'::timestamptz) > $5\n\t\t\t\tand "+candidateFilter)
	if err != nil {
		return "", "", err
	}
	gaveUp, err = swap(gaveUpSQL, "from ci_repair_needs n\n\t\twhere n.gave_up_at <= $1",
		"from ci_repair_head_needs n\n\t\twhere n.gave_up_at <= $1\n\t\t\t\tand "+candidateFilter)
	return due, gaveUp, err
}

// candidateInstalled is whether the benchmark installed the candidate.
func (s *RepairStep) candidateInstalled(ctx context.Context) bool {
	var installed bool
	err := s.Pool.QueryRow(ctx, `select to_regprocedure('ci_repair_refresh(integer)') is not null`).Scan(&installed)
	return err == nil && installed
}

// runCandidate is one pass over the candidate's cache.
func (s *RepairStep) runCandidate(ctx, reads context.Context, start time.Time) {
	began := time.Now().UTC()
	dueQuery, gaveUpQuery, err := CandidateQueries()
	if err != nil {
		s.log().Error("dispatch ci repair: candidate queries", "error", err)
		return
	}
	tx, err := s.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		s.log().Error("dispatch ci repair: candidate transaction", "error", err)
		return
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	var stats string
	if err := tx.QueryRow(ctx, `select ci_repair_refresh($1)::text`, candidateK).Scan(&stats); err != nil {
		s.log().Error("dispatch ci repair: candidate refresh", "error", err)
		return
	}
	refreshed := time.Now().UTC()
	if err := s.noteGaveUpFrom(ctx, tx, gaveUpQuery, start); err != nil {
		s.log().Error("dispatch ci repair: read the needs that gave up", "error", err)
	}
	cutoff, ok, err := s.cutoff(ctx, start)
	if err != nil || !ok {
		if commitErr := tx.Commit(ctx); commitErr != nil {
			s.log().Error("dispatch ci repair: candidate commit", "error", commitErr)
		}
		s.log().Warn("dispatch ci repair: the intake is stuck, holds no position or cannot be read; nothing is read this pass", "error", err)
		return
	}
	rows, err := tx.Query(ctx, dueQuery, s.Waits.W.Microseconds(), s.Waits.G.Microseconds(), s.Waits.GJob.Microseconds(), cutoff, start,
		longestWait.Microseconds(), cutoff.Add(-contracts.GitHubCICopyTTL))
	if err != nil {
		s.log().Error("dispatch ci repair: read the needs", "error", err)
		return
	}
	due, err := collectOwed(rows)
	if err != nil {
		s.log().Error("dispatch ci repair: read the needs", "error", err)
		return
	}
	dueAt := time.Now().UTC()
	if err := tx.Commit(ctx); err != nil {
		s.log().Error("dispatch ci repair: candidate commit", "error", err)
		return
	}
	if _, err := s.Pool.Exec(ctx, `insert into ci_repair_bench_passes (started_at, refreshed_at, due_at, due, refresh)
		select $1, $2, $3, $4, $5 where to_regclass('ci_repair_bench_passes') is not null`, began, refreshed, dueAt, len(due), stats); err != nil {
		s.log().Warn("dispatch ci repair: record the candidate pass", "error", err)
	}
	s.log().Info("dispatch ci repair: candidate pass", "started", began, "refresh", stats,
		"refresh_ms", refreshed.Sub(began).Milliseconds(), "due_ms", dueAt.Sub(refreshed).Milliseconds(), "due", len(due))
	s.readDue(ctx, reads, cutoff, start, due)
}
