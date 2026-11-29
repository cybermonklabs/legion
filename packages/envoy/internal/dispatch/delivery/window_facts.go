package delivery

// The merge window's facts: what the window reads beside pull_request_heads, recorded from
// GitHub's events here and from the reconcile's reads (window_reconcile.go). Four tables hold
// them, and each carries the statement trigger merge_window_notify, which notifies
// MergeWindowChannel on every write.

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

	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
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
// row's draft flag was read at; FailedChecks holds every failed check name at ChecksHead; the
// stack is known at a head when StackHead and StackBase are that head and its base_ref, and
// StackNumber nil there means no stack. Unread names each fact (mergewindow.UnreadState and the
// rest) whose last read failed, or, in a row an event created, that no event or read has given
// yet, until a read or an event carries it.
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
// tools), and when the reconcile's last complete read of it began.
type WindowRepository struct {
	Repo, DefaultBranch, BaseSHA string
	RequiredChecks               []string
	ReadAt                       time.Time
}

// WindowPullRequest is one open pull request as the window reads it: its head row, its facts
// (nil while none is recorded) and its reviewers' latest opinions. cross is whether its head
// branch is a fork's, nil while no event or read has said, which only ReadWindow's chain reads.
type WindowPullRequest struct {
	Head    PullRequestHead
	Facts   *WindowFacts
	Reviews []PullRequestReview
	cross   *bool
}

// WindowRead is ReadWindow's answer: the repository's row (nil before the reconcile's first
// complete read), the pull requests, and the heads of the merge groups GitHub has open.
type WindowRead struct {
	Repository   *WindowRepository
	PullRequests []WindowPullRequest
	MergeGroups  []string
}

// unreadEdit is the SQL of a facts row's unread array with the names of the text[] parameter add
// added and those of clear taken out, each name once, sorted: the one form every writer of the
// array uses. Both parameters are windowNames, never null.
func unreadEdit(add, clear string) string {
	return unreadEditOf("unread", add, clear)
}

// unreadEditOf is unreadEdit of the array column names, for a statement where unread alone is
// ambiguous: an upsert's do update, which also sees excluded.unread.
func unreadEditOf(column, add, clear string) string {
	return "array(select distinct u from unnest(" + column + " || " + add + "::text[]) u where not (u = any(" + clear + "::text[])) order by u)"
}

// windowNames is names as a text[] parameter: never nil, since a null array would empty the
// unread array unreadEdit builds.
func windowNames(names ...string) []string {
	return append([]string{}, names...)
}

// RecordWindowEnvelope records one envelope payload's window facts for a repository in repos:
// kinds pr, review, checks, merge_group and push (the default branch). It answers whether it wrote
// a row. Intake.route records the payload it has decoded already (recordWindowFields).
//
// A pr event that applies, and every review and checks settlement the window records, touches the
// pull request's facts row (writeWindowFacts), so its updated_at is the time of the newest event
// and a reconcile read that began before it writes nothing over it (WindowReconcile). A row an
// event creates has its state unread until an event or a read gives its draft flag: a review or a
// settlement says nothing of it.
func RecordWindowEnvelope(ctx context.Context, pool *store.Pool, repos []string, payload string) (bool, error) {
	if len(repos) == 0 {
		return false, nil
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal([]byte(payload), &fields); err != nil {
		return false, err
	}
	return recordWindowFields(ctx, pool, repos, nil, fields)
}

// windowEnvelope is one envelope a repository of the window's sent: the repository as the setting
// names it, the payload's string fields, and the payload as decoded.
type windowEnvelope struct {
	repo   string
	p      map[string]string
	fields map[string]json.RawMessage
}

// number is the envelope's pull request number.
func (e windowEnvelope) number() (int, error) {
	number, err := strconv.Atoi(e.p["number"])
	if err != nil || number <= 0 {
		return 0, fmt.Errorf("window %s payload has no pull request number", e.p["kind"])
	}
	return number, nil
}

// recordWindowFields is RecordWindowEnvelope over a payload already decoded into its fields. p is
// their flat string map (flatPayload) when the caller has built it already, and nil when it has not.
func recordWindowFields(ctx context.Context, pool *store.Pool, repos []string, p map[string]string, fields map[string]json.RawMessage) (bool, error) {
	if len(repos) == 0 {
		return false, nil
	}
	if p == nil {
		p = flatPayload(fields)
	}
	i := slices.IndexFunc(repos, func(repo string) bool { return strings.EqualFold(repo, p["repo"]) })
	if i < 0 {
		return false, nil
	}
	e := windowEnvelope{repo: repos[i], p: p, fields: fields}
	switch p["kind"] {
	case "pr":
		return recordWindowPullRequestEvent(ctx, pool, e)
	case "review":
		return recordWindowReview(ctx, pool, e)
	case "checks":
		return recordWindowChecks(ctx, pool, e)
	case "merge_group":
		return recordWindowMergeGroup(ctx, pool, e)
	case "push":
		return recordWindowPush(ctx, pool, e)
	}
	return false, nil
}

// writeWindowFacts runs write in one transaction after creating a pull request's facts row at
// head where none is, with its state unread. touch has an existing row's updated_at set to now
// first, which orders the event against the reconcile's reads (WindowReconcile): a review or a
// settlement always touches, also one its write then keeps out (an older review, a settlement of
// another head). A pull_request event can be refused as too old, so its write touches the row
// itself, and only when it applies; a refused event leaves the reconcile's pass in flight free to
// write the row. write answers whether it wrote.
func writeWindowFacts(ctx context.Context, pool *store.Pool, repo string, number int, head string, touch bool, write func(pgx.Tx) (bool, error)) (bool, error) {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	onConflict := "do nothing"
	if touch {
		onConflict = "do update set updated_at = now()"
	}
	if _, err := tx.Exec(ctx, `
		insert into pull_request_window_facts (repo, number, head_sha, unread) values ($1, $2, $3, $4)
		on conflict (repo, number) `+onConflict,
		repo, number, head, windowNames(mergewindow.UnreadState)); err != nil {
		return false, err
	}
	wrote, err := write(tx)
	if err != nil {
		return false, err
	}
	return wrote, tx.Commit(ctx)
}

// recordWindowPullRequestEvent writes a pr envelope's facts: its head, its draft flag (the
// payload's, or the one ready_for_review and converted_to_draft name), its queue membership
// (enqueued, dequeued; a push or a close leaves the queue), whether it comes from a fork, and its
// stack where the listener read one (stack_read; a payload without it is an older listener's,
// which leaves the stack as it was). Each pr envelope carries the head, the draft flag, the fork
// flag and the stack whole, so an envelope older than the newest event or read applied (event_at,
// GitHub's updated_at) writes none of them. Only some actions carry the queue place, so it is
// ordered by its own time (queue_event_at): a queue move delivered after a newer event that said
// nothing of the queue still applies, and one older than the newest queue move applied does not.
// Equal times apply, and an envelope with no time applies.
func recordWindowPullRequestEvent(ctx context.Context, pool *store.Pool, e windowEnvelope) (bool, error) {
	number, err := e.number()
	if err != nil {
		return false, err
	}
	var draft, queued, cross *bool
	if value, err := strconv.ParseBool(e.p["draft"]); err == nil {
		draft = &value
	}
	switch e.p["action"] {
	case "ready_for_review":
		draft = new(false)
	case "converted_to_draft":
		draft = new(true)
	case "enqueued":
		queued = new(true)
	case "dequeued", "synchronize", "closed":
		queued = new(false)
	}
	if headRepo := e.p["head_repo"]; headRepo != "" {
		cross = new(!headInOwnRepository(e.p["repo"], headRepo))
	}
	stackRead := e.p["stack_read"] == "true"
	var stack *int
	var trunk *string
	if value, err := strconv.Atoi(e.p["stack_number"]); err == nil && value > 0 {
		stack, trunk = &value, new(e.p["stack_base_ref"])
	}
	clear := windowNames()
	if draft != nil {
		clear = append(clear, mergewindow.UnreadState)
	}
	if stackRead {
		clear = append(clear, mergewindow.UnreadStack)
	}
	head := e.p["head_sha"]
	// Both fences read the columns of the row the update locks, never a separate read of the
	// table: a reconcile write that commits while this update waits for the row's lock is then
	// what they compare with, since Postgres evaluates the update again on the row's newest
	// version once the lock is granted, where a subquery's row would stay as the statement first
	// read it.
	const fresh = `($11::timestamptz is null or f.event_at is null or $11 >= f.event_at)`
	const queueFresh = `($5::boolean is not null and ($11::timestamptz is null or f.queue_event_at is null or $11 >= f.queue_event_at))`
	return writeWindowFacts(ctx, pool, e.repo, number, head, false, func(tx pgx.Tx) (bool, error) {
		tag, err := tx.Exec(ctx, `
			update pull_request_window_facts f
			set head_sha = case when `+fresh+` and $3 <> '' then $3 else f.head_sha end,
				draft = case when `+fresh+` then coalesce($4, f.draft) else f.draft end,
				queued = case when `+queueFresh+` then $5 else f.queued end,
				cross_repository = case when `+fresh+` then coalesce($6, f.cross_repository) else f.cross_repository end,
				stack_head = case when `+fresh+` and $7 then $3 else f.stack_head end,
				stack_base = case when `+fresh+` and $7 then $8 else f.stack_base end,
				stack_number = case when `+fresh+` and $7 then $9 else f.stack_number end,
				stack_base_ref = case when `+fresh+` and $7 then $10 else f.stack_base_ref end,
				stack_read_at = case when `+fresh+` and $7 then now() else f.stack_read_at end,
				event_at = case when `+fresh+` then greatest(f.event_at, $11) else f.event_at end,
				queue_event_at = case when `+queueFresh+` then greatest(f.queue_event_at, $11) else f.queue_event_at end,
				updated_at = now(),
				unread = `+unreadEditOf("f.unread", "'{}'",
			"(case when "+fresh+" then $12::text[] else '{}'::text[] end || case when "+queueFresh+" then $13::text[] else '{}'::text[] end)")+`
			where f.repo = $1 and f.number = $2 and (`+fresh+` or `+queueFresh+`)`,
			e.repo, number, head, draft, queued, cross, stackRead, e.p["base_ref"], stack, trunk,
			envelopeTime(e.p["updated_at"]), clear, windowNames(mergewindow.UnreadQueue))
		return tag.RowsAffected() > 0, err
	})
}

// recordWindowReview keeps a review a reviewer submitted, approving or asking for changes, and a
// dismissal of one. A review that names no author is no opinion: GitHub names none for an
// account deleted since it reviewed, and counts no approval of an account without write access.
func recordWindowReview(ctx context.Context, pool *store.Pool, e windowEnvelope) (bool, error) {
	number, err := e.number()
	if err != nil {
		return false, err
	}
	action, state := e.p["action"], strings.ToUpper(e.p["state"])
	if action != "dismissed" && (action != "submitted" || (state != "APPROVED" && state != "CHANGES_REQUESTED") || e.p["author"] == "") {
		return false, nil
	}
	id, err := strconv.ParseInt(e.p["review_id"], 10, 64)
	if err != nil || id <= 0 {
		return false, errors.New("window review has no review id")
	}
	submitted, err := time.Parse(time.RFC3339Nano, e.p["submitted_at"])
	if err != nil && action != "dismissed" {
		return false, fmt.Errorf("window review submitted_at: %w", err)
	}
	return writeWindowFacts(ctx, pool, e.repo, number, e.p["head_sha"], true, func(tx pgx.Tx) (bool, error) {
		if action == "dismissed" {
			if _, err := tx.Exec(ctx, `
				update pull_request_reviews set state = 'DISMISSED'
				where repo = $1 and number = $2 and review_id = $3`, e.repo, number, id); err != nil {
				return false, err
			}
		} else if err := writeWindowReview(ctx, tx, PullRequestReview{Repo: e.repo, Number: number, Reviewer: e.p["author"],
			ReviewID: id, State: state, CommitSHA: e.p["commit_id"], SubmittedAt: submitted}); err != nil {
			return false, err
		}
		_, err := tx.Exec(ctx, `
			update pull_request_window_facts set unread = `+unreadEdit("$3", "$4")+`
			where repo = $1 and number = $2`, e.repo, number, windowNames(), windowNames(mergewindow.UnreadReviews))
		return true, err
	})
}

// recordWindowChecks keeps a checks settlement's failed checks at the head it settled. A
// settlement of another head never replaces the checks at the row's own head, since a head's
// checks can finish after its successor's, and only a settlement at the row's head clears the
// row's checks from unread.
func recordWindowChecks(ctx context.Context, pool *store.Pool, e windowEnvelope) (bool, error) {
	number, err := e.number()
	if err != nil {
		return false, err
	}
	failed, err := settlementFailedChecks(e.fields)
	if err != nil {
		return false, err
	}
	head := e.p["sha"]
	return writeWindowFacts(ctx, pool, e.repo, number, head, true, func(tx pgx.Tx) (bool, error) {
		_, err := tx.Exec(ctx, `
			update pull_request_window_facts
			set failed_checks = $3, checks_head = $4,
				unread = case when $4 = head_sha then `+unreadEdit("$5", "$6")+` else unread end
			where repo = $1 and number = $2 and not (checks_head = head_sha and $4 <> head_sha)`,
			e.repo, number, failed, head, windowNames(), windowNames(mergewindow.UnreadChecks))
		return true, err
	})
}

// settlementFailedChecks is a checks settlement's failed checks, through the one function the
// reconcile's CI-record read calls too (cistore.FailedChecks): its failed and cancelled groups
// as the settlement classified them, and each status it carries.
func settlementFailedChecks(fields map[string]json.RawMessage) ([]string, error) {
	var failed, cancelled cistore.StatusGroup
	var statuses []cistore.StatusRef
	for name, into := range map[string]any{"failed": &failed, "cancelled": &cancelled, "statuses": &statuses} {
		if raw, ok := fields[name]; ok {
			if err := json.Unmarshal(raw, into); err != nil {
				return nil, fmt.Errorf("window checks settlement's %s: %w", name, err)
			}
		}
	}
	state := cistore.State{Checks: map[string]cistore.Check{}, Statuses: map[string]cistore.Status{}}
	for _, name := range failed.Checks {
		state.Checks[name] = cistore.Check{Status: "completed", Conclusion: "failure"}
	}
	for _, name := range cancelled.Checks {
		state.Checks[name] = cistore.Check{Status: "completed", Conclusion: "cancelled"}
	}
	for _, status := range statuses {
		state.Statuses[status.Context] = cistore.Status{State: status.State}
	}
	return cistore.FailedChecks(state), nil
}

// recordWindowMergeGroup records a merge group GitHub asked checks of, and marks one GitHub
// destroyed. The destroyed row stays, so a queue read older than the event finds the group there
// and does not record it open again; checks asked again of a destroyed group do not reopen it.
func recordWindowMergeGroup(ctx context.Context, pool *store.Pool, e windowEnvelope) (bool, error) {
	head := e.p["head_sha"]
	if head == "" {
		return false, nil
	}
	var statement string
	switch e.p["action"] {
	case "checks_requested":
		statement = `
			insert into merge_window_merge_groups (repo, head_sha, head_ref, base_sha) values ($1, $2, $3, $4)
			on conflict (repo, head_sha) do nothing`
	case "destroyed":
		statement = `
			insert into merge_window_merge_groups (repo, head_sha, head_ref, base_sha, destroyed_at) values ($1, $2, $3, $4, now())
			on conflict (repo, head_sha) do update
			set destroyed_at = coalesce(merge_window_merge_groups.destroyed_at, excluded.destroyed_at)`
	default:
		return false, nil
	}
	tag, err := pool.Exec(ctx, statement, e.repo, head, e.p["head_ref"], e.p["base_sha"])
	return tag.RowsAffected() > 0, err
}

// recordWindowPush moves the default branch's recorded head only from the head the push extends
// (its before): a push GitHub delivers late, or delivers again, never moves the base back, and
// the reconcile settles any base no push extends.
func recordWindowPush(ctx context.Context, pool *store.Pool, e windowEnvelope) (bool, error) {
	tag, err := pool.Exec(ctx, `
		update merge_window_repositories set base_sha = $3
		where repo = $1 and 'refs/heads/' || default_branch = $2 and base_sha = $4 and $4 <> ''`,
		e.repo, e.p["ref"], e.p["after"], e.p["before"])
	return tag.RowsAffected() > 0, err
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

// ReadWindow answers every open pull_request_heads row of repo whose base_ref is the default
// branch, whose facts' stack_base_ref is, or whose stack is not known at its head and base, and
// that has an APPROVED review or is queued; and every open row a chain from one of those
// reaches by head_ref, up to the default branch. A chain never steps onto a fork's pull request:
// a fork's branch of the same name is no layer (windowLayers). Before the reconcile's first
// complete read the default branch is unknown: every approved or queued row is then a subject,
// and no chain is walked. It closes each cursor before asking for the next, so it works on a
// transaction too.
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
	byHeadRef := windowLayers(all)
	selected := make([]bool, len(all))
	for i, p := range all {
		if !windowSubject(p, read.Repository) {
			continue
		}
		for layer := i; !selected[layer]; {
			selected[layer] = true
			base := all[layer].Head.BaseRef
			if read.Repository == nil || base == read.Repository.DefaultBranch {
				break
			}
			below, ok := byHeadRef[base]
			if !ok {
				break
			}
			layer = below
		}
	}
	for i, p := range all {
		if selected[i] {
			read.PullRequests = append(read.PullRequests, p)
		}
	}
	rows, err := q.Query(ctx, `
		select head_sha from merge_window_merge_groups
		where repo = $1 and destroyed_at is null order by head_sha`, repo)
	if err != nil {
		return read, err
	}
	read.MergeGroups, err = pgx.CollectRows(rows, pgx.RowTo[string])
	return read, err
}

// windowLayers indexes the open pull requests a chain can step onto by their head branch: never
// a fork's (cross true), one whose branch is known to be the repository's own before one not yet
// known (cross nil), and the lowest number first among equals.
func windowLayers(all []WindowPullRequest) map[string]int {
	byHeadRef := make(map[string]int, len(all))
	for i, p := range all {
		if p.cross != nil && *p.cross {
			continue
		}
		if taken, ok := byHeadRef[p.Head.HeadRef]; ok && (all[taken].cross != nil || p.cross == nil) {
			continue
		}
		byHeadRef[p.Head.HeadRef] = i
	}
	return byHeadRef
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
			coalesce(f.stack_head, ''), coalesce(f.stack_base, ''), f.stack_number, f.stack_base_ref, f.unread, f.read_at,
			f.cross_repository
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
			&f.StackHead, &f.StackBase, &f.StackNumber, &f.StackBaseRef, &f.Unread, &f.ReadAt, &p.cross)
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
