package cievents

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/lanerepair"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	frontierMarkLimit = 200_000
	frontierPageSize  = 128
)

// Some reasons have a later quiet gate than their due time. ready_at controls admission;
// due, not ready_at, still controls the order once a reason is admitted. Apply both
// winners before LIMIT: a locally first reason or quiet object need not win globally.
const frontierEligible = `n.live and n.ready_at <= $1
	and ci_repair_frontier_eligible(n, $1, $2, $3)`

const frontierWinners = `and ci_repair_frontier_object_wins(n, $1, $2, $3)
	and (n.need <> 9 or not exists (select 1 from ci_repair_frontier q
		where q.live and q.need = 9 and q.ready_at <= $1
			and (q.repo_lower, q.head_sha) = (n.repo_lower, n.head_sha)
			and (not q.can_hold, q.retry, q.due, q.sort_key, q.id) <
				(not n.can_hold, n.retry, n.due, n.sort_key, n.id)
			and ci_repair_frontier_eligible(q, $1, $2, $3)
			and ci_repair_frontier_object_wins(q, $1, $2, $3)))`

const frontierColumns = `select n.kind, n.object_id, n.object_name, n.repo, n.head_sha, n.suite_id, n.attempt,
	n.need, n.origin, n.due, not n.retry, n.can_hold, n.requests, n.sort_key, n.id from ci_repair_frontier n where `

const frontierAfter = ` and (n.retry, n.due, n.need, n.sort_key, n.id) >
	($5::boolean, $6::timestamptz, $7::integer, $8::text collate "C", $9::bigint)`

const frontierOrder = ` order by n.retry, n.due, n.need, n.sort_key, n.id limit $4`

// Give-up housekeeping can walk retained history, but never projects unselected
// dirty heads. Only current reasons in this snapshot can generate a new give-up.
const frontierGiveUps = `select distinct on (n.kind, n.repo_lower, n.head_sha, n.object_id, n.object_name, n.attempt)
		n.kind, n.repo, n.head_sha, n.object_id, n.object_name, n.attempt, n.need, n.origin, n.gave_up_at,
		coalesce(n.read_at, n.gave_up_at), n.can_hold,
		exists (select 1 from pull_request_heads h
			where lower(h.repo) = n.repo_lower and h.head_sha = n.head_sha and h.state = 'open')
	from ci_repair_frontier n where not n.live and n.gave_up_at <= $1
		and ci_repair_frontier_head_ready(n.repo_lower, n.head_sha)
		and ci_repair_frontier_member(n.need, n.repo_lower, n.head_sha)
	order by n.kind, n.repo_lower, n.head_sha, n.object_id, n.object_name, n.attempt, n.gave_up_at`

type frontierRow struct {
	owed
	key string
	id  int64
}

type frontierSnapshot struct {
	tx     pgx.Tx
	cutoff time.Time
	now    time.Time
}

func (f frontierSnapshot) page(ctx context.Context, after *frontierRow, limit int, winners bool) ([]frontierRow, error) {
	args := []any{f.cutoff, f.now, f.cutoff.Add(-contracts.GitHubCICopyTTL), limit}
	query := frontierColumns + frontierEligible
	if winners {
		query += " " + frontierWinners
	}
	if after != nil {
		query += frontierAfter
		args = append(args, !after.neverRead, after.due, after.need, after.key, after.id)
	}
	return collect(ctx, f.tx, query+frontierOrder, func(n *frontierRow) []any {
		return []any{&n.object.Kind, &n.object.ID, &n.object.Name, &n.object.Repo, &n.object.HeadSHA,
			&n.suiteID, &n.object.Attempt, &n.need, &n.origin, &n.due, &n.neverRead, &n.canHold, &n.requests, &n.key, &n.id}
	}, args...)
}

// frontierPrefix spends the ordinary prefix before skipping objects also proved by receipts.
// The first winner that cannot fit ends the prefix even when a later winner would fit.
func (f frontierSnapshot) prefix(ctx context.Context, budget, pageSize int) (chosen []owed, pages int, err error) {
	var after *frontierRow
	for budget > 0 {
		// Each object costs at least one request; no page needs more rows than the remaining budget.
		limit := min(budget, pageSize)
		rows, err := f.page(ctx, after, limit, true)
		pages++
		if err != nil {
			return nil, pages, err
		}
		for _, row := range rows {
			row.requests = min(max(row.requests, 1), maxListingPages)
			if row.requests > budget {
				return chosen, pages, nil
			}
			chosen = append(chosen, row.owed)
			budget -= row.requests
		}
		if len(rows) < limit {
			break
		}
		after = &rows[len(rows)-1]
	}
	return chosen, pages, nil
}

func configureFrontier(ctx context.Context, tx pgx.Tx, waits Waits, now time.Time) error {
	_, err := tx.Exec(ctx, `select ci_repair_frontier_configure($1, $2, $3, $4, $5)`,
		waits.W.Microseconds(), waits.G.Microseconds(), waits.GJob.Microseconds(), longestWait.Microseconds(), now)
	return err
}

func refreshFrontier(ctx context.Context, tx pgx.Tx, limit int, now time.Time) (int64, error) {
	var marks int64
	err := tx.QueryRow(ctx, `select ci_repair_frontier_refresh($1, $2)`, limit, now).Scan(&marks)
	return marks, err
}

func beginFrontier(ctx context.Context, pool *store.Pool) (pgx.Tx, error) {
	return pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
}

func (s *RepairStep) frontierGiveUpReport(ctx context.Context, tx pgx.Tx, now time.Time, complete bool) (giveUpReport, error) {
	// A history query failure must not abort otherwise valid repair selection.
	history, err := tx.Begin(ctx)
	if err != nil {
		return giveUpReport{}, err
	}
	defer history.Rollback(context.WithoutCancel(ctx))
	report, err := s.collectGiveUps(ctx, history, now, frontierGiveUps, complete)
	if err != nil {
		return giveUpReport{}, err
	}
	return report, history.Commit(ctx)
}

func (s *RepairStep) runFrontier(ctx, reads context.Context, began, now time.Time) (runErr error) {
	passID := strconv.FormatInt(began.UnixNano(), 10)
	defer func() {
		finished := time.Now().UTC()
		s.log().Info("dispatch ci repair: frontier finished", "pass_id", passID, "finished_at", finished.Format(time.RFC3339Nano),
			"elapsed_ms", float64(finished.Sub(began))/float64(time.Millisecond), "error", runErr)
	}()
	var tx pgx.Tx
	defer func() {
		if tx != nil {
			_ = tx.Rollback(context.WithoutCancel(ctx))
		}
	}()
	var (
		pending              uint64
		exists, pendingMarks bool
		cutoffErr, err       error
		marks                int64
		batches              int
	)
	refreshStarted := time.Now().UTC()
	for {
		// Read broker pending before the snapshot that can select. A report
		// obtained after refresh could pair zero pending with an old position.
		pending, exists, cutoffErr = s.Publisher.Pending(ctx)
		tx, err = beginFrontier(ctx, s.Pool)
		if err != nil {
			return fmt.Errorf("start repair snapshot: %w", err)
		}
		if err := configureFrontier(ctx, tx, s.Waits, now); err != nil {
			return fmt.Errorf("configure repair waits: %w", err)
		}
		consumed, err := refreshFrontier(ctx, tx, frontierMarkLimit-int(marks), now)
		if err != nil {
			return fmt.Errorf("refresh repair frontier after %d committed marks: %w", marks, err)
		}
		marks += consumed
		batches++
		if err := tx.QueryRow(ctx, `select exists (select 1 from ci_repair_dirty)`).Scan(&pendingMarks); err != nil {
			return fmt.Errorf("test for pending repair marks: %w", err)
		}
		if !pendingMarks || marks >= frontierMarkLimit || consumed == 0 {
			break // Select and read live predicates in this final refresh snapshot.
		}
		// The per-transaction distinct-head cap stopped the prefix. Commit
		// its progress instead of spending the whole pass in one projection.
		if err := tx.Commit(ctx); err != nil {
			return fmt.Errorf("commit bounded repair refresh: %w", err)
		}
		tx = nil
	}
	refreshed := time.Now().UTC()
	var cutoff time.Time
	var valid bool
	if cutoffErr == nil && exists {
		cutoff, valid, cutoffErr = repairCutoff(ctx, tx, now, pending)
	}
	var (
		debts                        map[lanerepair.Object]receiptDebt
		through                      int64
		chosen                       []owed
		pages                        int
		selectionStarted, selectedAt time.Time
	)
	if valid {
		debts, through, err = s.expiredReceiptNeeds(ctx, tx, cutoff, now)
		if err != nil {
			s.log().Error("dispatch ci repair: prove the receipt's copy left the stream", "error", err)
		}
		selectionStarted = time.Now().UTC()
		f := frontierSnapshot{tx, cutoff, now}
		chosen, pages, err = f.prefix(ctx, s.readsPerPass()-len(debts), frontierPageSize)
		if err != nil {
			return fmt.Errorf("select repair frontier: %w", err)
		}
		selectedAt = time.Now().UTC()
	}
	giveUpStarted := time.Now().UTC()
	report, historyErr := s.frontierGiveUpReport(ctx, tx, now, !pendingMarks)
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit repair selection: %w", err)
	}
	if historyErr == nil {
		historyErr = s.applyGiveUps(ctx, report)
	}
	if historyErr != nil {
		s.log().Error("dispatch ci repair: record the needs that gave up", "error", historyErr)
	}
	preSend := time.Now().UTC()
	s.log().Info("dispatch ci repair: give-up snapshot", "pass_id", passID, "complete", historyErr == nil && report.complete,
		"pending_marks_present", pendingMarks, "started_at", giveUpStarted.Format(time.RFC3339Nano),
		"finished_at", preSend.Format(time.RFC3339Nano))
	if cutoffErr != nil {
		return fmt.Errorf("read the intake's position: %w", cutoffErr)
	}
	if !valid {
		s.log().Warn("dispatch ci repair: the intake is stuck or holds no position; nothing is read this pass")
		return nil
	}
	s.log().Info("dispatch ci repair: frontier selected", "pass_id", passID,
		"started_at", began.Format(time.RFC3339Nano), "refresh_started_at", refreshStarted.Format(time.RFC3339Nano),
		"refreshed_at", refreshed.Format(time.RFC3339Nano), "selection_started_at", selectionStarted.Format(time.RFC3339Nano),
		"selected_at", selectedAt.Format(time.RFC3339Nano), "cutoff", cutoff.Format(time.RFC3339Nano),
		"now", now.Format(time.RFC3339Nano), "selected", len(chosen), "pages", pages,
		"marks", marks, "refresh_batches", batches, "pending_marks_present", pendingMarks, "receipt_debts", len(debts),
		"pre_send_at", preSend.Format(time.RFC3339Nano),
		"pre_send_ms", float64(preSend.Sub(began))/float64(time.Millisecond))
	for object, debt := range debts {
		if ctx.Err() != nil {
			break
		}
		s.logFrontierSend(passID, debt.object, receiptNeed)
		if err := s.readExpiredReceipt(reads, debt, through); err != nil {
			s.log().Error("dispatch ci repair: expired copy remains unread", "kind", object.Kind,
				"repo", object.Repo, "sha", debt.object.HeadSHA, "object_id", object.ID, "attempt", object.Attempt, "error", err)
		}
	}
	spent, sent := 0, 0
	for _, n := range chosen {
		if ctx.Err() != nil {
			break
		}
		if _, wasDue := debts[n.key()]; wasDue {
			continue
		}
		spent += n.requests
		sent++
		s.logFrontierSend(passID, n.object, strconv.Itoa(n.need))
		s.read(reads, n)
	}
	s.log().Info("dispatch ci repair: pass", "pass_id", passID, "cutoff", cutoff, "selected", len(chosen),
		"read", sent, "requests", spent)
	return nil
}

func (s *RepairStep) logFrontierSend(passID string, o lanerepair.Object, need string) {
	s.log().Info("dispatch ci repair: sending", "pass_id", passID, "send_at", time.Now().UTC().Format(time.RFC3339Nano),
		"kind", o.Kind, "repo", o.Repo,
		"sha", o.HeadSHA, "object_id", o.ID, "object_name", o.Name, "attempt", o.Attempt, "need", need)
}
