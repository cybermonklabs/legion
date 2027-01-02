package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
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
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
)

const MergeWindowRefreshChannel = "dispatch_merge_window_refresh"

// PullRequestReview records a review event for rollback storage, not for admission.
type PullRequestReview struct {
	Repo             string
	Number           int
	Reviewer         string
	ReviewID         int64
	State, CommitSHA string
	SubmittedAt      time.Time
}

// WindowFacts is a pull request's facts as readWindow answers them, at the head its head row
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
// carries it. Unread is sorted, each name once. UnreadCauses keeps the last failed answer.
// GitHubReadiness is the observation from the independent readiness reader. ReadinessBeforePush is
// mergewindow.PullRequest's.
type WindowFacts struct {
	HeadSHA              string
	Draft                *bool
	Queued               bool
	QueueHead            string
	queueStay            bool
	FailedChecks         []string
	PassedChecks         []string
	RunningChecks        []string
	SuccessfulChecks     []string
	EventCIEvidence      bool
	NotPassedChecks      map[string]string
	RequiredCheckStart   time.Time
	CheckRuns            []mergewindow.CheckRun
	ChecksHead           string
	StackHead, StackBase string
	StackNumber          *int
	StackBaseRef         *string
	Unread               []string
	UnreadCauses         map[string]string
	Labels               []string
	GitHubReadiness      *mergewindow.GitHubReadiness
	ReadinessBeforePush  bool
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
	CompleteReadAt               *time.Time
	GitHubReadinessCompleteAt    *time.Time
}

type WindowPullRequest struct {
	Head          PullRequestHead
	LinkReadOwed  bool
	Facts         *WindowFacts
	SelectedLayer bool
	cross         *bool
	closedRead    bool
	linkedFrom    *string
	claimIssue    *string
	claimDeclared bool
	readOwedAt    *time.Time
}

// WindowRead holds ordinary and observed facts about open pull requests, merge groups and
// the last recorded queue. QueueReadAt is nil before the first queue read. EventCIEvidence is
// whether the read took its CI evidence in the event serving mode (cievents.Serving), which a
// read with no pull request answers too.
type WindowRead struct {
	Repository      *WindowRepository
	PullRequests    []WindowPullRequest
	MergeGroups     []string
	Queue           []mergewindow.QueueEntry
	QueueReadAt     *time.Time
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

func recordWindowFields(ctx context.Context, tx pgx.Tx, e windowEnvelope) (bool, error) {
	switch e.p["kind"] {
	case "pr":
		return recordWindowPullRequestEvent(ctx, tx, e)
	case "review":
		return recordWindowReview(ctx, tx, e)
	case "checks":
		return recordLegacyWindowChecks(ctx, tx, e)
	case "merge_group":
		return recordWindowMergeGroup(ctx, tx, e)
	case "push":
		return recordWindowPush(ctx, tx, e)
	}
	return false, nil
}

// holdWindowFacts locks the facts of a pull request, and makes their row where there is none. It
// answers whether it made the row or, with touch, dated it.
func holdWindowFacts(ctx context.Context, tx pgx.Tx, repo string, number int, head string, touch bool) (bool, error) {
	tag, err := tx.Exec(ctx, `
		insert into pull_request_window_facts (repo, number, head_sha, unread, updated_at)
		values ($1, $2, $3, $4, clock_timestamp())
		on conflict (repo, number) do update set updated_at = clock_timestamp() where $5::boolean`,
		repo, number, head, windowNames(mergewindow.UnreadState), touch)
	return err == nil && tag.RowsAffected() == 1, err
}

func writeWindowFacts(ctx context.Context, db windowDB, repo string, number int, head string, touch bool, write func(pgx.Tx) (bool, error)) (bool, error) {
	tx, err := db.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	if _, err := holdWindowFacts(ctx, tx, repo, number, head, touch); err != nil {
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
				if _, err := tx.Exec(ctx, `select pg_notify($1, '')`, MergeWindowRefreshChannel); err != nil {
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
		repositoryCross := cross
		if repositoryCross == nil && e.p["head_repo_deleted"] == "true" {
			repositoryCross = new(true)
		}
		if tag.RowsAffected() > 0 && repositoryCross != nil {
			if err := recordWindowRepositoryObservation(ctx, tx, e.repo, number, head, envelopePullIdentity(e.p),
				eventAt, receivedAt(ctx), *repositoryCross); err != nil {
				return false, err
			}
		}
		return requested || tag.RowsAffected() > 0, nil
	})
}

func recordWindowRepositoryObservation(ctx context.Context, tx pgx.Tx, repo string, number int, head string, ids pullIdentity, eventAt *time.Time, observed time.Time, cross bool) error {
	if head == "" || ids.repositoryID <= 0 || ids.pullID <= 0 {
		return nil
	}
	var stamp *time.Time
	if !observed.IsZero() {
		stamp = &observed
	}
	_, err := tx.Exec(ctx, `
		with observation as materialized (select coalesce($7::timestamptz, clock_timestamp()) as received_at)
		update pull_request_window_facts f
		set verified_repository_head_sha = $3, verified_pull_repository_id = $4, verified_pull_request_id = $5,
		    verified_repository_event_at = $6, verified_repository_received_at = observation.received_at,
		    verified_cross_repository = $8
		from observation where f.repo = $1 and f.number = $2
		    and case when f.verified_cross_repository is not null
		             and f.verified_cross_repository <> $8
		             and (f.verified_repository_head_sha, f.verified_pull_repository_id,
		                  f.verified_pull_request_id, f.verified_repository_event_at)
		                 is not distinct from ($3, $4, $5, $6)
		        then $8
		        else f.verified_repository_received_at is null
		          or (coalesce($6::timestamptz, '-infinity'), observation.received_at)
		             > (coalesce(f.verified_repository_event_at, '-infinity'), f.verified_repository_received_at)
		    end`,
		repo, number, head, ids.repositoryID, ids.pullID, eventAt, stamp, cross)
	return err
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
		var first *time.Time
		if !dismissal {
			first = &submitted
		}
		markWindowReviewSeen(ctx, tx, e.repo, number, first)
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
		if _, err := tx.Exec(ctx, `select pg_notify($1, '')`, MergeWindowRefreshChannel); err != nil {
			return false, err
		}
		return true, nil
	})
}

// markWindowReviewSeen marks, on a savepoint of its own, that Dispatch has seen a review of the pull
// request, with submitted as its first review where no earlier review is known; a nil submitted, that
// of a dismissal, leaves the first review as it is. Only the timeline reads the mark, so a failure to
// write it is logged and the review it came with stays.
func markWindowReviewSeen(ctx context.Context, tx pgx.Tx, repo string, number int, submitted *time.Time) {
	err := func() error {
		mark, err := tx.Begin(ctx)
		if err != nil {
			return err
		}
		if _, err := mark.Exec(ctx, `
			update pull_request_window_facts f
			set review_seen = true,
				first_review_at = case
					when f.first_review_at is not null then least(f.first_review_at, $3)
					when not f.review_seen and not exists (
						select 1 from pull_request_reviews r where r.repo = any(array[$1, lower($1)]) and r.number = $2
					) and not exists (
						select 1 from pull_request_window_facts o where o.repo = any(array[$1, lower($1)]) and o.number = $2
							and o.repo <> f.repo and (o.review_seen or o.first_review_at is not null)
					) then $3
				end
			where f.repo = $1 and f.number = $2`, repo, number, submitted); err != nil {
			return errors.Join(err, mark.Rollback(ctx))
		}
		return mark.Commit(ctx)
	}()
	if err != nil {
		slog.WarnContext(ctx, "dispatch: merge window: mark a reported review", "repo", repo, "number", number, "error", err)
	}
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

func recordWindowPush(ctx context.Context, tx pgx.Tx, e windowEnvelope) (bool, error) {
	ref, before, after := e.p["ref"], e.p["before"], e.p["after"]
	var invalidated bool
	var invalidationErr error
	if branch, moved, uncertain := windowPushMovesBase(e.p); moved {
		invalidated, invalidationErr = markWindowBaseForcePush(ctx, tx, e.repo, branch, windowPushTime(e.p["pushed_at"], receivedAt(ctx)), uncertain, false)
		if invalidationErr != nil {
			invalidationErr = fmt.Errorf("%w: %s %s: %w", errWindowBasePushNotRecorded, e.repo, ref, invalidationErr)
		}
	}
	if e.p["code_owners_owed"] != "false" {
		if _, err := tx.Exec(ctx, `
			update merge_window_repositories set code_owners_owed = true
			where repo = $1 and 'refs/heads/' || default_branch = $2 and not code_owners_owed`, e.repo, ref); err != nil {
			return invalidated, errors.Join(invalidationErr, err)
		}
	}
	tag, err := tx.Exec(ctx, `
		update merge_window_repositories set base_sha = $3, base_moved_at = clock_timestamp()
		where repo = $1 and 'refs/heads/' || default_branch = $2 and base_sha = $4 and $4 <> ''`,
		e.repo, ref, after, before)
	return invalidated || tag.RowsAffected() > 0, errors.Join(invalidationErr, err)
}

func windowPushMovesBase(p map[string]string) (branch string, moved, uncertain bool) {
	before, after, forced := p["before"], p["after"], windowPushForced(p)
	created, deleted := commitid.Zero(before), commitid.Zero(after)
	uncertain = forced == "" && !created && !deleted && before != "" && before != after
	branch, isBranch := strings.CutPrefix(p["ref"], "refs/heads/")
	moved = isBranch && branch != "" && (forced == "true" || created || deleted || uncertain)
	return branch, moved, moved && uncertain
}

func windowPushForced(p map[string]string) string {
	switch forced := p[contracts.GithubPushForcedField]; forced {
	case "true", "false":
		return forced
	default:
		return ""
	}
}

func windowPushTime(value string, received time.Time) *time.Time {
	at := envelopeTime(value)
	if at == nil || !at.After(time.Unix(0, 0)) || at.After(received.Add(envelopeClockLead)) {
		return nil
	}
	return at
}

const windowLastRewriteOf = `case when not p.uncertain and p.invalidated_at > coalesce(p.bootstrap_at, '-infinity')
	then p.invalidated_at else p.rewritten_at end`

func windowLastRewrite(row string) string {
	return strings.ReplaceAll(windowLastRewriteOf, "p.", row+".")
}

func lockWindowBase(ctx context.Context, q advisorystore.Execer, repo string) error {
	_, err := advisorystore.LockMergeWindowBase(repo).Exec(ctx, q)
	return err
}

func markWindowBaseForcePush(ctx context.Context, tx pgx.Tx, repo, branch string, pushedAt *time.Time, uncertain, older bool) (bool, error) {
	if err := lockWindowBase(ctx, tx, repo); err != nil {
		return false, err
	}
	const fresh = `(not $6::boolean and ($3::timestamptz is null or excluded.pushed_at >= kept.pushed_at))`
	var wrote bool
	err := appliedOnce(ctx, tx, "merge_window_base_force_push", func(q dbWriter) error {
		err := q.QueryRow(ctx, `
		with clock as (select clock_timestamp() as marked_at), marked as (
			insert into merge_window_base_force_pushes as kept (repo, base_ref, pushed_at, invalidated_at, uncertain, rewritten_at)
			select $1, $2, coalesce($3::timestamptz, '-infinity'), marked_at, $4, case when not $4 then marked_at end from clock
			on conflict (repo, base_ref) do update
			set pushed_at = greatest(kept.pushed_at, excluded.pushed_at),
				invalidated_at = case when `+fresh+` then greatest(kept.invalidated_at, excluded.invalidated_at) else kept.invalidated_at end,
				uncertain = case when `+fresh+` then excluded.uncertain else kept.uncertain end,
				rewritten_at = case when not `+fresh+` then greatest(`+windowLastRewrite("kept")+`, least(kept.invalidated_at, excluded.pushed_at))
					when not excluded.uncertain then greatest(kept.invalidated_at, excluded.invalidated_at)
					else `+windowLastRewrite("kept")+` end
			where `+fresh+` or (kept.uncertain and not excluded.uncertain)
			returning repo, base_ref
		)
		select true, case when exists (
			select from pull_request_heads h where lower(h.repo) = lower(m.repo)
				and h.state = 'open' and h.base_ref = m.base_ref
		) then pg_notify($5, '') end from marked m`,
			repo, branch, pushedAt, uncertain, mergewindow.MergeWindowChannel, older).Scan(&wrote, nil)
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

func windowReviewer(login string) string {
	return strings.TrimSuffix(login, "[bot]")
}

// ReadWindowRepository answers repo's row of merge_window_repositories, nil where no read recorded
// one.
func ReadWindowRepository(ctx context.Context, q store.Queryer, repo string) (*WindowRepository, error) {
	var repository WindowRepository
	var mergeQueue *bool
	err := q.QueryRow(ctx, `
		select repo, default_branch, base_sha, required_checks, read_at, required_check_apps, merge_queue,
			required_approving_review_count, require_code_owner_review, require_last_push_approval, required_review_thread_resolution,
			required_reviewers, reviews_read, coalesce(private, false), complete_read_at, github_readiness_complete_at
		from merge_window_repositories where repo = $1`, strings.ToLower(repo)).
		Scan(&repository.Repo, &repository.DefaultBranch, &repository.BaseSHA, &repository.RequiredChecks, &repository.ReadAt,
			&repository.Rules.CheckApps, &mergeQueue,
			&repository.Reviews.Approvals, &repository.Reviews.CodeOwners, &repository.Reviews.LastPushApproval, &repository.Reviews.ThreadResolution,
			&repository.Reviews.RequiredReviewers, &repository.ReviewsRead, &repository.Private,
			&repository.CompleteReadAt, &repository.GitHubReadinessCompleteAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	repository.Rules.Read, repository.Rules.MergeQueue = mergeQueue != nil, mergeQueue != nil && *mergeQueue
	return &repository, nil
}

func readWindow(ctx context.Context, q store.Queryer, pulls, repo string, every bool) (WindowRead, error) {
	read := WindowRead{claimsOnly: every}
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
		if !observedWindowSubject(p, read.Repository, every) {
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
	if err := q.QueryRow(ctx, `
		select array(select head_sha from merge_window_merge_groups
			where repo = $1 and destroyed_at is null order by head_sha), `+cievents.ServingSelect, repo).Scan(&read.MergeGroups, &read.EventCIEvidence); err != nil {
		return read, err
	}
	var queueReadAt time.Time
	var entries []windowQueueEntry
	switch err := q.QueryRow(ctx, newestWindowQueue, repo).Scan(&queueReadAt, &entries); {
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

func observedWindowSubject(p WindowPullRequest, repository *WindowRepository, every bool) bool {
	if p.closedRead {
		return false
	}
	if f := p.Facts; f != nil && (f.Queued || slices.Contains(f.Unread, mergewindow.UnreadQueue)) {
		return true
	}
	return every || windowMayLandOnDefault(p, repository)
}

func windowMayLandOnDefault(p WindowPullRequest, repository *WindowRepository) bool {
	if repository == nil || p.Head.BaseRef == repository.DefaultBranch {
		return true
	}
	known := p.Facts != nil && p.Facts.StackHead == p.Head.HeadSHA && p.Facts.StackBase == p.Head.BaseRef &&
		!slices.Contains(p.Facts.Unread, mergewindow.UnreadStack)
	return !known || (p.Facts.StackBaseRef != nil && *p.Facts.StackBaseRef == repository.DefaultBranch)
}

func readWindowPullRequests(ctx context.Context, q store.Queryer, pulls, repo string) ([]WindowPullRequest, error) {
	rows, err := q.Query(ctx, pulls, repo, mergewindow.UnreadQueue)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (WindowPullRequest, error) {
		var p WindowPullRequest
		var f WindowFacts
		var factsHead, checksHead *string
		var queueWaits, checksUnread bool
		var settlement []byte
		var causes map[string]string
		var requiredCheckStart, lostUntil *time.Time
		var stillLost, readsOver *bool
		if err := row.Scan(&p.Head.Repo, &p.Head.Number, &p.Head.HeadSHA, &p.Head.HeadRef, &p.Head.BaseRef, &p.Head.State,
			&p.Head.IssueKey, &p.Head.AttributionSource, &p.Head.Title, &p.Head.URL,
			&p.Head.CheckedAt, &p.LinkReadOwed, &factsHead, &f.Draft, &f.Queued, &f.QueueHead, &queueWaits,
			&f.queueStay,
			&f.StackHead, &f.StackBase, &f.StackNumber, &f.StackBaseRef, &f.Unread, &causes, &p.cross, &p.closedRead, &p.readOwedAt,
			&checksHead, &settlement, &checksUnread, &lostUntil, &stillLost, &readsOver, &f.EventCIEvidence, &requiredCheckStart, &p.linkedFrom, &p.claimIssue, &p.claimDeclared,
			&f.Labels, &f.GitHubReadiness, &f.ReadinessBeforePush); err != nil {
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
		if checksHead != nil {
			f.ChecksHead = *checksHead
			if requiredCheckStart != nil {
				f.RequiredCheckStart = *requiredCheckStart
			}
			if f.EventCIEvidence {
				var view cievents.WindowChecks
				if err := json.Unmarshal(settlement, &view); err != nil {
					return p, fmt.Errorf("read event checks of #%d at %s: %w", p.Head.Number, *checksHead, err)
				}
				f.FailedChecks, f.PassedChecks, f.RunningChecks, f.SuccessfulChecks = windowCheckLists(view)
				f.CheckRuns = windowPullRequestCheckRuns(view)
				f.NotPassedChecks = view.NotPassed
			} else {
				var view cistore.Summary
				if err := json.Unmarshal(settlement, &view); err != nil {
					return p, fmt.Errorf("read legacy checks of #%d at %s: %w", p.Head.Number, *checksHead, err)
				}
				f.FailedChecks, f.PassedChecks, f.RunningChecks, f.SuccessfulChecks = windowCheckResults(view)
				f.CheckRuns = legacyWindowCheckRuns(view)
			}
		}
		if checksUnread {
			f.Unread = append(f.Unread, mergewindow.UnreadChecks)
			if lostUntil != nil {
				f.addCause(mergewindow.UnreadChecks, mergewindow.LostMessagesCause(*lostUntil, *stillLost, *readsOver))
			} else if cause := causes[windowChecksSourceCauseKey(p.Head.HeadSHA, !f.EventCIEvidence)]; cause != "" {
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
}

// windowPullRequestsQuery reads the open pull requests of $1 as WindowPullRequest holds them. It
// takes a pull request's issue as not read (LinkReadOwed) while a read is owed it
// (pull_request_link_reads), and while its issue is a credit only the project hold gave that a
// public check of $1 would hide (hiddenCredit): once the issue's project turns private, the check
// shows no such issue before the repository's next read owes the pull request its read
// (hiddenCreditReadsOwed), where it would show the words of an issue of a private project, not
// those of a key that names no issue (INFRA-6481).
func windowPullRequestsQuery(linkedFrom string, claims bool) string {
	claim := `null::text, false`
	if claims {
		claim = `merge_bot_claimed_issue(h), exists (select from merge_bot_pull_request_claims k
				where k.repo = h.repo and k.number = h.number and k.body_issue_key <> '')`
	}
	return `
		with recursive subjects as (
			select distinct issue_key as key from pull_request_heads
			where lower(repo) = lower($1) and state = 'open' and issue_key is not null
		), ` + refs.IssueRepoTerms + `, hidden as (
			select h.number from pull_request_heads h
				join issues i on i.key = h.issue_key ` + refs.IssueRepoJoin + `
			where lower(h.repo) = lower($1) and h.state = 'open' and ` + hiddenCredit("h.repo", windowHeldID) + `
		), held as materialized (
			select u.* from ci_lane_serving mode cross join lateral ci_heads_unproved($1,
				array(select distinct o.head_sha from pull_request_heads o where lower(o.repo) = lower($1) and o.state = 'open')) u
			where mode.serving
		)
		select h.repo, h.number, h.head_sha, h.head_ref, h.base_ref, h.state, h.issue_key, h.attribution_source, h.title, h.url,
			h.checked_at, exists (select from pull_request_link_reads l where l.repo = lower(h.repo) and l.number = h.number)
				or h.number in (select number from hidden),
			f.head_sha, f.draft, coalesce(f.queued, false), coalesce(f.queue_head, ''),
			f.queue_request is not null or coalesce(f.queued and f.queue_head <> h.head_sha, false),
			coalesce(f.queued and f.queue_head = h.head_sha and f.queue_request is null
				and $2 = any(f.unread)
				and (h.base_ref = w.default_branch or
					(f.stack_head = h.head_sha and f.stack_base = h.base_ref
						and f.stack_number is not null and f.stack_base_ref = w.default_branch)), false),
			coalesce(f.stack_head, ''), coalesce(f.stack_base, ''), f.stack_number, f.stack_base_ref, f.unread, f.unread_causes, f.cross_repository,
			coalesce(f.closed_head = f.head_sha, false),
			(select d.owed_at from merge_window_repairs d where d.repo = $1 and d.number = h.number and (d.read_owed or d.reason <> 'mergeable')),
			c.head_sha, c.settlement, coalesce(c.unread, true), c.gap_to, c.gap_open, c.reads_over, mode.serving, first.required_check_started_at,
			` + linkedFrom + `, ` + claim + `,
			f.labels,
			case when f.github_readiness->>'head' = h.head_sha and f.github_readiness->>'base_ref' = h.base_ref
				then f.github_readiness end,
			coalesce(w.default_branch = h.base_ref and (f.github_readiness->>'base' is distinct from w.base_sha
					or f.github_readiness->>'base_behind_read' = 'true')
				and not exists (select from (` + windowReadinessLandingMembers + `) l
					where l.number = h.number and l.head = h.head_sha), false)
		from pull_request_heads h
		left join lateral (
			select * from pull_request_window_facts
			where repo = $1 and number = h.number
			limit 1
		) f on true
		left join merge_window_repositories w on w.repo = f.repo
		cross join ci_lane_serving mode
		left join held on held.head_sha = h.head_sha
		left join lateral (
			with candidate as materialized (
				select head_sha, settlement, unread from pull_request_window_checks
				where not mode.serving and repo = $1 and number = h.number and head_sha = h.head_sha
				union all
				select head_sha, settlement, unread from pull_request_event_window_checks
				where mode.serving and repo = $1 and number = h.number and head_sha = h.head_sha
			)
			select case when unread or held.head_sha is null then candidate.head_sha end as head_sha,
				case when unread or held.head_sha is null then settlement end as settlement, unread or held.head_sha is not null as unread,
				case when not unread then held.gap_to end as gap_to, case when not unread then held.gap_open end as gap_open,
				case when not unread then held.reads_over end as reads_over
			from candidate
			where case when mode.serving then ci_window_evidence_current($1, candidate.head_sha, settlement) else true end
		) c on true
		left join pull_request_window_check_first_reads first on first.repo = $1 and first.number = h.number and first.head_sha = c.head_sha
		where lower(h.repo) = lower($1) and h.state = 'open' order by h.number`
}

var windowPullRequests = windowPullRequestsQuery("null::text", false)
