package delivery

import (
	"context"
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// PullRequestRef identifies one pull request. HeldReasons returns it with a lowercase repository.
type PullRequestRef struct {
	Repo   string
	Number int
}

// HeldReason is why one open pull request is not merged, as this package's own rows answer it.
// It is an answer and not a row: a caller reads what holds a pull request without reading, or
// being able to read, the tables under it.
type HeldReason string

const (
	// HeldByFailingCheck is a check that failed on the pull request's current head. The newest
	// read of that head decides: pull_request_window_checks keys on (repo, number, head_sha), so
	// a failure on an older head holds nothing.
	HeldByFailingCheck HeldReason = "failing_check"
	// HeldByChangesRequested is a reviewer's requested change that no later review of theirs took
	// back. A dismissal cancels only the review of the reviewer it names, which is why the
	// decision is read per reviewer and not per pull request.
	HeldByChangesRequested HeldReason = "changes_requested"
	// HeldOutOfQueue is a pull request a merge queue removed, as pull_request_closes recorded it.
	HeldOutOfQueue HeldReason = "out_of_queue"
	// HeldAsDraft is a pull request still a draft.
	HeldAsDraft HeldReason = "draft"
	// HeldReasonUnknown is a pull whose current draft state has not been read.
	HeldReasonUnknown HeldReason = "reason_not_known"
	// HeldApprovedNotMerged is an approved pull request nothing else holds: it waits to merge.
	HeldApprovedNotMerged HeldReason = "approved"
	// HeldNoApproval is a pull request with no approval recorded and nothing else holding it.
	HeldNoApproval HeldReason = "no_approval"
)

// Held is one pull request's answer: the reason, and the detail a reader shows beside it - the
// failing check's name, the reviewer who asked for changes - empty where the reason needs none.
type Held struct {
	Reason HeldReason
	Detail string
}

// HeldReasons answers, for each pull request of pulls, why it is not merged, from this package's
// own rows. It is the set-read beside ReadWindow: ReadWindow answers one repository's whole
// window, which is the wrong shape for a card about named pull requests, and a caller looping
// over repositories would hold the join itself.
//
// A pull request these rows cannot place is absent from the answer rather than given a reason it
// might not have, so a caller can tell "not held by anything these rows know" from "held by
// this". Only the rows of this package are read, and only answers leave it.
func HeldReasons(ctx context.Context, q store.Queryer, pulls []PullRequestRef) (map[PullRequestRef]Held, error) {
	held := make(map[PullRequestRef]Held, len(pulls))
	if len(pulls) == 0 {
		return held, nil
	}
	repos := make([]string, 0, len(pulls))
	numbers := make([]int32, 0, len(pulls))
	for _, pull := range pulls {
		repos = append(repos, pull.Repo)
		numbers = append(numbers, int32(pull.Number))
	}
	// Draft and check results describe a head. A push or an unread mark invalidates their use.
	rows, err := q.Query(ctx, `
		with asked as (
			select distinct lower(p.repo) as repo, p.number
			from unnest($1::text[], $2::int[]) as p(repo, number)
		)
		select a.repo, h.number, f.draft, c.failed_checks,
			(select count(*) from pull_request_reviews r
				where r.repo = a.repo and r.number = h.number and r.state = 'CHANGES_REQUESTED') as changes,
			(select r.reviewer from pull_request_reviews r
				where r.repo = a.repo and r.number = h.number and r.state = 'CHANGES_REQUESTED'
				order by r.submitted_at desc, r.reviewer limit 1) as changed_by,
			(select count(*) from pull_request_reviews r
				where r.repo = a.repo and r.number = h.number and r.state = 'APPROVED' and r.write_access) as approvals,
			(select count(*) from pull_request_closes x
				where x.repo = h.repo and x.number = h.number and x.dropped_at is not null) as dropped
		from pull_request_heads h join asked a on a.repo = lower(h.repo) and a.number = h.number
		left join pull_request_window_facts f on f.repo = a.repo and f.number = h.number
			and f.head_sha = h.head_sha and not ($3 = any(f.unread))
		left join pull_request_serving_window_checks c on c.repo = a.repo and c.number = h.number
			and c.head_sha = h.head_sha and not c.unread
		where h.state = 'open' and h.read_via is null and `+HeadWinsItsSpellings, repos, numbers, mergewindow.UnreadState)
	if err != nil {
		return nil, fmt.Errorf("read what holds %d pull requests: %w", len(pulls), err)
	}
	defer rows.Close()
	for rows.Next() {
		var ref PullRequestRef
		var draft *bool
		var failed []string
		var changes, approvals, dropped int
		var changedBy *string
		if err := rows.Scan(&ref.Repo, &ref.Number, &draft, &failed, &changes, &changedBy, &approvals, &dropped); err != nil {
			return nil, fmt.Errorf("read what holds a pull request: %w", err)
		}
		held[ref] = heldBy(draft, failed, changes, changedBy, approvals, dropped)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read what holds %d pull requests: %w", len(pulls), err)
	}
	return held, nil
}

// heldBy is the one reason a pull request's rows give it, in the order a reader decides it: a
// record that holds it first, then its state, then its review decision. The order is the one the
// Overview's Not merged card states, so two readers of these rows name the same reason.
func heldBy(draft *bool, failed []string, changes int, changedBy *string, approvals, dropped int) Held {
	switch {
	case len(failed) > 0:
		return Held{Reason: HeldByFailingCheck, Detail: failed[0]}
	case changes > 0:
		reviewer := ""
		if changedBy != nil {
			reviewer = *changedBy
		}
		return Held{Reason: HeldByChangesRequested, Detail: reviewer}
	case dropped > 0:
		return Held{Reason: HeldOutOfQueue}
	case draft == nil:
		return Held{Reason: HeldReasonUnknown, Detail: "delivery has not read the draft state at this pull request's current head"}
	case *draft:
		return Held{Reason: HeldAsDraft}
	case approvals > 0:
		return Held{Reason: HeldApprovedNotMerged}
	default:
		return Held{Reason: HeldNoApproval}
	}
}
