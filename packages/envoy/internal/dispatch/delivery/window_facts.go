package delivery

// The merge window's facts: what the window reads beside pull_request_heads, recorded from
// GitHub's events here and from the reconcile's reads (window_reconcile.go). Five tables hold
// them, and each carries the statement triggers merge_window_notify, which notify
// mergewindow.MergeWindowChannel for each statement that changes a row. A head's checks are reduced apart,
// by head (window_checks.go).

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
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// MergeWindowRefreshChannel wakes a GitHub read between complete passes. A queue move
// requests queue membership. Review events request current opinions. A read an event fenced
// off (writePull or markUnread) while an unconfirmed approval is pending also requests a
// writers-only review read.
// An issue write that owes the window the read of an open pull request whose link it changed
// (Attributor.QueueLinkedReads) requests that read, at its commit, and a read of those that took as
// many as it may while more were due asks for the next (WindowReconcile.readLinkedHeads). The
// payload names the repository.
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
// Unread, so Ready finds no queued basis on it. ChecksHead is the head row's head when a checks
// settlement or a CI record of that head was read, and "" while none was; FailedChecks are every
// failed check name there, PassedChecks every name that passed and RunningChecks every name still
// running (window_checks.go, windowCheckResults), and Unread holds mergewindow.UnreadChecks while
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
// which can also include neutral and skipped runs. StatusContexts are the contexts of the
// commit statuses of that view, sorted, each once, nil where it holds none. CheckRuns are the
// view's newest run of each check name by each App, each with its App and failed by its own
// conclusion (windowPullRequestCheckRuns).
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
	queueStay             bool // unread place at this head on the repository's queue, with no pending move
	FailedChecks          []string
	PassedChecks          []string
	RunningChecks         []string
	SuccessfulChecks      []string
	StatusContexts        []string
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
	GitHubReadiness       *mergewindow.GitHubReadiness
	approvalCheck         *windowApprovalCheckRead
	approvalCheckAnswered int64
	checkRuns             []cistore.CheckRunRef
}

func (f *WindowFacts) addCause(fact, cause string) {
	if f.UnreadCauses == nil {
		f.UnreadCauses = map[string]string{}
	}
	f.UnreadCauses[fact] = cause
}

// CI failures and missing records must not be attributed to a different head.
func windowChecksCauseKey(head string) string {
	return mergewindow.UnreadChecks + "@" + head
}

// windowApprovalCheckRead is the reconcile's stored approval check read, nil where it found none.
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
// owners, nil where none is recorded.
type WindowRead struct {
	Repository    *WindowRepository
	PullRequests  []WindowPullRequest
	MergeGroups   []string
	Queue         []mergewindow.QueueEntry
	QueueReadAt   *time.Time
	ApprovalCheck mergewindow.ApprovalCheck
	CodeOwners    *WindowCodeOwners
	claimsOnly    bool
}

// unreadSet is the assignments of one edit of a facts row's unread array and of its
// unread_causes, the one form every writer of the array uses: the array with the names of the
// text[] parameter add added and those of clear taken out, each name once, sorted; and the causes
// with the cause of each fact of add and of clear taken out, then the jsonb parameter causes put
// in, a cause by the name of each fact of add that a read gave one for (windowCauses). So a fact a
// statement marks unread keeps only the cause that mark gives it, one it clears keeps none, and no
// cause is kept against another fact. add and clear are windowNames, never null.
func unreadSet(add, clear, causes string) string {
	return unreadSetOf("", add, clear, causes)
}

// unreadSetOf is unreadSet reading the columns of table, as "f." or "pull_request_window_facts.",
// for a statement where the bare names are ambiguous: an upsert's do update, which also sees
// excluded.unread.
func unreadSetOf(table, add, clear, causes string) string {
	return unreadSetDropping(table, add, clear, "'{}'", causes)
}

// unreadSetDropping is unreadSetOf that also takes out the causes of the facts of the text[]
// expression drop, whose marks stay as they are: the answer a read of another head gave.
func unreadSetDropping(table, add, clear, drop, causes string) string {
	return "unread = array(select distinct u from unnest(" + table + "unread || " + add + "::text[]) u where not (u = any(" + clear + "::text[])) order by u), " +
		"unread_causes = (coalesce(" + table + "unread_causes, '{}'::jsonb) - (" + add + "::text[] || " + clear + "::text[] || " + drop + "::text[])) || coalesce(" + causes + "::jsonb, '{}'::jsonb)"
}

// windowNames is names as a text[] parameter: never nil, since a null array would empty the
// unread array unreadSet builds.
func windowNames(names ...string) []string {
	return append([]string{}, names...)
}

// windowCauses is the causes parameter of unreadSet that gives cause, as a facts row keeps it
// (windowStoredCause), to each of facts, and none where cause is "": never nil.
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

// windowVolatile matches the parts of an answer that change from one read to the next for one
// failure: the request id GitHub's GraphQL asks to be quoted when reporting an error; the request
// id and the time a secondary rate limit asks to be quoted to GitHub's support; the wait and the
// recorded time of a rate limit (githubapp.RateLimitError), and the reset time a limit GitHub names
// by its headers carries; and the addresses and ports of a connection that failed, the local one
// a new port each time and the remote one any of GitHub's addresses.
var windowVolatile = regexp.MustCompile(strings.Join([]string{
	"\\s*Please include `[^`]*` when reporting this issue\\.?",
	`(?i:\s*(?:If you reach out to GitHub Support for help, )?please include the request ID [0-9A-F:]+(?: and timestamp [0-9-]+ [0-9:]+ UTC)?\.?)`,
	`, next request in [^:;]+`,
	` recorded at \S+`,
	`(?:; )?X-RateLimit-Reset: \d+`,
	` (?:\S+->)?(?:\[[^\]\s]+\]|(?:\d{1,3}\.){3}\d{1,3}):\d+`,
}, "|"))

// windowStoredCause is cause as a facts row keeps it and a status names it: without its
// windowVolatile parts, so one failure at each read is one text, and a check run that names it is
// not patched for it again. The reconcile's log line keeps cause whole.
func windowStoredCause(cause string) string {
	return windowVolatile.ReplaceAllString(cause, "")
}

// RecordWindowEnvelope records one envelope payload's window facts for a repository in repos:
// kinds pr, review, checks, merge_group and push. Pushes can update the default branch's head
// or invalidate lists on any base branch. It answers whether it wrote a row. Intake.route records
// the already decoded payload (recordWindowFields) with the process's approval check, whose runs
// a settlement may ask the reconcile to read. RecordWindowEnvelope asks for no approval check.
//
// A pr event that applies, and every review the window records, touches the pull request's facts
// row (writeWindowFacts), so its updated_at is the time of the newest event and a reconcile read
// that began before it writes nothing over it (WindowReconcile). A row an event creates has its
// state unread until an event or a read gives its draft flag: a review says nothing of it. A
// checks settlement reduces into its head's checks (window_checks.go), which a newer or older
// read of the same head's CI record reduces into by the same order.
func RecordWindowEnvelope(ctx context.Context, pool *store.Pool, repos []string, payload string) (bool, error) {
	if len(repos) == 0 {
		return false, nil
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal([]byte(payload), &fields); err != nil {
		return false, err
	}
	return recordWindowFields(ctx, pool, repos, mergewindow.ApprovalCheck{}, flatPayload(fields), fields)
}

// windowEnvelope is one envelope a repository of the window's sent: the repository as the setting
// names it, the payload's string fields, and the payload as decoded.
type windowEnvelope struct {
	repo   string
	p      map[string]string
	fields map[string]json.RawMessage
}

// number is the envelope's pull request number. A payload that names none is malformed: the
// window can record nothing of it (errWindowMalformed).
func (e windowEnvelope) number() (int, error) {
	number, err := strconv.Atoi(e.p["number"])
	if err != nil || number <= 0 {
		return 0, fmt.Errorf("%w: window %s payload has no pull request number", errWindowMalformed, e.p["kind"])
	}
	return number, nil
}

// recordWindowFields is RecordWindowEnvelope over a payload already decoded: fields, and p, their
// flat string map (flatPayload), with check, the deployment's approval check, whose runs a checks
// settlement asks reads of (recordWindowChecks), each write on db: the pool, or the transaction of
// the event's apply (applyWindowSource), in which each write's own transaction is a savepoint. A
// repository outside repos records nothing.
func recordWindowFields(ctx context.Context, db windowDB, repos []string, check mergewindow.ApprovalCheck, p map[string]string, fields map[string]json.RawMessage) (bool, error) {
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
		return recordWindowChecks(ctx, db, e, check)
	case "merge_group":
		return recordWindowMergeGroup(ctx, db, e)
	case "push":
		return recordWindowPush(ctx, db, e)
	}
	return false, nil
}

// writeWindowFacts runs write in one transaction after creating or locking a pull request's facts
// row, with its state unread when new. The lock-only conflict arm leaves an existing row untouched;
// the touch arm moves updated_at alone.
// Stamp accepted events after this lock, not at transaction start: a reconcile read can start
// while the event waits. A dismissal touches the row, even when its opinion is older; a submitted
// review and a pull request event that applies stamp the row themselves. write answers whether
// it wrote.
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

// recordWindowPullRequestEvent writes a pr envelope's facts: its head, its draft flag (the
// payload's, or the one ready_for_review and converted_to_draft name), whether it comes from a
// fork, and its stack where the listener read one (stack_read; a payload without it is an older
// listener's, which leaves the stack as it was). Each pr envelope carries the head, the draft
// flag, the fork flag and the stack whole, so an envelope older than the newest event or read
// applied (event_at, GitHub's updated_at) writes none of them. Equal times apply, and an envelope
// with no time applies. One that moves the head takes out the reasons of the state, the stack and
// the approval check, which a read of the head it leaves gave (unread_causes): a mark stays, but no
// earlier head's reason shows beside it.
//
// A queue move, enqueued or dequeued, says nothing of the queue the window can keep: GitHub leaves
// updated_at as it is when a pull request enters or leaves the queue, so two moves of one pull
// request carry one time, and a late delivery of either would win. It is a reason to read the
// queue instead: it takes the next number of merge_window_queue_requests as the row's
// queue_request, whatever its time, which keeps the row's queue place unread until a read of the
// queue that began after it (WindowReconcile.readQueue), and notifies MergeWindowRefreshChannel,
// which wakes that read. A push (synchronize) is such a move only for a row the window holds as
// queued or waiting for a read of the queue, since GitHub takes a pushed pull request out of the
// queue: a push to any other row leaves what the window holds of the queue as true as it was.
// A current observation of a changed base also requires a new read. The first event carrying
// that base can arrive before the edit event. It cannot preserve the old queue place.
//
// Moves and pushes request a read even when their event is late. Only current base
// observations request a read for a retarget.
//
// An envelope that says the pull request is open, and is newer than the newest event or read
// applied, clears the head a read answered it closed at (closed_head, WindowReconcile.writePull):
// GitHub reopened it after that read. One of the read's own second, or with no time, cannot be
// ordered after the read, and one that says closed or no state (an older listener's) says nothing
// of a reopen, so each of those keeps closed_head, and the pull request stays out of every chain
// (windowLayers) until a read or a later event says it is open.
//
// A body (windowPullRequestFields) also gives GitHub's counts of the change, changed_files,
// additions and deletions, which key the head's files (readWindowCodeOwners). An envelope that
// gives none, a payload's, leaves the counts as they were at the same head, and none at a new head.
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
		// writeWindowFacts holds the current facts row before this statement samples its
		// shared clock stamp. Compare the envelope with that locked row, not with a
		// separate read taken before waiting for its lock.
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
				event_at = greatest(f.event_at, $10),
				changed_files = case when $14::bigint is not null then $14 when $3 <> '' and $3 <> f.head_sha then null else f.changed_files end,
				additions = case when $15::bigint is not null then $15 when $3 <> '' and $3 <> f.head_sha then null else f.additions end,
				deletions = case when $16::bigint is not null then $16 when $3 <> '' and $3 <> f.head_sha then null else f.deletions end,
				closed_head = case when $12 and $10::timestamptz is not null and (f.event_at is null or $10 > f.event_at)
					then null else f.closed_head end,
				updated_at = stamp.written_at,
				`+unreadSetDropping("f.", "'{}'", "$11", "(case when $3 <> '' and $3 <> f.head_sha then $13::text[] else '{}'::text[] end)", "null")+`
			from stamp
			where f.repo = $1 and f.number = $2 and ($10::timestamptz is null or f.event_at is null or $10 >= f.event_at)`,
			e.repo, number, head, draft, cross, stackRead, base, stack, trunk, eventAt, clear, e.p["state"] == "open",
			windowNames(mergewindow.UnreadState, mergewindow.UnreadApprovalCheck, mergewindow.UnreadStack), changedFiles, additions, deletions)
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
			// writeWindowFacts holds the row; stamp it after that lock.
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
			// A dismissal that names no author or time keys no reviewer's row: it dismisses the
			// review it names where a row holds it, and nothing else.
			if _, err := tx.Exec(ctx, `
				update pull_request_reviews set state = 'DISMISSED'
				where repo = $1 and number = $2 and review_id = $3`, e.repo, number, id); err != nil {
				return false, err
			}
		case action == "dismissed":
			// The dismissal is the reviewer's opinion of the review it names, at that review's time,
			// so a submission of the same review delivered after it is no later opinion and leaves it
			// dismissed (writeWindowReview), and a dismissal of an older review is refused.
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

// recordWindowChecks reduces a checks settlement into the checks of the head it settled
// (recordWindowObservation), whether or not that head is the pull request's head yet: a head's
// checks can settle before the push that makes it the head reaches Dispatch, and after its
// successor's. The settlement's check_runs_by_app, where it names them, gives the window the
// newest run of each check name by each App (windowAppRuns), which a required check that the rules
// pin to an App is judged by.
//
// Where check, the deployment's approval check, is configured, a settlement at the facts row's
// head that names a run of check's name also asks for one direct read of the pull request
// (askWindowApprovalCheckRead), which wakes a refresh (WindowReconcile.Refresh), so a run of the
// check counts at that refresh rather than at the next repair pass: the listener's CI record
// keys runs by name and names no App, so only GitHub's check run says whose run it is
// (windowApprovalCheckOf). The ask runs in the observation's transaction, after its checks row is
// written (recordWindowObservation), so its notifications go with the observation's commit.
func recordWindowChecks(ctx context.Context, db windowDB, e windowEnvelope, check mergewindow.ApprovalCheck) (bool, error) {
	number, err := e.number()
	if err != nil {
		return false, err
	}
	settlement, err := decodeWindowSettlement(e.fields)
	if err != nil {
		return false, fmt.Errorf("%w: %w", errWindowMalformed, err)
	}
	var asked bool
	var ask func(pgx.Tx) error
	if check.Name != "" {
		if i := slices.IndexFunc(settlement.CheckRuns, func(run cistore.CheckRunRef) bool { return run.Name == check.Name }); i >= 0 {
			run := settlement.CheckRuns[i]
			ask = func(tx pgx.Tx) (err error) {
				asked, err = askWindowApprovalCheckRead(ctx, tx, e.repo, number, e.p["sha"], check.Name, run)
				return err
			}
		}
	}
	wrote, err := recordWindowObservation(ctx, db, e.repo, number, e.p["sha"], settlement, ask)
	return wrote || asked && err == nil, err
}

// askWindowApprovalCheckRead asks for one direct read of repo's pull request number for run, a run
// of the approval check named name that a settlement at head names, and notifies
// MergeWindowRefreshChannel in the same statement: it records run's id as the row's
// approval_check_asked and the time as its approval_check_asked_at, which the refresh's read ends
// (WindowReconcile.answerApprovalCheckAsks, WindowReconcile.writePull). It asks only where head is
// the facts row's head, the repository's rules as its last complete read recorded them require the
// check (check mode), run's id is greater than every id asked for before (approval_check_asked,
// which only this writes), and the read stored at that head holds no newer run, nor this one
// completed where the settlement says it completed. So each run id asks at most once, a newer one
// asks again, and a run of that name by another App, which no read holds, asks at most once. No
// read writes approval_check_asked, so a read that stored run still running stops no ask of its
// completion. The ask moves no updated_at, so it fences off no read in flight, whose write ends
// only an ask recorded before that read began: this one stays due. It answers whether it asked.
func askWindowApprovalCheckRead(ctx context.Context, tx pgx.Tx, repo string, number int, head, name string, run cistore.CheckRunRef) (bool, error) {
	tag, err := tx.Exec(ctx, `
		with asked as (
			update pull_request_window_facts f set approval_check_asked = $4, approval_check_asked_at = clock_timestamp()
			where f.repo = $1 and f.number = $2 and f.head_sha = $3 and $4 > coalesce(f.approval_check_asked, 0)
				and not coalesce(f.approval_check_head = f.head_sha and f.approval_check_name = $5
					and (f.approval_check_run_id > $4 or f.approval_check_run_id = $4 and (f.approval_check_conclusion is not null or not $6)), false)
				and exists (select from merge_window_repositories w where w.repo = f.repo and $5 = any(w.required_checks))
			returning f.repo)
		select pg_notify($7, repo) from asked`,
		repo, number, head, int64(run.ID), name, run.Conclusion != "", MergeWindowRefreshChannel)
	return tag.RowsAffected() > 0, err
}

// decodeWindowSettlement is the part of a checks settlement's payload its order and its failed
// checks read: its check runs, generation and snapshot, its failed and cancelled groups as the
// listener classified them, its statuses and its runs by App (check_runs_by_app).
func decodeWindowSettlement(fields map[string]json.RawMessage) (cistore.Summary, error) {
	var s cistore.Summary
	for name, into := range map[string]any{"check_runs": &s.CheckRuns, "generation": &s.Generation, "snapshot": &s.Snapshot,
		"failed": &s.Failed, "cancelled": &s.Cancelled, "statuses": &s.Statuses, "check_runs_by_app": &s.CheckRunsByApp} {
		if raw, ok := fields[name]; ok {
			if err := json.Unmarshal(raw, into); err != nil {
				return cistore.Summary{}, fmt.Errorf("window checks settlement's %s: %w", name, err)
			}
		}
	}
	return s, nil
}

// recordWindowMergeGroup records a merge group GitHub asked checks of, and marks one GitHub
// destroyed. The destroyed row stays for as long as Dispatch's webhook redelivery can bring the
// group's checks_requested back (WindowReconcile.readQueue deletes it after that), so a queue read
// older than the event finds the group there and does not record it open again, and checks asked
// again of a destroyed group do not reopen it. GitHub's metadata replaces a queue fallback only;
// another delivery never replaces already recorded GitHub metadata.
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

// recordWindowPush moves the default branch's recorded head only from the head the push extends
// (its before): a push GitHub delivers late, or delivers again, never moves the base back, and
// the repair pass's read of the merge queue, which answers the base, settles any base no push
// extends (WindowReconcile.Repair). A push that moves the base records when (base_moved_at): every
// mergeable answer the window holds was GitHub's at the old base, so the repository owes a complete
// read, whose list answers each open pull request's mergeable, at the next pass
// (windowColdStartOwed). A push to the default branch owes the CODEOWNERS file a read
// (code_owners_owed) unless its body shows none of its commits touched it (windowPushOwesCodeOwners):
// a payload names no paths, so a push it carries owes one.
// A push that creates, deletes or may have rewritten any base branch also invalidates the
// file lists for that branch (windowPushMovesBase, markWindowBaseForcePush).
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

// windowPushMovesBase is the branch a push payload p moves the base of, where its pull requests'
// file lists must be read again: a forced push, a created or deleted branch, or a push that does
// not say whether it was forced and moves the branch.
func windowPushMovesBase(p map[string]string) (string, bool) {
	before, after, forced := p["before"], p["after"], p[contracts.GithubPushForcedField]
	moved := forced == "true" || commitid.Zero(before) || commitid.Zero(after) ||
		(forced == "" && before != "" && after != "" && before != after)
	branch, isBranch := strings.CutPrefix(p["ref"], "refs/heads/")
	return branch, isBranch && branch != "" && moved
}

// windowBaseLockKey is the transaction lock every write of a repository's base force-push records
// takes first (markWindowBaseForcePush, markWindowLostBaseMove), so the repair's check of the base
// and its write are ordered against an event's.
func windowBaseLockKey(repo string) string {
	return "merge_window_base:" + repo
}

// Only the delivery ID distinguishes a replay from another move in the same second.
// An untimed delivery fences reads without advancing GitHub's clock.
func markWindowBaseForcePush(ctx context.Context, db windowDB, e windowEnvelope, branch string) (bool, error) {
	if _, err := db.Exec(ctx, `select pg_advisory_xact_lock(hashtextextended($1, 0))`, windowBaseLockKey(e.repo)); err != nil {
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

// writeWindowReview stores a reviewer's opinion unless the row already holds a later one, by
// submission time, then review id, then a dismissal above the review it dismisses: GitHub may
// deliver two reviews, or a review and its dismissal, in either order. Both writers store through
// it, so one reviewer is one row whichever wrote it (windowReviewer). writeAccess is whether a
// writers-only read of GitHub returned the opinion, stored with the opinion it keeps: a later
// opinion an event delivers has none until such a read returns it, and the same opinion delivered
// again leaves the row a read answered as it was.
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

// windowReviewer is the one spelling a reviewer is keyed by: GraphQL's. GitHub's webhooks and
// REST name a GitHub App's account `name[bot]`, and GraphQL's Bot.login names the same account
// `name`, so the intake's review and the reconcile's read of it would otherwise be two rows, and a
// bot's later opinion would stand beside its earlier one. GraphQL already answers a person named
// `name` and the App `name[bot]` alike, so this joins no two reviewers the list kept apart.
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
// the open merge groups, the merge queue the last queue read recorded (merge_window_queues), and
// the code owners the reconcile last read, with each pull request's files (readWindowCodeOwners). It
// closes each cursor before asking for the next, so it works on a transaction too. It reads no pull
// request's linking issue (WindowPullRequest.linkedFrom) and takes no approval check, so it answers
// every repository as one in review mode: Attributor.LoadWindowSnapshot reads the same rows with
// both (readWindow).
func ReadWindow(ctx context.Context, q store.Queryer, repo string) (WindowRead, error) {
	return readWindow(ctx, q, windowPullRequests, repo, mergewindow.ApprovalCheck{}, false)
}

// readWindow is ReadWindow with pulls, a windowPullRequestsQuery, as its statement of the head rows,
// and check, the deployment's approval check, by which it also answers, in a repository in check
// mode, each pull request with that mode's approval evidence (windowSubject). With every, it
// answers each open pull request that is not a draft for itself too, as a repository whose merge
// bot is on judges every one (Attributor.LoadEveryWindowSnapshot).
func readWindow(ctx context.Context, q store.Queryer, pulls, repo string, check mergewindow.ApprovalCheck, every bool) (WindowRead, error) {
	read := WindowRead{ApprovalCheck: check, claimsOnly: every}
	var repository WindowRepository
	var mergeQueue *bool
	err := q.QueryRow(ctx, `
		select repo, default_branch, base_sha, required_checks, read_at, required_check_apps, merge_queue,
			required_approving_review_count, require_code_owner_review, require_last_push_approval, required_review_thread_resolution,
			required_reviewers, reviews_read, coalesce(private, false), github_readiness_complete_at
		from merge_window_repositories where repo = $1`, repo).
		Scan(&repository.Repo, &repository.DefaultBranch, &repository.BaseSHA, &repository.RequiredChecks, &repository.ReadAt,
			&repository.Rules.CheckApps, &mergeQueue,
			&repository.Reviews.Approvals, &repository.Reviews.CodeOwners, &repository.Reviews.LastPushApproval, &repository.Reviews.ThreadResolution,
			&repository.Reviews.RequiredReviewers, &repository.ReviewsRead, &repository.Private, &repository.GitHubReadinessCompleteAt)
	// The reconcile writes both columns in one statement, so a null merge_queue is a row no read
	// of this release recorded.
	repository.Rules.Read, repository.Rules.MergeQueue = mergeQueue != nil, mergeQueue != nil && *mergeQueue
	switch {
	case err == nil:
		read.Repository = &repository
	case !errors.Is(err, pgx.ErrNoRows):
		return read, err
	}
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
	rows, err := q.Query(ctx, `
		select head_sha from merge_window_merge_groups
		where repo = $1 and destroyed_at is null order by head_sha`, repo)
	if err != nil {
		return read, err
	}
	if read.MergeGroups, err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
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

// windowLayers indexes the open pull requests a chain can step onto by their head branch, one for
// each branch: never a fork's (cross true), nor one GitHub answered closed or merged though its
// head row is open (closedRead), one whose branch is known to be the repository's own before one
// not yet known (cross nil), and the lowest number first among equals. A chain that would step
// onto a pull request read closed finds no layer there, and is broken: the window judges the pull
// request above it Not judged, as it does once the head row is closed, never landing it through a
// layer that can land nothing.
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

// windowSubject is whether an open pull request is one ReadWindow answers for itself: approved
// at any commit, queued, with its reviews unread, so a pull request whose writers-only read
// failed, or that holds an approval no writers-only read has returned yet, reaches Ready as
// unknown rather than as one no writer approved, or with a queue place no read has answered
// (mergewindow.UnreadQueue on its facts), so the evaluator can ask about a pull request that may
// be in the queue, or, in a repository in check mode for check, with that mode's approval evidence
// (windowCheckEvidence); and landing on the default branch as windowMayLandOnDefault reads it.
func windowSubject(p WindowPullRequest, repository *WindowRepository, check mergewindow.ApprovalCheck) bool {
	approved := slices.ContainsFunc(p.Reviews, func(r PullRequestReview) bool { return r.State == "APPROVED" })
	reviewsUnread := p.Facts != nil && slices.Contains(p.Facts.Unread, mergewindow.UnreadReviews)
	queueUnread := p.Facts != nil && slices.Contains(p.Facts.Unread, mergewindow.UnreadQueue)
	if !approved && !reviewsUnread && !queueUnread && (p.Facts == nil || !p.Facts.Queued) && !windowCheckEvidence(p, repository, check) {
		return false
	}
	return windowMayLandOnDefault(p, repository)
}

// windowEverySubject is whether an open pull request that is no subject of windowSubject's is one
// for a repository whose merge bot is on: not a draft as its facts last said, and landing on the
// default branch as windowMayLandOnDefault reads it. A row with no facts yet is one, its state
// unread.
func windowEverySubject(p WindowPullRequest, repository *WindowRepository) bool {
	if p.Facts != nil && p.Facts.Draft != nil && *p.Facts.Draft {
		return false
	}
	return windowMayLandOnDefault(p, repository)
}

// windowMayLandOnDefault is whether an open pull request may land on repository's default branch:
// directly, as its stack's trunk, or with a stack not read now, which is one not stored at its head
// and base or one whose last read failed (mergewindow.UnreadStack on its facts), since the
// evaluator takes the trunk of such a pull request as not read, whatever trunk a stored stack
// names.
func windowMayLandOnDefault(p WindowPullRequest, repository *WindowRepository) bool {
	if repository == nil || p.Head.BaseRef == repository.DefaultBranch {
		return true
	}
	known := p.Facts != nil && p.Facts.StackHead == p.Head.HeadSHA && p.Facts.StackBase == p.Head.BaseRef &&
		!slices.Contains(p.Facts.Unread, mergewindow.UnreadStack)
	return !known || (p.Facts.StackBaseRef != nil && *p.Facts.StackBaseRef == repository.DefaultBranch)
}

// windowCheckEvidence is whether p has the approval evidence of check mode in repository
// (mergewindow.ApprovalCheck.CheckMode), as mergewindow's subject and unread read it of the pull
// request the snapshot holds (checkEvidence, windowPullRequest): a run of check read at its head,
// whatever its App or conclusion, or the check unread (windowApprovalCheck). In review mode, or
// before the first complete read gives the repository's rules, it has none.
func windowCheckEvidence(p WindowPullRequest, repository *WindowRepository, check mergewindow.ApprovalCheck) bool {
	if repository == nil || !check.CheckMode(repository.RequiredChecks) {
		return false
	}
	run, unread := windowApprovalCheck(p, check)
	return run != nil || unread
}

// windowApprovalCheck is p's approval check as check mode judges it, check being the deployment's:
// GitHub's newest run of it by its App at the head row's head, from the reconcile's last read of it
// at that head (WindowReconcile.writePull), nil where that read found none; or unread, which is
// never taken for none:
//
//   - where the last read of it was no read, or a refresh did not answer the read a settlement
//     asked for (mergewindow.UnreadApprovalCheck on the facts, answerApprovalCheckAsks);
//   - where the read at the head is stored but the head's checks name a run of its name that no
//     read has answered (windowApprovalCheckOvertaken), such as a run the trusted App posted after
//     the read, whose conclusion may differ from the stored run's;
//   - where no read of it at the head is stored and the head's checks name a run of its name, which
//     the listener's CI record keys by name alone, so only GitHub's check run says whose it is;
//   - where the last read found a run at another head, or of another name, as an approval at an
//     older commit keeps a pull request a subject in review mode, until a read at the head.
//
// A pull request with none of those, no read of the check at its head and no run of its name in its
// head's checks, has no evidence that a run is there, as one with no approving review has none in
// review mode, and has none. The complete pass reads each pull request this answers unread
// (WindowReconcile.readRetained), and a settlement that names a run of the check asks a read at the
// next refresh where recordWindowChecks says.
func windowApprovalCheck(p WindowPullRequest, check mergewindow.ApprovalCheck) (*mergewindow.ApprovalCheckRun, bool) {
	f := p.Facts
	if f == nil {
		return nil, false
	}
	switch read := f.approvalCheck; {
	case slices.Contains(f.Unread, mergewindow.UnreadApprovalCheck):
		return nil, true
	case read != nil && read.head == p.Head.HeadSHA && read.name == check.Name:
		if windowApprovalCheckOvertaken(f, p.Head.HeadSHA, check.Name, read.run) {
			return nil, true
		}
		return read.run, false
	case read != nil && read.run != nil:
		return nil, true
	}
	named := f.ChecksHead == p.Head.HeadSHA && slices.ContainsFunc(f.checkRuns, func(run cistore.CheckRunRef) bool { return run.Name == check.Name })
	return nil, named
}

// windowApprovalCheckOvertaken is whether the checks of f's head, head, name a run of the check
// named name that no read has answered, run being the newest run the read stored at head found
// (nil for none): one whose id is greater than run's and than every id a read has answered
// (WindowFacts.approvalCheckAnswered), or run's own with another conclusion in the checks than the
// read holds: one that completed after the read, one whose App changed its conclusion, as GitHub
// lets the App that made a run do, or one the read holds completed while the listener's CI record
// still holds it running. A settlement asks no read of a changed conclusion of run once the read
// holds run completed, nor of any run id asked for before (askWindowApprovalCheckRead), so the
// next pass that reads the repository whole reads it. The listener's CI record keys runs by name
// and names no App, so a run of that name by another App is unanswered too until one read answers
// its id: that read returns the trusted App's newest run alone, and raises the ids answered past
// the other App's (WindowReconcile.writePull). The record also keeps only the newest run id of each
// name, so where another App's run of the name is newer than run, the checks name run no longer: no
// settlement asks a read of a later change of run, so the window takes the stored read until a read
// of the pull request reads run from GitHub, at the latest the next complete read, which reaches
// readRetained. Between complete reads, only a repair that applies all owed reads and catches up
// with the event stream can advance the repository's read_at (WindowReconcile.readRepository).
func windowApprovalCheckOvertaken(f *WindowFacts, head, name string, run *mergewindow.ApprovalCheckRun) bool {
	if f.ChecksHead != head {
		return false
	}
	var read int64
	if run != nil {
		read = run.ID
	}
	return slices.ContainsFunc(f.checkRuns, func(c cistore.CheckRunRef) bool {
		id := int64(c.ID)
		return c.Name == name && (id > read && id > f.approvalCheckAnswered ||
			run != nil && id == run.ID && c.Conclusion != run.Conclusion)
	})
}

// unconfirmedReview is the SQL test that the review row r is an approval or a request for changes
// no writers-only read has returned (pull_request_reviews.write_access): one a review event
// recorded, a writer's later opinion over the one a read returned or the opinion of an account that
// cannot write, which counts for nothing until a writers-only read returns it. A writers-only read
// the reconcile writes ends it either way, since that write replaces every opinion of the pull
// request with those the read returned (WindowReconcile.writePull): it returns the opinion with
// write access, or leaves it out, a non-writer's among them. Until then the pull request's reviews
// are unread, in what ReadWindow answers (readWindowPullRequests) and in the mark a stopped refresh
// leaves (unconfirmedApproval), so the window judges it unknown rather than as one no writer
// approved, or as one no writer asked changes of.
const unconfirmedReview = `r.state in ('APPROVED', 'CHANGES_REQUESTED') and not r.write_access`

// unconfirmedApproval is the SQL test that the pull request of the facts row f holds an approval
// no writers-only read has returned (unconfirmedReview), which WindowReconcile.markApprovalsUnread
// marks unread.
const unconfirmedApproval = `exists (select from pull_request_reviews r
	where r.repo = f.repo and r.number = f.number and ` + unconfirmedReview + `)`

// readWindowPullRequests is every open head row of repo with its facts and its reviews, the head
// rows read by pulls (windowPullRequestsQuery). The head row is read in one row, its issue link
// (IssueKey) beside when a read of GitHub last decided it (CheckedAt), whether a link's read of it
// is owed (LinkReadOwed) and, where pulls reads it, the issue whose link names it (linkedFrom). The
// facts are its current head's: the checks of the head row's head
// (pull_request_window_checks), each check's result there from the view the row keeps
// (windowCheckResults), with that head's checks unread while its last CI read failed or
// found none, the queue place unread while a queue move waits for a read of the queue, and
// GitHub's mergeable answer only where it was given at the head row's head and base. The
// reconcile's last read of the approval check comes as stored, for windowApprovalCheck to take
// at the current head alone. The reviews leave out every approval no writers-only read returned.
// Attributor.LoadWindowSnapshot and ReadWindowTail put the head/facts and review statements in
// one read-only REPEATABLE READ transaction. Outside it, a review committed between statements
// can replace a counted approval or create facts the first statement missed. The later scan
// counts a confirmed approval or marks UnreadReviews, also supplying UnreadState when facts
// were missing. A missing facts row is not evidence that no approval exists. Reviews for a head
// absent from the first statement wait until the next read.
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
			&checksHead, &settlement, &checksUnread, &p.linkedFrom, &p.claimIssue, &p.claimDeclared,
			&checkHead, &checkName, &checkRun, &checkApp, &checkConclusion, &checkCompleted, &f.approvalCheckAnswered, &f.ReviewDecision,
			&f.GitHubReadiness); err != nil {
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
			var view cistore.Summary
			if err := json.Unmarshal(settlement, &view); err != nil {
				return p, fmt.Errorf("read the checks of #%d at %s: %w", p.Head.Number, *checksHead, err)
			}
			f.ChecksHead = *checksHead
			f.FailedChecks, f.PassedChecks, f.RunningChecks, f.SuccessfulChecks = windowCheckResults(view)
			f.StatusContexts, f.CheckRuns = windowStatusContexts(view), windowPullRequestCheckRuns(view)
			f.checkRuns = view.CheckRuns
		}
		if checksUnread {
			f.Unread = append(f.Unread, mergewindow.UnreadChecks)
			if cause := causes[windowChecksCauseKey(p.Head.HeadSHA)]; cause != "" {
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
			// A pull request the head rows' statement did not read: left out with it.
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

// windowPullRequestsQuery is readWindowPullRequests' statement of the open head rows of $1 and
// their facts ($2 is mergewindow.UnreadQueue). After the facts come the checks row of the head
// row's head (pull_request_window_checks): that head, null where no row is, its reduced view, and
// whether its checks are unread, true where no row is; then linkedFrom, the SQL of the issue whose
// link names a head row h (windowLinkedFrom); then the issue the claims resolver answers for h
// (merge_bot_claimed_issue: null while no current claim is read, ” where the read found none the
// pull request can take) and whether h's stored claim declares a key, which a statement whose
// claims is false reads as null and false; and last the reconcile's last read of
// the approval check, its head, name and run, null where none is stored, and the greatest run id
// of the check a read has answered (approval_check_answered), 0 where none is. One statement
// reads that issue beside the row's own issue, its read time and whether a link's read of it is
// owed, so a link change, which writes the link and owes the read in one commit
// (Attributor.QueueLinkedReads), is either read whole or not at all.
func windowPullRequestsQuery(linkedFrom string, claims bool) string {
	claim := `null::text, false`
	if claims {
		claim = `merge_bot_claimed_issue(h), exists (select from merge_bot_pull_request_claims k
				where k.repo = h.repo and k.number = h.number and k.body_issue_key <> '')`
	}
	return `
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
			c.head_sha, c.settlement, coalesce(c.unread, true),
			` + linkedFrom + `, ` + claim + `,
			f.approval_check_head, f.approval_check_name, f.approval_check_run_id, f.approval_check_app_id,
			f.approval_check_conclusion, f.approval_check_completed_at,
			coalesce(f.approval_check_answered, 0),
			case when f.review_decision_head = h.head_sha then coalesce(f.review_decision, '') else '' end,
			case when f.github_readiness->>'head' = h.head_sha and f.github_readiness->>'base_ref' = h.base_ref then
				case when w.default_branch = h.base_ref and f.github_readiness->>'base' is distinct from w.base_sha
					then f.github_readiness || jsonb_build_object('conflict', 'UNKNOWN', 'merge_checks', null)
					else f.github_readiness end
			end
		from pull_request_heads h
		left join pull_request_window_facts f on f.repo = $1 and f.number = h.number
		left join merge_window_repositories w on w.repo = f.repo
		left join pull_request_window_checks c on c.repo = $1 and c.number = h.number and c.head_sha = h.head_sha
		where lower(h.repo) = lower($1) and h.state = 'open' order by h.number`
}

// windowPullRequests is ReadWindow's statement of the head rows, which reads no linking issue.
var windowPullRequests = windowPullRequestsQuery("null::text", false)
