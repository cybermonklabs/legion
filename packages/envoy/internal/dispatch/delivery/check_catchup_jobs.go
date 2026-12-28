package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
)

var errCheckJobsListingChanged = errors.New("the attempt's numbered jobs listing changed while it was read: GitHub's total_count changed between pages, a page named a job of another run or attempt, or its pages did not hold exactly the jobs it counted")

type checkJobsListing struct {
	attempt   int
	nextPage  int
	total     *int
	restarted bool
	listed    []json.RawMessage
}

func (r *Reconcile) checkJobsListingOf(ctx context.Context, request *DeliveryCheckCatchup, runID int64, attempt int) (checkJobsListing, error) {
	var listedAttempt, nextPage, total *int
	var restarted *bool
	var listed []byte
	if err := r.pool.QueryRow(ctx, `
		select jobs_attempt, jobs_next_page, jobs_total, jobs_restarted, jobs_listed from delivery_check_catchup_gaps
		where repo = $1 and requested_at = $2 and run_id = $3`, request.repo, request.RequestedAt, runID).
		Scan(&listedAttempt, &nextPage, &total, &restarted, &listed); err != nil {
		return checkJobsListing{}, fmt.Errorf("read the jobs listing of the gap of run %d: %w", runID, err)
	}
	switch {
	case listedAttempt == nil || *listedAttempt != attempt:
		return checkJobsListing{attempt: attempt, nextPage: 1}, nil
	case nextPage == nil || *nextPage < 1:
		return checkJobsListing{attempt: attempt, nextPage: 1, restarted: restarted != nil && *restarted}, nil
	}
	listing := checkJobsListing{attempt: attempt, nextPage: *nextPage, total: total, restarted: restarted != nil && *restarted}
	if len(listed) > 0 {
		if err := json.Unmarshal(listed, &listing.listed); err != nil {
			return checkJobsListing{}, fmt.Errorf("decode the jobs listed of the gap of run %d: %w", runID, err)
		}
	}
	return listing, nil
}

func (r *Reconcile) recordCheckJobsListing(ctx context.Context, request *DeliveryCheckCatchup, runID int64, listing checkJobsListing, page []json.RawMessage, replace bool) error {
	items, err := json.Marshal(append([]json.RawMessage{}, page...))
	if err != nil {
		return fmt.Errorf("encode the jobs listed of run %d: %w", runID, err)
	}
	return r.fencedCheckWrite(ctx, request, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `
			update delivery_check_catchup_gaps
			set jobs_attempt = $4, jobs_next_page = $5, jobs_total = $6, jobs_restarted = $7,
				jobs_listed = case when $8 then $9::jsonb else coalesce(jobs_listed, '[]'::jsonb) || $9::jsonb end
			where repo = $1 and requested_at = $2 and run_id = $3 and outcome is null`,
			request.repo, request.RequestedAt, runID, listing.attempt, listing.nextPage, listing.total, listing.restarted, replace, items); err != nil {
			return fmt.Errorf("record the jobs listing of run %d: %w", runID, err)
		}
		return nil
	})
}

// clearCheckJobsListing drops the pages a gap's listing recorded, where a pass ended it without
// settling the gap, so the next pass lists the attempt from page 1. It keeps jobs_attempt and
// jobs_restarted: a listing of the same attempt that started again once does not start again.
func (r *Reconcile) clearCheckJobsListing(ctx context.Context, request *DeliveryCheckCatchup, runID int64) error {
	return r.fencedCheckWrite(ctx, request, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `update delivery_check_catchup_gaps set jobs_next_page = null, jobs_total = null, jobs_listed = null
			where repo = $1 and requested_at = $2 and run_id = $3 and outcome is null`, request.repo, request.RequestedAt, runID); err != nil {
			return fmt.Errorf("clear the jobs listing of run %d: %w", runID, err)
		}
		return nil
	})
}

// readCheckGapJobs reads the numbered jobs listing of attempt of run runID, resuming at the page
// after the last one a pass recorded on the gap. It answers every job of the attempt, an empty list
// only where the listing proves an empty attempt (a single page with total_count 0, a jobs key
// listing no job, and no Link header); errAttemptJobsEmptyUnproved where its first page lists no
// job and proves none; and errCheckJobsListingChanged where the listing changed while it was read
// after it already started again once.
func (r *Reconcile) readCheckGapJobs(ctx context.Context, owner, repo string, request *DeliveryCheckCatchup, runID int64, attempt int) ([]FetchedJob, error) {
	listing, err := r.checkJobsListingOf(ctx, request, runID, attempt)
	if err != nil {
		return nil, err
	}
	retry := pageRetry(r.clock)
	for {
		number := listing.nextPage
		page, err := r.github.ReadWorkflowRunAttemptJobsPage(ctx, owner, repo, runID, attempt, runJobsPageSize, number, retry)
		if err != nil {
			if refused, ok := errors.AsType[*githubapp.ActionsPageStatusError](err); ok {
				err = classifyActionsRead(err, refused.Status, ErrRunNotFound)
			}
			return nil, fmt.Errorf("read the jobs of run %d attempt %d: %w", runID, attempt, err)
		}
		var payload struct {
			TotalCount *int               `json:"total_count"`
			Jobs       *[]json.RawMessage `json:"jobs"`
		}
		if err := json.Unmarshal(page.Body, &payload); err != nil {
			return nil, fmt.Errorf("decode the jobs of run %d attempt %d (page %d): %w", runID, attempt, number, err)
		}
		var changed string
		if _, _, err := decodeJobsPage(page.Body, runID, attempt); errors.Is(err, errJobOfOtherAttempt) && number < 0 {
			changed = fmt.Sprintf("page %d: %s", number, err)
		} else if err != nil {
			return nil, fmt.Errorf("decode the jobs of run %d attempt %d (page %d): %w", runID, attempt, number, err)
		}
		total, named, listed := payload.TotalCount, payload.Jobs != nil, []json.RawMessage{}
		if named {
			listed = *payload.Jobs
		}
		switch {
		case changed != "":
		case number == 1 && len(listed) == 0:
			if total != nil && *total == 0 && named && !page.Linked {
				return []FetchedJob{}, r.clearCheckJobsListing(ctx, request, runID)
			}
			return nil, errors.Join(fmt.Errorf("run %d attempt %d: %w", runID, attempt, errAttemptJobsEmptyUnproved), r.clearCheckJobsListing(ctx, request, runID))
		case total == nil:
			return nil, fmt.Errorf("the jobs of run %d attempt %d (page %d) name no total_count", runID, attempt, number)
		case listing.total != nil && *total != *listing.total:
			changed = fmt.Sprintf("page %d counts %d jobs, and the pages before counted %d", number, *total, *listing.total)
		case len(listed) == 0:
			changed = fmt.Sprintf("page %d lists no job, with %d of the %d counted listed", number, len(listing.listed), *total)
		case page.Next != 0 && len(listing.listed)+len(listed) >= *total:
			changed = fmt.Sprintf("page %d links a next page, with all %d counted listed", number, *total)
		case page.Next == 0 && len(listing.listed)+len(listed) != *total:
			changed = fmt.Sprintf("the pages end with %d of the %d counted listed", len(listing.listed)+len(listed), *total)
		}
		if changed == "" {
			listing.total = total
			listing.listed = append(listing.listed, listed...)
			if page.Next == 0 {
				jobs, err := checkJobsOf(listing.listed, runID, attempt)
				if errors.Is(err, errCheckJobsListingChanged) {
					changed = err.Error()
				} else {
					return jobs, err
				}
			} else {
				listing.nextPage = page.Next
				if err := r.recordCheckJobsListing(ctx, request, runID, listing, listed, number == 1); err != nil {
					return nil, err
				}
				continue
			}
		}
		if listing.restarted {
			return nil, fmt.Errorf("run %d attempt %d: %s, after the listing started again once: %w", runID, attempt, changed, errCheckJobsListingChanged)
		}
		r.logger().Warn("dispatch delivery: check catch-up: the numbered jobs listing changed while it was read; listing it again from page 1",
			"repo", request.repo, "run_id", runID, "attempt", attempt, "change", changed)
		listing = checkJobsListing{attempt: attempt, nextPage: 1, restarted: true}
		if err := r.recordCheckJobsListing(ctx, request, runID, listing, nil, true); err != nil {
			return nil, err
		}
	}
}

func checkJobsOf(listed []json.RawMessage, runID int64, attempt int) ([]FetchedJob, error) {
	body, err := json.Marshal(map[string]any{"total_count": len(listed), "jobs": listed})
	if err != nil {
		return nil, fmt.Errorf("encode the jobs listed of run %d: %w", runID, err)
	}
	jobs, _, err := decodeJobsPage(body, runID, attempt)
	if err != nil {
		return nil, fmt.Errorf("decode the jobs listed of run %d attempt %d: %w", runID, attempt, err)
	}
	seen := make(map[string]bool, len(jobs))
	for _, job := range jobs {
		key := "name " + job.Name
		if job.ID != 0 {
			key = "id " + strconv.FormatInt(job.ID, 10)
		}
		if seen[key] {
			return nil, fmt.Errorf("job %s listed twice: %w", key, errCheckJobsListingChanged)
		}
		seen[key] = true
	}
	return jobs, nil
}
