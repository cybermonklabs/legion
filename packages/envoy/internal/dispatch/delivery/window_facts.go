//envoyboundary:allow import github.com/sjawhar/envoy/internal/cistore dispatch://INFRA-7179
package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// MergeWindowRefreshChannel wakes a GitHub read between complete passes. A queue move
// requests queue membership. Review events request current opinions. A read an event fenced
// off (writePull or markUnread) while an unconfirmed approval is pending also requests a
// writers-only review read.
// An issue write that owes the window the read of an open pull request whose link it changed
// (Attributor.QueueLinkedReads) requests that read, at its commit, and a read of those that took as
// many as it may while more were due asks for the next (WindowReconcile.readLinkedHeads). A launch,
// a report or a plan that makes a task or a merger wait for a pull request's GitHub readiness
// (OweReviewedReadiness), and a merger's return that nothing could decide (OweGitHubReadiness),
// request that read. The payload names the repository.
// mergewindow.MergeWindowChannel instead wakes the evaluator when stored facts change.
const MergeWindowRefreshChannel = "dispatch_merge_window_refresh"

// PullRequestReview is one reviewer's latest opinion of a pull request (pull_request_reviews):
// APPROVED, CHANGES_REQUESTED or DISMISSED, at the commit it was given on. ReadWindow answers an
// approval only where a writers-only read of GitHub returned it (write_access), the one evidence the
// window takes that its reviewer can write to the repository; while the pull request holds an
// approval no such read has returned, ReadWindow answers its reviews unread (readWindowPullRequests).
type PullRequestReview struct {
	Repo             string
	Number           int
	Reviewer         string
	ReviewID         int64
	State, CommitSHA string
	SubmittedAt      time.Time
}

// WindowFacts is a pull request's facts as ReadWindow answers them, at the head its head row
// holds. HeadSHA is the head the row's draft flag was read at. Queued is the newest read of the
// merge queue's answer, and QueueHead is the head the last queue read found it queued at, ""
// where none did; a queue move no read has answered since, a failed queue read of a queued row, or
// a queued row's QueueHead that differs from the head row's head adds mergewindow.UnreadQueue to
// Unread, so Ready finds no queued basis on it. ChecksHead is the head row's head when a view of
// that head's checks taken from Dispatch's CI record was read, and "" while none was; FailedChecks
// are every failed check name there, PassedChecks every name that passed, RunningChecks every name
// still running and NotPassedChecks, by name, why each name that reads neither passed nor failed
// does (cievents.WindowChecks, windowCheckLists), and Unread holds mergewindow.UnreadChecks while
// the last read of that head's CI record failed or found none. The stack is known at a head when
// StackHead and StackBase are that head and its base_ref, and StackNumber nil there means no
// stack. Unread names each fact (mergewindow.UnreadState and the rest) whose last read failed,
// or, in a row an event created, that no event or read has given yet, until a read or an event
// carries it, and holds mergewindow.UnreadReviews while the snapshot ReadWindow read the pull
// request's reviews in holds an approval no writers-only read has returned (readWindowPullRequests);
// it is sorted, each name once. UnreadCauses keeps the last failed read's answer beside its fact,
// and, for reviews unread only for an opinion no writers-only read has returned, names that
// opinion and its reviewer.
// Mergeable is GitHub's answer for the current head and base branch.
// UNKNOWN clears that affirmative answer but retains a known conflict. The window's conflict
// worker checks against the current base.
// SuccessfulChecks keeps strict GitHub successes separately from the window's PassedChecks,
// which can also include neutral and skipped runs. CheckRuns are the view's newest run of each
// check name by each App, each with its App and failed by its own conclusion
// (windowPullRequestCheckRuns).
// approvalCheck is the reconcile's last read of the approval check, and approvalCheckAnswered
// is the greatest run id of that check a read has answered. windowApprovalCheck reads them with
// checkRuns, the check runs of the view ChecksHead's checks are read from. ReviewDecision is
// GitHub's review decision as the reconcile's last read answered it at the head row's head, ""
// where no read at that head answered it.
type WindowFacts struct {
	HeadSHA               string
	Draft                 *bool
	Queued                bool
	QueueHead             string
	queueStay             bool
	FailedChecks          []string
	PassedChecks          []string
	RunningChecks         []string
	SuccessfulChecks      []string
	EventCIEvidence       bool
	NotPassedChecks       map[string]string
	CheckRuns             []mergewindow.CheckRun
	ChecksHead            string
	StackHead, StackBase  string
	StackNumber           *int
	StackBaseRef          *string
	Unread                []string
	UnreadCauses          map[string]string
	Mergeable             string
	MergeableReadAt       time.Time
	ReviewDecision        string
	Labels                []string
	GitHubReadiness       *mergewindow.GitHubReadiness
	approvalCheck         *windowApprovalCheckRead
	approvalCheckAnswered int64
	checkRuns             []cievents.RunRef
}

func (f *WindowFacts) addCause(fact, cause string) {
	if f.UnreadCauses == nil {
		f.UnreadCauses = map[string]string{}
	}
	f.UnreadCauses[fact] = cause
}

func windowChecksCauseKey(head string) string {
	return mergewindow.UnreadChecks + "@" + head
}

func windowChecksSourceCauseKey(head string, legacy bool) string {
	if legacy {
		return windowChecksCauseKey(head)
	}
	return "event-checks@" + head
}

type windowApprovalCheckRead struct {
	head, name string
	run        *mergewindow.ApprovalCheckRun
}

// WindowRepository is a repository's row of merge_window_repositories: its default branch and
// that branch's head, the names its rulesets require (status-check contexts and code-scanning
// tools), what else the reconcile's last complete read found of those rules (Rules, unread where a
// read of an earlier release recorded the row), what their pull_request rules require of reviews,
// whether a complete read of this release wrote those (ReviewsRead: false on a row an older
// release wrote, whose review rules the columns' defaults hold), whether that read found the
// repository private (Private: false where it found it public or no read recorded it), and when
// that read began.
type WindowRepository struct {
	Repo, DefaultBranch, BaseSHA string
	RequiredChecks               []string
	Rules                        mergewindow.BranchRules
	Reviews                      mergewindow.ReviewRules
	ReviewsRead                  bool
	Private                      bool
	ReadAt                       time.Time
	GitHubReadinessCompleteAt    *time.Time
}

// WindowPullRequest is one open pull request as the window reads it: its head row, read whole in
// one row, so its IssueKey, CheckedAt and LinkReadOwed are of one write of it; its facts (nil while
// none is recorded, unless its reviews hold an approval no writers-only read has returned: then
// facts with nothing read but that, its state and its reviews unread); and its reviewers' latest
// opinions, without such an approval. LinkReadOwed is whether an issue link
// changed since the read that decided IssueKey and the read it owes the window has not answered it
// (pull_request_link_reads, Attributor.QueueLinkedReads): IssueKey is
// then the issue of a read the links have overtaken, which the results and the timeline keep and
// the window takes as not read. SelectedLayer is whether it is the one pull request ReadWindow's
// chains step onto for its head branch (windowLayers): a stack layer is its head branch, and of
// several open pull requests with that branch only the chosen one is that layer, so a reader that
// walks chains of base branches walks onto this one alone. cross is whether its head branch is a
// fork's, nil while no event or read has said, which only that choice reads. closedRead is whether
// the window's last read of GitHub answered it closed or merged at the head its facts hold
// (pull_request_window_facts.closed_head), though its head row is open: a close event lost, and a
// read through the App that has not closed the row (WindowReconcile.headRow). Only that choice
// reads it too: no chain steps onto such a pull request. linkedFrom is the issue whose external
// link is its own URL, read only where its head row names no issue, in the statement that reads
// the head row (windowLinkedFrom): only Attributor.LoadWindowSnapshot's read reads it, which ranks
// the pull request by that issue where a read decided the row names none and no link's read is
// owed (windowIssueKey), and ReadWindow's leaves it nil. files are its changed files as the
// reconcile last read them at its head row's head and base, filesRead whether such a read is
// recorded, and filesUnread why it is no read of them, "" where it is one (readWindowCodeOwners).
type WindowPullRequest struct {
	Head          PullRequestHead
	LinkReadOwed  bool
	Facts         *WindowFacts
	Reviews       []PullRequestReview
	SelectedLayer bool
	cross         *bool
	closedRead    bool
	linkedFrom    *string
	claimIssue    *string
	claimDeclared bool
	files         []string
	filesRead     bool
	filesUnread   string
}

// WindowRead is ReadWindow's answer: the repository's row (nil before the reconcile's first
// complete read), the pull requests, the heads of the merge groups GitHub has open, and the merge
// queue as the last read of it found it, front first, with when that read began (QueueReadAt, nil
// before the first read recorded one). ApprovalCheck is the deployment's approval check the read
// took the pull requests' approval evidence by (Attributor.LoadWindowSnapshot), Name "" where it
// took none, as ReadWindow does. CodeOwners is the reconcile's last read of the repository's code
// owners, nil where none is recorded. EventCIEvidence is whether the read took its CI evidence in
// the event serving mode (cievents.Serving), which a read with no pull request answers too.
type WindowRead struct {
	Repository      *WindowRepository
	PullRequests    []WindowPullRequest
	MergeGroups     []string
	Queue           []mergewindow.QueueEntry
	QueueReadAt     *time.Time
	ApprovalCheck   mergewindow.ApprovalCheck
	CodeOwners      *WindowCodeOwners
	EventCIEvidence bool
	claimsOnly      bool
}

func unreadSet(add, clear, causes string) string {
	return unreadSetOf("", add, clear, causes)
}

func unreadSetOf(table, add, clear, causes string) string {
	return unreadSetDropping(table, add, clear, "'{}'", causes)
}

func unreadSetDropping(table, add, clear, drop, causes string) string {
	return "unread = array(select distinct u from unnest(" + table + "unread || " + add + "::text[]) u where not (u = any(" + clear + "::text[])) order by u), " +
		"unread_causes = (coalesce(" + table + "unread_causes, '{}'::jsonb) - (" + add + "::text[] || " + clear + "::text[] || " + drop + "::text[])) || coalesce(" + causes + "::jsonb, '{}'::jsonb)"
}

func windowNames(names ...string) []string {
	return append([]string{}, names...)
}

func windowCauses(cause string, facts ...string) map[string]string {
	causes := make(map[string]string, len(facts))
	if cause == "" {
		return causes
	}
	stored := windowStoredCause(cause)
	for _, fact := range facts {
		causes[fact] = stored
	}
	return causes
}

var windowVolatile = regexp.MustCompile(strings.Join([]string{
	"\\s*Please include `[^`]*` when reporting this issue\\.?",
	`(?i:\s*(?:If you reach out to GitHub Support for help, )?please include the request ID [0-9A-F:]+(?: and timestamp [0-9-]+ [0-9:]+ UTC)?\.?)`,
	`, next request in [^:;]+`,
	` recorded at \S+`,
	`(?:; )?X-RateLimit-Reset: \d+`,
	` (?:\S+->)?(?:\[[^\]\s]+\]|(?:\d{1,3}\.){3}\d{1,3}):\d+`,
}, "|"))

func windowStoredCause(cause string) string {
	return windowVolatile.ReplaceAllString(cause, "")
}

// RecordWindowEnvelope records one envelope payload's window facts for a repository in repos:
// kinds pr, review, checks, merge_group and push. A head's active checks come from the selected
// CI record. Intake uses applyWindow to record source facts and journal rows in one transaction.
//
// A pr event that applies, and every review the window records, touches the pull request's facts
// row (writeWindowFacts), so its updated_at is the time of the newest event and a reconcile read
// that began before it writes nothing over it (WindowReconcile). A row an event creates has its
// state unread until an event or a read gives its draft flag: a review says nothing of it.
func RecordWindowEnvelope(ctx context.Context, pool *store.Pool, repos []string, payload string) (bool, error) {
	if len(repos) == 0 {
		return false, nil
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal([]byte(payload), &fields); err != nil {
		return false, err
	}
	return recordWindowFields(ctx, pool, repos, flatPayload(fields), fields)
}

type windowEnvelope struct {
	repo   string
	p      map[string]string
	fields map[string]json.RawMessage
}

func (e windowEnvelope) number() (int, error) {
	number, err := strconv.Atoi(e.p["number"])
	if err != nil || number <= 0 {
		return 0, fmt.Errorf("%w: window %s payload has no pull request number", errWindowMalformed, e.p["kind"])
	}
	return number, nil
}

func recordWindowFields(ctx context.Context, db windowDB, repos []string, p map[string]string, fields map[string]json.RawMessage, approval ...mergewindow.ApprovalCheck) (bool, error) {
	i := slices.IndexFunc(repos, func(repo string) bool { return strings.EqualFold(repo, p["repo"]) })
	if i < 0 {
		return false, nil
	}
	e := windowEnvelope{repo: repos[i], p: p, fields: fields}
	switch p["kind"] {
	case "pr":
		return recordWindowPullRequestEvent(ctx, db, e)
	case "review":
		return recordWindowReview(ctx, db, e)
	case "checks":
		var check mergewindow.ApprovalCheck
		if len(approval) != 0 {
			check = approval[0]
		}
		return recordLegacyWindowChecks(ctx, db, e, check)
	case "merge_group":
		return recordWindowMergeGroup(ctx, db, e)
	case "push":
		return recordWindowPush(ctx, db, e)
	}
	return false, nil
}

func writeWindowFacts(ctx context.Context, db windowDB, repo string, number int, head string, touch bool, write func(pgx.Tx) (bool, error)) (bool, error) {
	tx, err := db.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	onConflict := "do update set updated_at = pull_request_window_facts.updated_at where false"
	if touch {
		onConflict = "do update set updated_at = clock_timestamp()"
	}
	if _, err := tx.Exec(ctx, `
		insert into pull_request_window_facts (repo, number, head_sha, unread, updated_at)
		values ($1, $2, $3, $4, clock_timestamp())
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

func recordWindowPullRequestEvent(ctx context.Context, db windowDB, e windowEnvelope) (bool, error) {
	number, err := e.number()
	if err != nil {
		return false, err
	}
	var draft, cross *bool
	if value, err := strconv.ParseBool(e.p["draft"]); err == nil {
		draft = &value
	}
	action := e.p["action"]
	switch action {
	case "ready_for_review":
		draft = new(false)
	case "converted_to_draft":
		draft = new(true)
	}
	move, push := action == "enqueued" || action == "dequeued", action == "synchronize"
	base := e.p["base_ref"]
	eventAt := envelopeTime(e.p["updated_at"])
	if headRepo := e.p["head_repo"]; headRepo != "" {
		cross = new(!headInOwnRepository(e.p["repo"], headRepo))
	}
	stackRead := e.p["stack_read"] == "true"
	canObserveBase := base != "" && (stackRead || action == "edited")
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
	changedFiles, additions, deletions := windowCount(e.p["changed_files"]), windowCount(e.p["additions"]), windowCount(e.p["deletions"])
	return writeWindowFacts(ctx, db, e.repo, number, head, false, func(tx pgx.Tx) (bool, error) {
		requested := false
		if move || push || canObserveBase {
			tag, err := tx.Exec(ctx, `
				update pull_request_window_facts set queue_request = nextval('merge_window_queue_requests')
				where repo = $1 and number = $2 and
					($3 or ((queued or queue_request is not null) and
						($4 or ($5 and stack_base <> '' and stack_base <> $6 and
							($7::timestamptz is null or event_at is null or $7 >= event_at)))))`,
				e.repo, number, move, push, canObserveBase, base, eventAt)
			if err != nil {
				return false, err
			}
			if requested = tag.RowsAffected() > 0; requested {
				if _, err := tx.Exec(ctx, `select pg_notify($1, $2)`, MergeWindowRefreshChannel, e.repo); err != nil {
					return false, err
				}
			}
		}
		countAssignments := ""
		args := []any{e.repo, number, head, draft, cross, stackRead, base, stack, trunk, eventAt, clear, e.p["state"] == "open",
			windowNames(mergewindow.UnreadState, mergewindow.UnreadApprovalCheck, mergewindow.UnreadStack)}
		if changedFiles != nil || additions != nil || deletions != nil {
			countAssignments = `
				changed_files = case when $14::bigint is not null then $14 when $3 <> '' and $3 <> f.head_sha then null else f.changed_files end,
				additions = case when $15::bigint is not null then $15 when $3 <> '' and $3 <> f.head_sha then null else f.additions end,
				deletions = case when $16::bigint is not null then $16 when $3 <> '' and $3 <> f.head_sha then null else f.deletions end,
				file_counts_read_at = stamp.written_at,`
			args = append(args, changedFiles, additions, deletions)
		} else if head != "" {
			// If this event advances the head, discard the old head's counts in the same transaction.
			if _, err := tx.Exec(ctx, `
				update pull_request_window_facts
				set changed_files = null, additions = null, deletions = null, file_counts_read_at = null
				where repo = $1 and number = $2 and head_sha <> $3
					and ($4::timestamptz is null or event_at is null or $4 >= event_at)`,
				e.repo, number, head, eventAt); err != nil {
				return false, err
			}
		}
		tag, err := tx.Exec(ctx, `
			with stamp as materialized (select clock_timestamp() as written_at)
			update pull_request_window_facts f
			set head_sha = case when $3 <> '' then $3 else f.head_sha end,
				draft = coalesce($4, f.draft),
				cross_repository = coalesce($5, f.cross_repository),
				stack_head = case when $6 then $3 else f.stack_head end,
				stack_base = case when $6 then $7 else f.stack_base end,
				stack_number = case when $6 then $8 else f.stack_number end,
				stack_base_ref = case when $6 then $9 else f.stack_base_ref end,
				event_at = greatest(f.event_at, $10), `+countAssignments+`
				closed_head = case when $12 and $10::timestamptz is not null and (f.event_at is null or $10 > f.event_at)
					then null else f.closed_head end,
				updated_at = stamp.written_at,
				`+unreadSetDropping("f.", "'{}'", "$11", "(case when $3 <> '' and $3 <> f.head_sha then $13::text[] else '{}'::text[] end)", "null")+`
			from stamp
			where f.repo = $1 and f.number = $2 and ($10::timestamptz is null or f.event_at is null or $10 >= f.event_at)`, args...)
		if err != nil {
			return false, err
		}
		return requested || tag.RowsAffected() > 0, nil
	})
}

func recordWindowReview(ctx context.Context, db windowDB, e windowEnvelope) (bool, error) {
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
		return false, fmt.Errorf("%w: window review has no review id", errWindowMalformed)
	}
	submitted, parseErr := time.Parse(time.RFC3339Nano, e.p["submitted_at"])
	if parseErr != nil && action != "dismissed" {
		return false, fmt.Errorf("%w: window review submitted_at: %w", errWindowMalformed, parseErr)
	}
	keyed := e.p["author"] != "" && parseErr == nil
	dismissal := action == "dismissed"
	return writeWindowFacts(ctx, db, e.repo, number, e.p["head_sha"], dismissal, func(tx pgx.Tx) (bool, error) {
		if !dismissal {
			if _, err := tx.Exec(ctx, `
				with stamp as materialized (select clock_timestamp() as written_at)
				update pull_request_window_facts f
				set updated_at = stamp.written_at
				from stamp where f.repo = $1 and f.number = $2`, e.repo, number); err != nil {
				return false, err
			}
		}
		switch {
		case action == "dismissed" && !keyed:
			if _, err := tx.Exec(ctx, `
				update pull_request_reviews set state = 'DISMISSED'
				where repo = $1 and number = $2 and review_id = $3`, e.repo, number, id); err != nil {
				return false, err
			}
		case action == "dismissed":
			state = "DISMISSED"
			fallthrough
		default:
			if err := writeWindowReview(ctx, tx, PullRequestReview{Repo: e.repo, Number: number, Reviewer: e.p["author"],
				ReviewID: id, State: state, CommitSHA: e.p["commit_id"], SubmittedAt: submitted}, false); err != nil {
				return false, err
			}
		}
		if _, err := tx.Exec(ctx, `select pg_notify($1, $2)`, MergeWindowRefreshChannel, e.repo); err != nil {
			return false, err
		}
		return true, nil
	})
}

func askWindowApprovalCheckRead(ctx context.Context, tx pgx.Tx, repo string, number int, head, name string, run cievents.RunRef) (bool, error) {
	tag, err := tx.Exec(ctx, `
		with asked as (
			update pull_request_window_facts f set approval_check_asked = $4, approval_check_asked_at = clock_timestamp()
			where f.repo = $1 and f.number = $2 and f.head_sha = $3 and $4 > coalesce(f.approval_check_asked, 0)
				and not coalesce(f.approval_check_head = f.head_sha and f.approval_check_name = $5
					and (f.approval_check_run_id > $4 or f.approval_check_run_id = $4 and (f.approval_check_conclusion is not null or not $6)), false)
				and exists (select from merge_window_repositories w where w.repo = f.repo and $5 = any(w.required_checks))
			returning f.repo)
		select pg_notify($7, repo) from asked`,
		repo, number, head, run.ID, name, run.Conclusion != "", MergeWindowRefreshChannel)
	return tag.RowsAffected() > 0, err
}

func recordWindowMergeGroup(ctx context.Context, db windowDB, e windowEnvelope) (bool, error) {
	head := e.p["head_sha"]
	if head == "" {
		return false, nil
	}
	var statement string
	switch e.p["action"] {
	case "checks_requested":
		statement = `
			insert into merge_window_merge_groups as kept (repo, head_sha, head_ref, base_sha) values ($1, $2, $3, $4)
			on conflict (repo, head_sha) do update
			set head_ref = excluded.head_ref, base_sha = excluded.base_sha
			where kept.head_ref = '' and excluded.head_ref <> ''`
	case "destroyed":
		statement = `
			insert into merge_window_merge_groups as kept (repo, head_sha, head_ref, base_sha, destroyed_at) values ($1, $2, $3, $4, now())
			on conflict (repo, head_sha) do update
			set head_ref = case when kept.head_ref = '' and excluded.head_ref <> '' then excluded.head_ref else kept.head_ref end,
				base_sha = case when kept.head_ref = '' and excluded.head_ref <> '' then excluded.base_sha else kept.base_sha end,
				destroyed_at = coalesce(kept.destroyed_at, excluded.destroyed_at)
			where kept.destroyed_at is null or (kept.head_ref = '' and excluded.head_ref <> '')`
	default:
		return false, nil
	}
	tag, err := db.Exec(ctx, statement, e.repo, head, e.p["head_ref"], e.p["base_sha"])
	return tag.RowsAffected() > 0, err
}

var errWindowBasePushNotRecorded = errors.New("merge window base branch move was not recorded")

func recordWindowPush(ctx context.Context, db windowDB, e windowEnvelope) (bool, error) {
	ref, before, after := e.p["ref"], e.p["before"], e.p["after"]
	var invalidated bool
	var invalidationErr error
	if branch, moved := windowPushMovesBase(e.p); moved {
		invalidated, invalidationErr = markWindowBaseForcePush(ctx, db, e, branch)
		if invalidationErr != nil {
			invalidationErr = fmt.Errorf("%w: %s %s: %w", errWindowBasePushNotRecorded, e.repo, ref, invalidationErr)
		}
	}
	if e.p["code_owners_owed"] != "false" {
		if _, err := db.Exec(ctx, `
			update merge_window_repositories set code_owners_owed = true
			where repo = $1 and 'refs/heads/' || default_branch = $2 and not code_owners_owed`, e.repo, ref); err != nil {
			return invalidated, errors.Join(invalidationErr, err)
		}
	}
	tag, err := db.Exec(ctx, `
		update merge_window_repositories set base_sha = $3, base_moved_at = clock_timestamp()
		where repo = $1 and 'refs/heads/' || default_branch = $2 and base_sha = $4 and $4 <> ''`,
		e.repo, ref, after, before)
	return invalidated || tag.RowsAffected() > 0, errors.Join(invalidationErr, err)
}

func windowPushMovesBase(p map[string]string) (string, bool) {
	before, after, forced := p["before"], p["after"], p[contracts.GithubPushForcedField]
	moved := forced == "true" || commitid.Zero(before) || commitid.Zero(after) ||
		(forced == "" && before != "" && after != "" && before != after)
	branch, isBranch := strings.CutPrefix(p["ref"], "refs/heads/")
	return branch, isBranch && branch != "" && moved
}

func windowBaseLockKey(repo string) string {
	return "merge_window_base:" + repo
}

func lockWindowBase(ctx context.Context, q store.LockWaiter, repo string) error {
	return store.ExecLockWait(ctx, q, `select pg_advisory_xact_lock(hashtextextended($1, 0))`, windowBaseLockKey(repo))
}

func markWindowBaseForcePush(ctx context.Context, db windowDB, e windowEnvelope, branch string) (bool, error) {
	if err := lockWindowBase(ctx, db, e.repo); err != nil {
		return false, err
	}
	var wrote bool
	err := appliedOnce(ctx, db, "merge_window_base_force_push", func(q dbWriter) error {
		err := q.QueryRow(ctx, `
		with marked as (
			insert into merge_window_base_force_pushes as kept (repo, base_ref, pushed_at, invalidated_at, uncertain)
			values ($1, $2, coalesce($3::timestamptz, '-infinity'), clock_timestamp(), $4)
			on conflict (repo, base_ref) do update
			set pushed_at = greatest(kept.pushed_at, excluded.pushed_at),
				invalidated_at = greatest(kept.invalidated_at, clock_timestamp()), uncertain = excluded.uncertain
			where $3::timestamptz is null or excluded.pushed_at >= kept.pushed_at
			returning repo, base_ref
		)
		select true, case when exists (
			select from pull_request_heads h where lower(h.repo) = lower(m.repo)
				and h.state = 'open' and h.base_ref = m.base_ref
		) or exists (
			select from pull_request_window_files f where f.repo = m.repo and f.base_ref = m.base_ref
		) then pg_notify($5, m.repo) end from marked m`,
			e.repo, branch, envelopeTime(e.p["pushed_at"]), e.p[contracts.GithubPushForcedField] == "", mergewindow.MergeWindowChannel).Scan(&wrote, nil)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		return err
	})
	return wrote, err
}

func writeWindowReview(ctx context.Context, tx pgx.Tx, r PullRequestReview, writeAccess bool) error {
	_, err := tx.Exec(ctx, `
		insert into pull_request_reviews (repo, number, reviewer, review_id, state, commit_sha, submitted_at, write_access)
		values ($1, $2, $3, $4, $5, $6, $7, $8)
		on conflict (repo, number, reviewer) do update
		set review_id = excluded.review_id, state = excluded.state, commit_sha = excluded.commit_sha, submitted_at = excluded.submitted_at,
			write_access = excluded.write_access
		where (excluded.submitted_at, excluded.review_id, excluded.state = 'DISMISSED')
			> (pull_request_reviews.submitted_at, pull_request_reviews.review_id, pull_request_reviews.state = 'DISMISSED')`,
		r.Repo, r.Number, windowReviewer(r.Reviewer), r.ReviewID, r.State, r.CommitSHA, r.SubmittedAt, writeAccess)
	return err
}

// DoubtApprovals has the window read the pull requests numbers of repo again before the merge bot may
// take one of them. GitHub did not take their approvals as the window has stored them, and no event says
// why, so what is stored stays wrong until a read. Their reviews count as unread at once, and so does
// the run of the approval check where the deployment has one. A read that began before tx stores nothing.
func DoubtApprovals(ctx context.Context, tx pgx.Tx, repo string, numbers []int, check mergewindow.ApprovalCheck, cause string) error {
	repo = strings.ToLower(repo)
	if _, err := tx.Exec(ctx, `
		select from pull_request_window_facts where repo = $1 and number = any($2::integer[]) order by number for update`, repo, numbers); err != nil {
		return err
	}
	set, args := `updated_at = clock_timestamp()`, []any{repo, numbers}
	if check.Name != "" {
		set += `, approval_check_asked_at = clock_timestamp(), ` + unreadSet("$3", "$4", "$5")
		args = append(args, windowNames(mergewindow.UnreadApprovalCheck), windowNames(), windowCauses(cause, mergewindow.UnreadApprovalCheck))
	}
	if _, err := tx.Exec(ctx, `
		update pull_request_window_facts set `+set+` where repo = $1 and number = any($2::integer[])`, args...); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
		update pull_request_reviews r set write_access = false
		where r.repo = $1 and r.number = any($2::integer[]) and r.state in ('APPROVED', 'CHANGES_REQUESTED')`, repo, numbers); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `select pg_notify($1, $2)`, MergeWindowRefreshChannel, repo)
	return err
}

// ApprovalsDoubted answers whether a pull request among numbers has an approval that no read has
// confirmed: a review in review mode, and the run of the approval check in check mode.
func ApprovalsDoubted(ctx context.Context, q store.Queryer, repo string, numbers []int, reviews, checks bool) (bool, error) {
	var doubted bool
	err := q.QueryRow(ctx, `
		select exists (select from pull_request_reviews r where $3 and r.repo = $1 and r.number = any($2::integer[]) and `+unconfirmedReview+`)
			or exists (select from pull_request_window_facts f where $4 and f.repo = $1 and f.number = any($2::integer[]) and $5 = any(f.unread))`,
		strings.ToLower(repo), numbers, reviews, checks, mergewindow.UnreadApprovalCheck).Scan(&doubted)
	return doubted, err
}

// StoredApprovals is the approvals of the pull requests numbers of repo that a read has confirmed.
func StoredApprovals(ctx context.Context, q store.Queryer, repo string, numbers []int) (map[int][]mergewindow.Approval, error) {
	rows, err := q.Query(ctx, `
		select r.number, r.reviewer, r.commit_sha, r.review_id, r.submitted_at from pull_request_reviews r
		where r.repo = $1 and r.number = any($2::integer[]) and r.state = 'APPROVED' and r.write_access`, strings.ToLower(repo), numbers)
	if err != nil {
		return nil, err
	}
	approvals := map[int][]mergewindow.Approval{}
	var number int
	var a mergewindow.Approval
	_, err = pgx.ForEachRow(rows, []any{&number, &a.Reviewer, &a.Commit, &a.ReviewID, &a.At}, func() error {
		approvals[number] = append(approvals[number], a)
		return nil
	})
	return approvals, err
}

// StoredApprovalsJudged answers whether each pull request among numbers has a confirmed approval, and the
// store has taken nothing about it since at. Every write of a review also writes the facts' updated_at.
func StoredApprovalsJudged(ctx context.Context, q store.Queryer, repo string, numbers []int, at time.Time) (bool, error) {
	var judged bool
	err := q.QueryRow(ctx, `
		select count(*) = cardinality($2::integer[]) from unnest($2::integer[]) as m (number)
		where exists (select from pull_request_window_facts f where f.repo = $1 and f.number = m.number and f.updated_at <= $3)
			and exists (select from pull_request_reviews r where r.repo = $1 and r.number = m.number and r.state = 'APPROVED' and r.write_access)`,
		strings.ToLower(repo), numbers, at).Scan(&judged)
	return judged, err
}

func windowReviewer(login string) string {
	return strings.TrimSuffix(login, "[bot]")
}

// ReadWindow answers every open pull_request_heads row of repo whose base_ref is the default
// branch, whose facts' stack_base_ref is, or whose stack is not read now (windowMayLandOnDefault),
// and that has an approval a writers-only read returned (pull_request_reviews.write_access), is
// queued, has its reviews unread, an approval no writers-only read has returned among the reasons,
// or has a queue place no read has answered (windowSubject);
// and every open row a chain from one of those reaches by head_ref, up to the default branch. A
// chain steps onto one pull request for each head branch, the one windowLayers chooses, which each
// answer marks SelectedLayer: never a fork's, since a fork's branch of the same name is no layer.
// Before the reconcile's first complete read the default branch is unknown: every approved,
// queued, reviews-unread or queue-unread row is then a subject, and no chain is walked. Each pull
// request's facts are those of its current head (readWindowPullRequests). Beside them it answers
// the open merge groups with the CI serving mode (WindowRead.EventCIEvidence), the merge queue the
// last queue read recorded (merge_window_queues), and the code owners the reconcile last read, with
// each pull request's files (readWindowCodeOwners). It closes each cursor before asking for the
// next, so it works on a transaction too. It reads no pull request's linking issue
// (WindowPullRequest.linkedFrom) and takes no approval check, so it answers every repository as one
// in review mode: Attributor.LoadWindowSnapshot reads the same rows with both (readWindow).
// Raw CI candidates are materialized before freshness checks so malformed historical or
// unselected payloads cannot fail a current head's read. A second materialization keeps the
// selected projection and its freshness checks from being produced again during outer rescans.
func ReadWindow(ctx context.Context, q store.Queryer, repo string) (WindowRead, error) {
	return readWindow(ctx, q, windowPullRequests, repo, mergewindow.ApprovalCheck{}, false)
}

// ReadWindowRepository answers repo's row of merge_window_repositories, nil where no read recorded
// one.
func ReadWindowRepository(ctx context.Context, q store.Queryer, repo string) (*WindowRepository, error) {
	var repository WindowRepository
	var mergeQueue *bool
	err := q.QueryRow(ctx, `
		select repo, default_branch, base_sha, required_checks, read_at, required_check_apps, merge_queue,
			required_approving_review_count, require_code_owner_review, require_last_push_approval, required_review_thread_resolution,
			required_reviewers, reviews_read, coalesce(private, false), github_readiness_complete_at
		from merge_window_repositories where repo = $1`, strings.ToLower(repo)).
		Scan(&repository.Repo, &repository.DefaultBranch, &repository.BaseSHA, &repository.RequiredChecks, &repository.ReadAt,
			&repository.Rules.CheckApps, &mergeQueue,
			&repository.Reviews.Approvals, &repository.Reviews.CodeOwners, &repository.Reviews.LastPushApproval, &repository.Reviews.ThreadResolution,
			&repository.Reviews.RequiredReviewers, &repository.ReviewsRead, &repository.Private, &repository.GitHubReadinessCompleteAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	repository.Rules.Read, repository.Rules.MergeQueue = mergeQueue != nil, mergeQueue != nil && *mergeQueue
	return &repository, nil
}

func readWindow(ctx context.Context, q store.Queryer, pulls, repo string, check mergewindow.ApprovalCheck, every bool) (WindowRead, error) {
	read := WindowRead{ApprovalCheck: check, claimsOnly: every}
	repository, err := ReadWindowRepository(ctx, q, repo)
	if err != nil {
		return read, err
	}
	read.Repository = repository
	all, err := readWindowPullRequests(ctx, q, pulls, repo)
	if err != nil {
		return read, err
	}
	byHeadRef := windowLayers(all)
	selected := make([]bool, len(all))
	for i, p := range all {
		if !windowSubject(p, read.Repository, check) && !(every && windowEverySubject(p, read.Repository)) {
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
			layer, found := byHeadRef[p.Head.HeadRef]
			p.SelectedLayer = found && layer == i
			read.PullRequests = append(read.PullRequests, p)
		}
	}
	if err := readWindowCodeOwners(ctx, q, &read, repo); err != nil {
		return read, err
	}
	if err := q.QueryRow(ctx, `
		select array(select head_sha from merge_window_merge_groups
			where repo = $1 and destroyed_at is null order by head_sha), `+cievents.ServingSelect, repo).Scan(&read.MergeGroups, &read.EventCIEvidence); err != nil {
		return read, err
	}
	var queueReadAt time.Time
	var entries []windowQueueEntry
	switch err := q.QueryRow(ctx, `select read_at, entries from merge_window_queues where repo = $1`, repo).Scan(&queueReadAt, &entries); {
	case errors.Is(err, pgx.ErrNoRows):
		return read, nil
	case err != nil:
		return read, err
	}
	read.QueueReadAt = &queueReadAt
	for _, e := range entries {
		read.Queue = append(read.Queue, mergewindow.QueueEntry{Number: e.Number, Position: e.Position, Head: e.Head, Group: e.Group, State: e.State, AgainstHeld: e.AgainstHeld})
	}
	return read, nil
}

func windowLayers(all []WindowPullRequest) map[string]int {
	byHeadRef := make(map[string]int, len(all))
	for i, p := range all {
		if p.closedRead || p.cross != nil && *p.cross {
			continue
		}
		if taken, ok := byHeadRef[p.Head.HeadRef]; ok && (all[taken].cross != nil || p.cross == nil) {
			continue
		}
		byHeadRef[p.Head.HeadRef] = i
	}
	return byHeadRef
}

func windowSubject(p WindowPullRequest, repository *WindowRepository, check mergewindow.ApprovalCheck) bool {
	approved := slices.ContainsFunc(p.Reviews, func(r PullRequestReview) bool { return r.State == "APPROVED" })
	reviewsUnread := p.Facts != nil && slices.Contains(p.Facts.Unread, mergewindow.UnreadReviews)
	queueUnread := p.Facts != nil && slices.Contains(p.Facts.Unread, mergewindow.UnreadQueue)
	if !approved && !reviewsUnread && !queueUnread && (p.Facts == nil || !p.Facts.Queued) && !windowCheckEvidence(p, repository, check) {
		return false
	}
	return windowMayLandOnDefault(p, repository)
}

func windowEverySubject(p WindowPullRequest, repository *WindowRepository) bool {
	if p.Facts != nil && p.Facts.Draft != nil && *p.Facts.Draft {
		return false
	}
	return windowMayLandOnDefault(p, repository)
}

func windowMayLandOnDefault(p WindowPullRequest, repository *WindowRepository) bool {
	if repository == nil || p.Head.BaseRef == repository.DefaultBranch {
		return true
	}
	known := p.Facts != nil && p.Facts.StackHead == p.Head.HeadSHA && p.Facts.StackBase == p.Head.BaseRef &&
		!slices.Contains(p.Facts.Unread, mergewindow.UnreadStack)
	return !known || (p.Facts.StackBaseRef != nil && *p.Facts.StackBaseRef == repository.DefaultBranch)
}

func windowCheckEvidence(p WindowPullRequest, repository *WindowRepository, check mergewindow.ApprovalCheck) bool {
	if repository == nil || !check.CheckMode(repository.RequiredChecks) {
		return false
	}
	run, unread := windowApprovalCheck(p, check)
	return run != nil || unread
}

func windowApprovalCheck(p WindowPullRequest, check mergewindow.ApprovalCheck) (*mergewindow.ApprovalCheckRun, bool) {
	f := p.Facts
	if f == nil {
		return nil, false
	}
	switch read := f.approvalCheck; {
	case slices.Contains(f.Unread, mergewindow.UnreadApprovalCheck):
		return nil, true
	case read != nil && read.head == p.Head.HeadSHA && read.name == check.Name:
		if windowApprovalCheckOvertaken(f, p.Head.HeadSHA, check.Name, read.run) ||
			f.ChecksHead == p.Head.HeadSHA && slices.ContainsFunc(f.checkRuns, func(c cievents.RunRef) bool { return c.Name == check.Name && c.Unresolved }) {
			return nil, true
		}
		return read.run, false
	case read != nil && read.run != nil:
		return nil, true
	}
	named := f.ChecksHead == p.Head.HeadSHA && slices.ContainsFunc(f.checkRuns, func(run cievents.RunRef) bool { return run.Name == check.Name })
	return nil, named
}

func windowApprovalCheckOvertaken(f *WindowFacts, head, name string, run *mergewindow.ApprovalCheckRun) bool {
	if f.ChecksHead != head {
		return false
	}
	var read int64
	if run != nil {
		read = run.ID
	}
	return slices.ContainsFunc(f.checkRuns, func(c cievents.RunRef) bool {
		return c.Name == name && (c.ID > read && c.ID > f.approvalCheckAnswered ||
			run != nil && c.ID == run.ID && c.Conclusion != run.Conclusion)
	})
}

const unconfirmedReview = `r.state in ('APPROVED', 'CHANGES_REQUESTED') and not r.write_access`

const unconfirmedApproval = `exists (select from pull_request_reviews r
	where r.repo = f.repo and r.number = f.number and ` + unconfirmedReview + `)`

func readWindowPullRequests(ctx context.Context, q store.Queryer, pulls, repo string) ([]WindowPullRequest, error) {
	rows, err := q.Query(ctx, pulls, repo, mergewindow.UnreadQueue,
		mergewindow.MergeableConflicting, mergewindow.MergeableYes, mergewindow.MergeableUnknown)
	if err != nil {
		return nil, err
	}
	all, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (WindowPullRequest, error) {
		var p WindowPullRequest
		var f WindowFacts
		var factsHead, checksHead *string
		var queueWaits, checksUnread bool
		var settlement []byte
		var causes map[string]string
		var checkHead, checkName, checkConclusion *string
		var checkRun, checkApp *int64
		var checkCompleted *time.Time
		var mergeableReadAt *time.Time
		if err := row.Scan(&p.Head.Repo, &p.Head.Number, &p.Head.HeadSHA, &p.Head.HeadRef, &p.Head.BaseRef, &p.Head.State,
			&p.Head.IssueKey, &p.Head.AttributionSource, &p.Head.Title, &p.Head.URL,
			&p.Head.CheckedAt, &p.LinkReadOwed, &factsHead, &f.Draft, &f.Queued, &f.QueueHead, &queueWaits,
			&f.queueStay,
			&f.StackHead, &f.StackBase, &f.StackNumber, &f.StackBaseRef, &f.Unread, &causes, &p.cross, &p.closedRead, &f.Mergeable, &mergeableReadAt,
			&checksHead, &settlement, &checksUnread, &f.EventCIEvidence, &p.linkedFrom, &p.claimIssue, &p.claimDeclared,
			&checkHead, &checkName, &checkRun, &checkApp, &checkConclusion, &checkCompleted, &f.approvalCheckAnswered, &f.ReviewDecision, &f.Labels, &f.GitHubReadiness); err != nil {
			return p, err
		}
		if factsHead == nil {
			return p, nil
		}
		f.HeadSHA = *factsHead
		for _, fact := range f.Unread {
			if cause := causes[fact]; cause != "" {
				f.addCause(fact, cause)
			}
		}
		if mergeableReadAt != nil {
			f.MergeableReadAt = *mergeableReadAt
		}
		if checkHead != nil && checkName != nil {
			f.approvalCheck = &windowApprovalCheckRead{head: *checkHead, name: *checkName}
			if checkRun != nil && checkApp != nil {
				run := &mergewindow.ApprovalCheckRun{Head: *checkHead, AppID: *checkApp, ID: *checkRun}
				if checkConclusion != nil && checkCompleted != nil {
					run.Conclusion, run.CompletedAt = *checkConclusion, *checkCompleted
				}
				f.approvalCheck.run = run
			}
		}
		if checksHead != nil {
			f.ChecksHead = *checksHead
			if f.EventCIEvidence {
				var view cievents.WindowChecks
				if err := json.Unmarshal(settlement, &view); err != nil {
					return p, fmt.Errorf("read event checks of #%d at %s: %w", p.Head.Number, *checksHead, err)
				}
				f.FailedChecks, f.PassedChecks, f.RunningChecks, f.SuccessfulChecks = windowCheckLists(view)
				f.CheckRuns = windowPullRequestCheckRuns(view)
				f.checkRuns = view.Runs
				f.NotPassedChecks = view.NotPassed
			} else {
				var view cistore.Summary
				if err := json.Unmarshal(settlement, &view); err != nil {
					return p, fmt.Errorf("read legacy checks of #%d at %s: %w", p.Head.Number, *checksHead, err)
				}
				f.FailedChecks, f.PassedChecks, f.RunningChecks, f.SuccessfulChecks = windowCheckResults(view)
				f.CheckRuns = legacyWindowCheckRuns(view)
				for _, run := range view.CheckRuns {
					f.checkRuns = append(f.checkRuns, cievents.RunRef{ID: int64(run.ID), Name: run.Name, Conclusion: run.Conclusion})
				}
			}
		}
		if checksUnread {
			f.Unread = append(f.Unread, mergewindow.UnreadChecks)
			if cause := causes[windowChecksSourceCauseKey(p.Head.HeadSHA, !f.EventCIEvidence)]; cause != "" {
				f.addCause(mergewindow.UnreadChecks, cause)
			}
		}
		if queueWaits {
			f.Unread = append(f.Unread, mergewindow.UnreadQueue)
		}
		slices.Sort(f.Unread)
		f.Unread = slices.Compact(f.Unread)
		p.Facts = &f
		return p, nil
	})
	if err != nil {
		return nil, err
	}
	byNumber := make(map[int]int, len(all))
	for i, p := range all {
		byNumber[p.Head.Number] = i
	}
	rows, err = q.Query(ctx, `
		select r.number, r.reviewer, r.review_id, r.state, r.commit_sha, r.submitted_at, `+unconfirmedReview+`
		from pull_request_reviews r join pull_request_heads h on lower(h.repo) = lower(r.repo) and h.number = r.number
		where r.repo = $1 and h.state = 'open'
		order by r.number, r.reviewer`, repo)
	if err != nil {
		return nil, err
	}
	r := PullRequestReview{Repo: repo}
	var unconfirmed bool
	if _, err := pgx.ForEachRow(rows, []any{&r.Number, &r.Reviewer, &r.ReviewID, &r.State, &r.CommitSHA, &r.SubmittedAt, &unconfirmed}, func() error {
		i, ok := byNumber[r.Number]
		switch {
		case !ok:
		case !unconfirmed:
			all[i].Reviews = append(all[i].Reviews, r)
		default:
			p := &all[i]
			if p.Facts == nil {
				p.Facts = &WindowFacts{Unread: []string{mergewindow.UnreadState}}
			}
			if k, found := slices.BinarySearch(p.Facts.Unread, mergewindow.UnreadReviews); !found {
				p.Facts.Unread = slices.Insert(p.Facts.Unread, k, mergewindow.UnreadReviews)
			}
			if _, given := p.Facts.UnreadCauses[mergewindow.UnreadReviews]; !given {
				opinion := "approval"
				if r.State == "CHANGES_REQUESTED" {
					opinion = "request for changes"
				}
				p.Facts.addCause(mergewindow.UnreadReviews, fmt.Sprintf("%s's %s, which a review event recorded, is one no writers-only read has returned yet", r.Reviewer, opinion))
			}
		}
		return nil
	}); err != nil {
		return nil, err
	}
	return all, nil
}

func windowPullRequestsQuery(linkedFrom string, claims bool) string {
	claim := `null::text, false`
	if claims {
		claim = `merge_bot_claimed_issue(h), exists (select from merge_bot_pull_request_claims k
				where k.repo = h.repo and k.number = h.number and k.body_issue_key <> '')`
	}
	return `
		with window_ci_candidates as materialized (
			select c.repo, c.number, c.head_sha, c.settlement, c.unread, mode.serving as event_source
			from pull_request_window_checks c cross join ci_lane_serving mode
			where not mode.serving and c.repo = $1 and exists (
				select from pull_request_heads h where lower(h.repo) = lower($1) and h.state = 'open'
					and h.number = c.number and h.head_sha = c.head_sha)
			union all
			select c.repo, c.number, c.head_sha, c.settlement, c.unread, mode.serving as event_source
			from pull_request_event_window_checks c cross join ci_lane_serving mode
			where mode.serving and c.repo = $1 and exists (
				select from pull_request_heads h where lower(h.repo) = lower($1) and h.state = 'open'
					and h.number = c.number and h.head_sha = c.head_sha)
		), window_ci_checks as materialized (
			select c.repo, c.number, c.head_sha, c.settlement, c.unread
			from window_ci_candidates c
			where case when c.event_source then ci_window_evidence_current(c.repo, c.head_sha, c.settlement) else true end
		)
		select h.repo, h.number, h.head_sha, h.head_ref, h.base_ref, h.state, h.issue_key, h.attribution_source, h.title, h.url,
			h.checked_at, exists (select from pull_request_link_reads l where l.repo = lower(h.repo) and l.number = h.number),
			f.head_sha, f.draft, coalesce(f.queued, false), coalesce(f.queue_head, ''),
			f.queue_request is not null or coalesce(f.queued and f.queue_head <> h.head_sha, false),
			coalesce(f.queued and f.queue_head = h.head_sha and f.queue_request is null
				and $2 = any(f.unread)
				and (h.base_ref = w.default_branch or
					(f.stack_head = h.head_sha and f.stack_base = h.base_ref
						and f.stack_number is not null and f.stack_base_ref = w.default_branch)), false),
			coalesce(f.stack_head, ''), coalesce(f.stack_base, ''), f.stack_number, f.stack_base_ref, f.unread, f.unread_causes, f.cross_repository,
			coalesce(f.closed_head = f.head_sha, false),
			case
				when f.conflicting_head = h.head_sha and f.conflicting_base_ref = h.base_ref then $3::text
				when f.mergeable_head = h.head_sha and f.mergeable_base_ref = h.base_ref then $4::text
				else $5::text
			end, f.mergeable_read_at,
			c.head_sha, c.settlement, coalesce(c.unread, true), mode.serving,
			` + linkedFrom + `, ` + claim + `,
			f.approval_check_head, f.approval_check_name, f.approval_check_run_id, f.approval_check_app_id,
			f.approval_check_conclusion, f.approval_check_completed_at,
			coalesce(f.approval_check_answered, 0),
			case when f.review_decision_head = h.head_sha then coalesce(f.review_decision, '') else '' end,
			f.labels,
			case when f.github_readiness->>'head' = h.head_sha and f.github_readiness->>'base_ref' = h.base_ref
				then f.github_readiness end
		from pull_request_heads h
		left join pull_request_window_facts f on f.repo = $1 and f.number = h.number
		left join merge_window_repositories w on w.repo = f.repo
		cross join ci_lane_serving mode
		left join window_ci_checks c on c.repo = $1 and c.number = h.number and c.head_sha = h.head_sha
		where lower(h.repo) = lower($1) and h.state = 'open' order by h.number`
}

var windowPullRequests = windowPullRequestsQuery("null::text", false)
