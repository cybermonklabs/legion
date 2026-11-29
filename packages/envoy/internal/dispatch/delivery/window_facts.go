package delivery

// The merge window's facts (dispatch://INFRA-6534): what the window reads beside
// pull_request_heads, recorded from GitHub's events here and from the reconcile's reads
// (window_reconcile.go). Four tables hold them, and each carries the statement trigger
// merge_window_notify, which notifies MergeWindowChannel on every write.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// MergeWindowChannel is the channel every write to the window's four tables notifies
// (the merge_window_notify trigger), which the window's evaluator listens on.
const MergeWindowChannel = "dispatch_merge_window"

// PullRequestReview is one reviewer's latest opinion of a pull request (pull_request_reviews):
// APPROVED, CHANGES_REQUESTED or DISMISSED, at the commit it was given on.
type PullRequestReview struct {
	Repo             string
	Number           int
	Reviewer         string
	ReviewID         int64
	State, CommitSHA string
	SubmittedAt      time.Time
}

// WindowFacts is a pull request's row of pull_request_window_facts. HeadSHA is the head the
// row's draft and queue facts were read at; FailedChecks holds every failed check name at
// ChecksHead; the stack is known at a head when StackHead and StackBase are that head and its
// base_ref, and StackNumber nil there means no stack. Unread names each fact (state, reviews,
// checks, stack, queue) whose last read failed, until a read or an event carries it again.
type WindowFacts struct {
	HeadSHA              string
	Draft                *bool
	Queued               bool
	FailedChecks         []string
	ChecksHead           string
	StackHead, StackBase string
	StackNumber          *int
	StackBaseRef         *string
	Unread               []string
	ReadAt               *time.Time
}

// WindowRepository is a repository's row of merge_window_repositories: its default branch and
// that branch's head, the names its rulesets require (status-check contexts and code-scanning
// tools), and when the reconcile last read all of it.
type WindowRepository struct {
	Repo, DefaultBranch, BaseSHA string
	RequiredChecks               []string
	ReadAt                       time.Time
}

// WindowPullRequest is one open pull request as the window reads it: its head row, its facts
// (nil while none is recorded) and its reviewers' latest opinions.
type WindowPullRequest struct {
	Head    PullRequestHead
	Facts   *WindowFacts
	Reviews []PullRequestReview
}

// WindowRead is ReadWindow's answer: the repository's row (nil before the reconcile's first
// complete read), the pull requests, and the heads of the merge groups GitHub has open.
type WindowRead struct {
	Repository   *WindowRepository
	PullRequests []WindowPullRequest
	MergeGroups  []string
}

// RecordWindowEnvelope records one envelope payload's window facts for a repository in repos:
// kinds pr, review, checks, merge_group and push (the default branch). Intake.route calls it for
// every envelope after its own handler. It answers whether it wrote a row.
//
// Every pr, review and checks envelope touches the pull request's facts row, so its updated_at
// is the time of the newest event and a reconcile read that began before it writes nothing
// over it (WindowReconcile); a close, a reopen or a retarget touches it too, which wakes the
// evaluator through the trigger. A row an event creates has its state unread until an event or
// a read gives its draft flag: a review or a settlement says nothing of it. A push moves the
// default branch's recorded head only from the head it extends (its before): a push GitHub
// delivers late, or delivers again, never moves the base back, and the reconcile settles any
// base no push extends.
func RecordWindowEnvelope(ctx context.Context, pool *store.Pool, repos []string, payload string) (bool, error) {
	if len(repos) == 0 {
		return false, nil
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal([]byte(payload), &fields); err != nil {
		return false, err
	}
	p := flatPayload(fields)
	i := slices.IndexFunc(repos, func(repo string) bool { return strings.EqualFold(repo, p["repo"]) })
	if i < 0 {
		return false, nil
	}
	repo := repos[i]
	switch p["kind"] {
	case "merge_group":
		return recordWindowMergeGroup(ctx, pool, repo, p)
	case "push":
		tag, err := pool.Exec(ctx, `
			update merge_window_repositories set base_sha = $3
			where repo = $1 and 'refs/heads/' || default_branch = $2 and base_sha = $4 and $4 <> ''`,
			repo, p["ref"], p["after"], p["before"])
		return tag.RowsAffected() > 0, err
	case "pr", "review", "checks":
		return recordWindowPullRequest(ctx, pool, repo, p, payload)
	}
	return false, nil
}

// recordWindowMergeGroup inserts a merge group GitHub asked checks of and deletes one it
// destroyed.
func recordWindowMergeGroup(ctx context.Context, pool *store.Pool, repo string, p map[string]string) (bool, error) {
	if p["head_sha"] == "" {
		return false, nil
	}
	var tag pgconn.CommandTag
	var err error
	switch p["action"] {
	case "checks_requested":
		tag, err = pool.Exec(ctx, `
			insert into merge_window_merge_groups (repo, head_sha, head_ref, base_sha) values ($1, $2, $3, $4)
			on conflict (repo, head_sha) do nothing`, repo, p["head_sha"], p["head_ref"], p["base_sha"])
	case "destroyed":
		tag, err = pool.Exec(ctx, `delete from merge_window_merge_groups where repo = $1 and head_sha = $2`, repo, p["head_sha"])
	default:
		return false, nil
	}
	return tag.RowsAffected() > 0, err
}

// recordWindowPullRequest writes a pr, review or checks envelope's facts in one transaction
// with the touch of the facts row that orders it against the reconcile.
func recordWindowPullRequest(ctx context.Context, pool *store.Pool, repo string, p map[string]string, payload string) (bool, error) {
	number, err := strconv.Atoi(p["number"])
	if err != nil || number <= 0 {
		return false, fmt.Errorf("window %s payload has no pull request number", p["kind"])
	}
	kind, action := p["kind"], p["action"]
	head := p["head_sha"]
	var review PullRequestReview
	var failed []string
	switch kind {
	case "review":
		state := strings.ToUpper(p["state"])
		if action != "dismissed" && (action != "submitted" || (state != "APPROVED" && state != "CHANGES_REQUESTED")) {
			return false, nil
		}
		id, err := strconv.ParseInt(p["review_id"], 10, 64)
		if err != nil || id <= 0 {
			return false, errors.New("window review has no review id")
		}
		submitted, err := time.Parse(time.RFC3339Nano, p["submitted_at"])
		if err != nil && action != "dismissed" {
			return false, fmt.Errorf("window review submitted_at: %w", err)
		}
		review = PullRequestReview{Repo: repo, Number: number, Reviewer: p["author"], ReviewID: id, State: state, CommitSHA: p["commit_id"], SubmittedAt: submitted}
	case "checks":
		head = p["sha"]
		if failed, err = settlementFailedChecks(payload); err != nil {
			return false, err
		}
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer rollbackWindow(ctx, tx)
	if _, err = tx.Exec(ctx, `
		insert into pull_request_window_facts (repo, number, head_sha, unread) values ($1, $2, $3, array['state'])
		on conflict (repo, number) do update set updated_at = now()`, repo, number, head); err != nil {
		return false, err
	}
	switch kind {
	case "review":
		if action == "dismissed" {
			_, err = tx.Exec(ctx, `
				update pull_request_reviews set state = 'DISMISSED'
				where repo = $1 and number = $2 and review_id = $3`, repo, number, review.ReviewID)
		} else {
			err = writeWindowReview(ctx, tx, review)
		}
		if err == nil {
			_, err = tx.Exec(ctx, `
				update pull_request_window_facts set unread = array_remove(unread, 'reviews')
				where repo = $1 and number = $2`, repo, number)
		}
	case "checks":
		// A settlement of another head never replaces the fact at the row's own head: a head's
		// checks can finish after its successor's.
		_, err = tx.Exec(ctx, `
			update pull_request_window_facts
			set failed_checks = $3, checks_head = $4, unread = array_remove(unread, 'checks')
			where repo = $1 and number = $2 and not (checks_head = head_sha and $4 <> head_sha)`,
			repo, number, failed, head)
	case "pr":
		err = recordWindowPullRequestEvent(ctx, tx, repo, number, head, p)
	}
	if err != nil {
		return false, err
	}
	if err = tx.Commit(ctx); err != nil {
		return false, err
	}
	return true, nil
}

// settlementFailedChecks is a checks settlement's failed checks, through the one function the
// reconcile's CI-record read calls too (cistore.FailedChecks): its failed and cancelled groups
// as the settlement classified them, and each status it carries.
func settlementFailedChecks(payload string) ([]string, error) {
	var settlement cistore.Summary
	if err := json.Unmarshal([]byte(payload), &settlement); err != nil {
		return nil, fmt.Errorf("window checks settlement: %w", err)
	}
	state := cistore.State{Checks: map[string]cistore.Check{}, Statuses: map[string]cistore.Status{}}
	for _, name := range settlement.Failed.Checks {
		state.Checks[name] = cistore.Check{Status: "completed", Conclusion: "failure"}
	}
	for _, name := range settlement.Cancelled.Checks {
		state.Checks[name] = cistore.Check{Status: "completed", Conclusion: "cancelled"}
	}
	for _, status := range settlement.Statuses {
		state.Statuses[status.Context] = cistore.Status{State: status.State}
	}
	return cistore.FailedChecks(state), nil
}

// recordWindowPullRequestEvent writes a pr envelope's facts: its head, its draft flag (the
// payload's, or the one ready_for_review and converted_to_draft name), its queue membership
// (enqueued, dequeued; a push or a close leaves the queue), and its stack where the listener
// read one (stack_read). A payload without stack_read is an older listener's, which leaves the
// stack as it was.
func recordWindowPullRequestEvent(ctx context.Context, tx pgx.Tx, repo string, number int, head string, p map[string]string) error {
	var draft, queued *bool
	if value, err := strconv.ParseBool(p["draft"]); err == nil {
		draft = &value
	}
	switch p["action"] {
	case "ready_for_review":
		draft = new(bool)
	case "converted_to_draft":
		yes := true
		draft = &yes
	case "enqueued":
		yes := true
		queued = &yes
	case "dequeued", "synchronize", "closed":
		queued = new(bool)
	}
	if _, err := tx.Exec(ctx, `
		update pull_request_window_facts
		set head_sha = case when $3 <> '' then $3 else head_sha end,
			draft = coalesce($4, draft),
			queued = coalesce($5, queued),
			unread = array(select u from unnest(unread) u
				where not (u = 'state' and $4::boolean is not null) and not (u = 'queue' and $5::boolean is not null))
		where repo = $1 and number = $2`, repo, number, head, draft, queued); err != nil {
		return err
	}
	if p["stack_read"] != "true" {
		return nil
	}
	var stack *int
	var trunk *string
	if value, err := strconv.Atoi(p["stack_number"]); err == nil && value > 0 {
		base := p["stack_base_ref"]
		stack, trunk = &value, &base
	}
	_, err := tx.Exec(ctx, `
		update pull_request_window_facts
		set stack_head = $3, stack_base = $4, stack_number = $5, stack_base_ref = $6, stack_read_at = now(),
			unread = array_remove(unread, 'stack')
		where repo = $1 and number = $2`, repo, number, head, p["base_ref"], stack, trunk)
	return err
}

// writeWindowReview stores a reviewer's opinion unless the row already holds a later one, by
// submission time and then review id: GitHub may deliver two reviews in either order. Both writers
// store through it, so one reviewer is one row whichever wrote it (windowReviewer).
func writeWindowReview(ctx context.Context, tx pgx.Tx, r PullRequestReview) error {
	_, err := tx.Exec(ctx, `
		insert into pull_request_reviews (repo, number, reviewer, review_id, state, commit_sha, submitted_at)
		values ($1, $2, $3, $4, $5, $6, $7)
		on conflict (repo, number, reviewer) do update
		set review_id = excluded.review_id, state = excluded.state, commit_sha = excluded.commit_sha, submitted_at = excluded.submitted_at
		where (excluded.submitted_at, excluded.review_id) > (pull_request_reviews.submitted_at, pull_request_reviews.review_id)`,
		r.Repo, r.Number, windowReviewer(r.Reviewer), r.ReviewID, r.State, r.CommitSHA, r.SubmittedAt)
	return err
}

// windowReviewer is the one spelling a reviewer is keyed by: GraphQL's. GitHub's webhooks and
// REST name a GitHub App's account `name[bot]`, and GraphQL's Bot.login names the same account
// `name`, so the intake's review and the reconcile's read of it would otherwise be two rows, and a
// bot's later opinion would stand beside its earlier one. GraphQL already answers a person named
// `name` and the App `name[bot]` alike, so this joins no two reviewers the search kept apart.
func windowReviewer(login string) string {
	return strings.TrimSuffix(login, "[bot]")
}

// rollbackWindow rolls a window write back on a context of its own, as UpsertPullRequestHead's
// does: the caller's is cancelled exactly when the rollback matters.
func rollbackWindow(ctx context.Context, tx pgx.Tx) {
	rollback, cancel := context.WithTimeout(context.WithoutCancel(ctx), headWriteRollback)
	defer cancel()
	_ = tx.Rollback(rollback)
}

// ReadWindow answers every open pull_request_heads row of repo whose base_ref is the default
// branch, whose facts' stack_base_ref is, or whose stack is not known at its head and base, and
// that has an APPROVED review or is queued; and every open row a chain from one of those
// reaches by head_ref, up to the default branch. Before the reconcile's first complete read the
// default branch is unknown: every approved or queued row is then a subject, and no chain is
// walked. It closes each cursor before asking for the next, so it works on a transaction too.
func ReadWindow(ctx context.Context, q refs.Queryer, repo string) (WindowRead, error) {
	var read WindowRead
	var repository WindowRepository
	err := q.QueryRow(ctx, `
		select repo, default_branch, base_sha, required_checks, read_at
		from merge_window_repositories where repo = $1`, repo).
		Scan(&repository.Repo, &repository.DefaultBranch, &repository.BaseSHA, &repository.RequiredChecks, &repository.ReadAt)
	switch {
	case err == nil:
		read.Repository = &repository
	case !errors.Is(err, pgx.ErrNoRows):
		return read, err
	}
	all, err := readWindowPullRequests(ctx, q, repo)
	if err != nil {
		return read, err
	}
	byHeadRef := make(map[string]int, len(all))
	for i, p := range all {
		if _, taken := byHeadRef[p.Head.HeadRef]; !taken {
			byHeadRef[p.Head.HeadRef] = i
		}
	}
	selected := make([]bool, len(all))
	for i, p := range all {
		if !windowSubject(p, read.Repository) {
			continue
		}
		for !selected[i] {
			selected[i] = true
			base := all[i].Head.BaseRef
			if read.Repository == nil || base == read.Repository.DefaultBranch {
				break
			}
			below, ok := byHeadRef[base]
			if !ok {
				break
			}
			i = below
		}
	}
	for i, p := range all {
		if selected[i] {
			read.PullRequests = append(read.PullRequests, p)
		}
	}
	rows, err := q.Query(ctx, `select head_sha from merge_window_merge_groups where repo = $1 order by head_sha`, repo)
	if err != nil {
		return read, err
	}
	read.MergeGroups, err = pgx.CollectRows(rows, pgx.RowTo[string])
	return read, err
}

// windowSubject is whether an open pull request is one ReadWindow answers for itself: approved
// at any commit or queued, and landing on the default branch, directly or as its stack's trunk,
// or with a stack not known at its head and base.
func windowSubject(p WindowPullRequest, repository *WindowRepository) bool {
	approved := slices.ContainsFunc(p.Reviews, func(r PullRequestReview) bool { return r.State == "APPROVED" })
	if !approved && (p.Facts == nil || !p.Facts.Queued) {
		return false
	}
	if repository == nil || p.Head.BaseRef == repository.DefaultBranch {
		return true
	}
	known := p.Facts != nil && p.Facts.StackHead == p.Head.HeadSHA && p.Facts.StackBase == p.Head.BaseRef
	return !known || (p.Facts.StackBaseRef != nil && *p.Facts.StackBaseRef == repository.DefaultBranch)
}

// readWindowPullRequests is every open head row of repo with its facts and its reviews.
func readWindowPullRequests(ctx context.Context, q refs.Queryer, repo string) ([]WindowPullRequest, error) {
	rows, err := q.Query(ctx, `
		select h.repo, h.number, h.head_sha, h.head_ref, h.base_ref, h.state, h.issue_key, h.attribution_source, h.title, h.url,
			f.head_sha, f.draft, coalesce(f.queued, false), f.failed_checks, coalesce(f.checks_head, ''),
			coalesce(f.stack_head, ''), coalesce(f.stack_base, ''), f.stack_number, f.stack_base_ref, f.unread, f.read_at
		from pull_request_heads h left join pull_request_window_facts f on f.repo = $1 and f.number = h.number
		where lower(h.repo) = lower($1) and h.state = 'open' order by h.number`, repo)
	if err != nil {
		return nil, err
	}
	all, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (WindowPullRequest, error) {
		var p WindowPullRequest
		var f WindowFacts
		var factsHead *string
		err := row.Scan(&p.Head.Repo, &p.Head.Number, &p.Head.HeadSHA, &p.Head.HeadRef, &p.Head.BaseRef, &p.Head.State,
			&p.Head.IssueKey, &p.Head.AttributionSource, &p.Head.Title, &p.Head.URL,
			&factsHead, &f.Draft, &f.Queued, &f.FailedChecks, &f.ChecksHead,
			&f.StackHead, &f.StackBase, &f.StackNumber, &f.StackBaseRef, &f.Unread, &f.ReadAt)
		if factsHead != nil {
			f.HeadSHA = *factsHead
			p.Facts = &f
		}
		return p, err
	})
	if err != nil {
		return nil, err
	}
	byNumber := make(map[int]int, len(all))
	for i, p := range all {
		byNumber[p.Head.Number] = i
	}
	rows, err = q.Query(ctx, `
		select r.number, r.reviewer, r.review_id, r.state, r.commit_sha, r.submitted_at
		from pull_request_reviews r join pull_request_heads h on lower(h.repo) = lower(r.repo) and h.number = r.number
		where r.repo = $1 and h.state = 'open' order by r.number, r.reviewer`, repo)
	if err != nil {
		return nil, err
	}
	reviews, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (PullRequestReview, error) {
		r := PullRequestReview{Repo: repo}
		return r, row.Scan(&r.Number, &r.Reviewer, &r.ReviewID, &r.State, &r.CommitSHA, &r.SubmittedAt)
	})
	if err != nil {
		return nil, err
	}
	for _, r := range reviews {
		i := byNumber[r.Number]
		all[i].Reviews = append(all[i].Reviews, r)
	}
	return all, nil
}
