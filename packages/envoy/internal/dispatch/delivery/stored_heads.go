package delivery

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/attributiontext"
	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
)

// PullRequestHead is one pull request's current head, as pull_request_heads stores it, and the
// one shape every writer of that row fills in (UpsertPullRequestHead).
//
// HeldRepositoryID is GitHub's id of the head repository a pull request held to its head
// repository is attributed by (pullIdentity.storedHeldID: a parent's pull request read through the
// fork its head is in), and 0 for every other pull request and where the read named no id of the
// head. The write stores it as held_repository_id, null for 0, and the pass over stored rows holds
// the pull request by it in place of PullRepositoryID (attributionRowColumns).
type PullRequestHead struct {
	Repo                     string
	Number                   int
	HeadSHA                  string
	PullRepositoryID         int64
	PullRequestID            int64
	HeldRepositoryID         int64
	HeadRef                  string
	VerifiedHeadRepository   string
	PullRequestAuthor        string
	BaseRef                  string
	BaseSHA                  string
	State                    string
	IssueKey                 *string
	AttributionSource        string
	AttributionReason        string
	AttributionComplete      bool
	Title                    string
	URL                      string
	EventAt                  *time.Time
	CheckedAt                *time.Time
	MergeCommitSHA           string
	MergedAt                 *time.Time
	ReadVia                  string
	FromEvent                bool
	Before                   string
	Reopened                 bool
	headRepositoryDeleted    bool
	attributionCheck         *headAttributionCheck
	windowClaimKey           string
	windowClaimRead          bool
	eventOnly                bool
	windowAttributionPending bool
	commitKeys               *headCommitKeys
	readInputs               *string
	keep                     *keptRead
	unreadMarks              int64
	keptForID                bool
	creditableByID           bool
	owesRead                 bool
	itemEvidence             *itemHeadEvidence
	itemWordsRefused         bool
	commitRead               bool
	taskBaseDue              bool
	taskBase                 *taskPullBaseRead
	fileCounts               []int
	fileCountsReadAt         *time.Time
	pullCreatedAt            *time.Time
}

func (h PullRequestHead) attributionRules() (credited, uncredited int) {
	credited, uncredited = AttributionRuleVersion, AttributionRuleVersion
	if h.keptForID || h.owesRead {
		credited = attributionRuleUnidentified
	}
	switch {
	case h.owesRead:
		uncredited = attributionRuleUnidentified
	case h.creditableByID:
		uncredited = attributionRuleUncredited
	}
	return credited, uncredited
}

type keptRead struct {
	digest         string
	named          bool
	heldID, pullID int64
}

var keptHeadRead = `
	select issue_key, attribution_source, attribution_complete, checked_at from pull_request_heads
	where lower(repo) = lower($1) and number = $2 and head_sha = $3 and base_ref = $4
		and checked_at is not null and attribution_rule = $5 and attribution_complete
		and not ` + anotherPullRequest("pull_request_id", "$8::bigint") + `
		and (read_inputs_digest = $6
			or (read_inputs_digest is null and attribution_source = 'commit_message' and not $7::boolean))
	order by repo limit 1 for no key update`

type keptAttribution struct {
	issueKey  *string
	source    string
	complete  bool
	checkedAt *time.Time
}

var standsForNoInputs = ""

func readKeptHead(ctx context.Context, tx pgx.Tx, repo string, number int, head, base string, kept keptRead) (*keptAttribution, error) {
	var stored keptAttribution
	var found bool
	if err := store.ReadLockedRows(ctx, tx, func(row pgx.CollectableRow) error {
		found = true
		return row.Scan(&stored.issueKey, &stored.source, &stored.complete, &stored.checkedAt)
	}, keptHeadRead, repo, number, head, base, AttributionRuleVersion, kept.digest, kept.named, kept.pullID); err != nil {
		return nil, fmt.Errorf("read whether the row of %s#%d keeps its read at %s: %w", repo, number, head, err)
	}
	if !found {
		return nil, nil
	}
	if stored.issueKey != nil {
		if held, _, err := RepositoryIDHeld(ctx, tx, *stored.issueKey, kept.heldID); err != nil || !held {
			return nil, err
		}
	}
	return &stored, nil
}

func readKeptHeadAlone(ctx context.Context, pool *store.Pool, repo string, number int, head, base string, kept keptRead) (stored *keptAttribution, err error) {
	err = pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		stored, err = readKeptHead(ctx, tx, repo, number, head, base, kept)
		return err
	})
	return stored, err
}

// PullRequestHeadState is the state a row stores for a pull request from GitHub's own word for
// it: state is GitHub's `state` of the pull request, open or closed, and merged whether it
// merged. A pull request that merged is merged, one that is closed without merging is closed,
// and any other is open. The merge is tested first because GitHub calls a merged pull request
// closed. Every writer passes GitHub's state, never an event's action (envelopeHeadState): GitHub
// sends a `pull_request` event with every action on a pull request already closed — a label, an
// edit, a lock, the auto-merge and merge-queue removals a close sets off — and an action names a
// state only for opened, reopened and closed, so a state read from the action stores a closed pull
// request as open again and makes it a subject of its issue's checks (headsAttributedQuery).
func PullRequestHeadState(state string, merged bool) string {
	if merged {
		return "merged"
	}
	if state == "closed" {
		return "closed"
	}
	return "open"
}

// storedHeadSpelling answers "" where the pull request has no row.
func storedHeadSpelling(ctx context.Context, tx pgx.Tx, repo string, number int) (string, error) {
	var stored string
	err := tx.QueryRow(ctx, `
		select repo from pull_request_heads where lower(repo) = lower($1) and number = $2 order by repo limit 1
	`, repo, number).Scan(&stored)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return "", fmt.Errorf("read the spelling %s#%d is stored under: %w", repo, number, err)
	}
	return stored, nil
}

func unreadMarksMade(ctx context.Context, db store.Queryer) (int64, error) {
	var made int64
	if err := db.QueryRow(ctx, `select case when is_called then last_value else 0 end from pull_request_unread_marks`).Scan(&made); err != nil {
		return 0, fmt.Errorf("read the number of the newest unread mark: %w", err)
	}
	return made, nil
}

func pullRequestReadVia(ctx context.Context, db store.Queryer, repoFull string, number int) (readVia, own string, err error) {
	err = db.QueryRow(ctx, `
		select coalesce(read_via, ''), coalesce(pull_request_heads_moves_to(repo, number, url, read_via), '')
		from pull_request_heads where lower(repo) = lower($1) and number = $2 order by repo limit 1
	`, repoFull, number).Scan(&readVia, &own)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", "", nil
	}
	if err != nil {
		return "", "", fmt.Errorf("read the repository %s#%d was learned through: %w", repoFull, number, err)
	}
	return readVia, own, nil
}

func writeHeadLifetime(ctx context.Context, tx pgx.Tx, head PullRequestHead) error {
	if head.State != "open" || head.Reopened {
		if _, err := tx.Exec(ctx, endHeadLifetime, head.Repo, head.Number, head.State, head.Reopened, head.EventAt); err != nil {
			return fmt.Errorf("bound the open lifetime of %s#%d: %w", head.Repo, head.Number, err)
		}
	}
	if head.Before != "" {
		if _, err := tx.Exec(ctx, recordFormerHead, head.Repo, head.Number, head.Before, head.EventAt); err != nil {
			return fmt.Errorf("record the head %s#%d left: %w", head.Repo, head.Number, err)
		}
	}
	return nil
}

const endHeadLifetime = `
	with bounds as (
		update pull_request_heads h set
			closed_at = case when $3::text <> 'open'
				then greatest(coalesce(h.closed_at, '-infinity'::timestamptz), coalesce($5::timestamptz, now()))
				else h.closed_at end,
			opened_at = case when $4::boolean
				then greatest(coalesce(h.opened_at, '-infinity'::timestamptz), coalesce($5::timestamptz, now()))
				else h.opened_at end,
			reopen_event_at = case when $4::boolean
				then greatest(h.reopen_event_at, $5::timestamptz)
				else h.reopen_event_at end
		where h.repo = $1 and h.number = $2
			and (h.state <> 'merged' or $3::text = 'merged')
		returning greatest(h.closed_at, h.opened_at) as cutoff
	)
	update pull_request_item_heads i set left_at = null, left_event_at = null
	from bounds
	where i.repo = any(check_states_repo_spellings($1)) and i.number = $2 and i.left_at is not null
		and $3::text <> 'merged'
		and bounds.cutoff is not null and (i.left_event_at is null or i.left_event_at <= bounds.cutoff)`

const recordFormerHead = `
	with head as (
		select regexp_replace(lower(h.repo), '\.git$', '') as repo, h.number,
			regexp_replace(lower(coalesce(h.read_via, '')), '\.git$', '') as read_via
		from pull_request_heads h
		where h.repo = $1 and h.number = $2 and h.state = 'open'
			and (greatest(h.closed_at, h.opened_at) is null or $4::timestamptz > greatest(h.closed_at, h.opened_at))
	), known as (
		update pull_request_item_heads i
		set left_event_at = greatest(i.left_event_at, $4::timestamptz), left_at = coalesce(i.left_at, now())
		from head where i.repo = head.repo and i.number = head.number and i.head_sha = lower($3)
		returning 1
	)
	insert into pull_request_item_heads (repo, number, head_sha, read_via, left_at, left_event_at)
	select head.repo, head.number, lower($3), head.read_via, now(), $4::timestamptz
	from head where not exists (select from known)`

func (head PullRequestHead) completes() bool {
	return head.AttributionComplete && head.keep == nil
}

func (head PullRequestHead) seedsBranch() bool {
	return head.State == "merged" && head.BaseRef != "" && head.MergeCommitSHA != ""
}

func headIssueBefore(ctx context.Context, tx pgx.Tx, repoFull string, number int) (issue *string, stored, open bool, err error) {
	if err := store.ReadLockedRows(ctx, tx, func(row pgx.CollectableRow) error {
		stored = true
		return row.Scan(&issue, &open)
	}, `select issue_key, coalesce(state = 'open', false) from pull_request_heads where repo = $1 and number = $2 for no key update`, repoFull, number); err != nil {
		return nil, false, false, fmt.Errorf("read the issue of %s#%d: %w", repoFull, number, err)
	}
	return issue, stored, open, nil
}

func rollbackOnItsOwnContext(ctx context.Context, tx pgx.Tx) { _ = store.RollbackDetached(ctx, tx) }

const headLaidColumns = `head_sha, base_ref, state, issue_key, event_at, checked_at, head_ref, merge_commit_sha, merged_at, attribution_rule, attribution_complete, read_via`

type headComparisons struct {
	recreated                                  string
	headColumn, stateColumn, merged, otherPull string
	headRules
}

type headRules struct {
	credited, uncredited string
	hasIssue             func(issue string) string
}

func (r headRules) rule(issue string) string {
	return "case when " + r.hasIssue(issue) + " then " + r.credited + " else " + r.uncredited + " end"
}

func issueNamed(issue string) string { return "(" + issue + ") is not null" }

func headLaidRules(complete, hasMerge, hasReadVia, fromEvent, replacedHead, laterMark, identityDue string, compare headComparisons) (rules []string, guard, facts string) {
	rowState, writeState := "stored."+compare.stateColumn, "excluded."+compare.stateColumn
	headDiffers := "excluded." + compare.headColumn + " <> stored." + compare.headColumn
	stateDiffers := writeState + " <> " + rowState
	writeMerged := writeState + " = " + compare.merged
	isRead := "true"
	if fromEvent != "" {
		isRead = "not " + fromEvent
	}
	readConflict := headReadConflict(isRead, writeMerged, headDiffers, stateDiffers)
	guard = headWriteApplies + " and " + headWriteKeepsMerge(rowState+" = "+compare.merged, writeMerged)
	mergeSHA := "case when " + hasMerge + " then excluded.merge_commit_sha else stored.merge_commit_sha end"
	mergedAt := "coalesce(excluded.merged_at, stored.merged_at)"
	if compare.recreated != "" {
		guard = headWriteApplies + " and (" + compare.recreated + " or " + headWriteKeepsMerge(rowState+" = "+compare.merged, writeMerged) + ")"
		mergeSHA = "case when " + compare.recreated + " or " + hasMerge + " then excluded.merge_commit_sha else stored.merge_commit_sha end"
		mergedAt = "case when " + compare.recreated + " then excluded.merged_at else " + mergedAt + " end"
	}
	state := "excluded.state"
	checked := "case when " + readConflict + " then null else excluded.checked_at end"
	facts = "case when " + readConflict + " then stored.facts_at else excluded.checked_at end"
	headSHA, baseRef, headRef := "excluded.head_sha", "excluded.base_ref", "excluded.head_ref"
	readVia := "case when " + hasReadVia + " then excluded.read_via else stored.read_via end"
	issue := "case when " + complete + " then excluded.issue_key when " + compare.otherPull + " then null else stored.issue_key end"
	judged := compare.rule(issue)
	rule := "case when excluded.checked_at is null then stored.attribution_rule else " + judged + " end"
	if fromEvent != "" {
		readVia = "case when " + fromEvent + " then null when " + hasReadVia + " then excluded.read_via else stored.read_via end"
		noNewer := headEventNotNewer(fromEvent)
		unordered := "(" + noNewer + " and " + stateDiffers + " and " + writeState + " <> " + compare.merged + ")"
		state = "case when " + unordered + " then 'open' else excluded.state end"
		moved := "(" + noNewer + " and " + headDiffers + ")"
		baseConflict := headEventBaseConflict(fromEvent)
		marked := "(" + laterMark + " and (" + isRead + " or stored.checked_at is null and " + writeState + " = 'open'))"
		reassigned := "(" + noNewer + " and stored.attribution_complete and (" + issue + ") is distinct from stored.issue_key)"
		unread := unordered + " or " + moved + " or " + baseConflict + " or " + reassigned + " or " + readConflict + " or " + marked
		checked = "case when " + unread + " then null when " + noNewer + " then stored.checked_at else excluded.checked_at end"
		facts = "case when " + unread + " or " + noNewer + " then stored.facts_at else excluded.checked_at end"
		rule = "case when excluded.checked_at is null then stored.attribution_rule when " + noNewer +
			" then least(stored.attribution_rule, " + judged + ") else " + judged + " end"
		if replacedHead != "" {
			replaced := headCopyOfReplaced(fromEvent, replacedHead, compare.headColumn)
			headSHA = "case when " + replaced + " then stored.head_sha else excluded.head_sha end"
			baseRef = "case when " + replaced + " or " + baseConflict + " then stored.base_ref else excluded.base_ref end"
			headRef = "case when " + replaced + " then stored.head_ref else excluded.head_ref end"
		}
	}
	if identityDue != "" {
		rule = "case when " + identityDue + " then 0 else " + rule + " end"
	}
	return []string{
		headSHA, baseRef, state,
		issue,
		"coalesce(excluded.event_at, stored.event_at)",
		checked,
		headRef,
		mergeSHA,
		mergedAt,
		rule,
		complete,
		readVia,
	}, guard, facts
}

func headEventNotNewer(fromEvent string) string {
	return "(" + fromEvent + " and not coalesce(excluded.event_at > stored.event_at, false))"
}

func headEventBaseConflict(fromEvent string) string {
	return "(" + headEventNotNewer(fromEvent) + ` and excluded.head_sha = stored.head_sha
		and (stored.base_sha_unordered or excluded.base_ref <> stored.base_ref or (
			excluded.base_sha is not null and stored.base_sha is not null and excluded.base_sha <> stored.base_sha
			and stored.base_sha_head is not distinct from stored.head_sha
			and stored.base_sha_ref is not distinct from stored.base_ref
			and stored.base_sha_event_at is not distinct from stored.event_at)))`
}

func headCopyOfReplaced(fromEvent, replacedHead, headColumn string) string {
	return "(" + headEventNotNewer(fromEvent) + " and coalesce(excluded." +
		headColumn + " = " + replacedHead + ", false))"
}

func headReadConflict(isRead, merged, headDiffers, stateDiffers string) string {
	return "(" + isRead + " and excluded.event_at = stored.event_at and not " + merged +
		" and (" + headDiffers + " or " + stateDiffers + "))"
}

func headWriteKeepsMerge(storedMerged, excludedMerged string) string {
	return "not (" + storedMerged + " and not " + excludedMerged + ")"
}

const headWriteApplies = `(excluded.event_at is null or stored.event_at is null or excluded.event_at >= stored.event_at)`

const upsertHeadLaterMark = `stored.unread_marks > $26::bigint`

var upsertHeadRules, upsertHeadGuard, upsertHeadFacts = headLaidRules("$13::boolean", "excluded.merge_commit_sha <> ''", "excluded.read_via is not null",
	"$17::boolean", "stored.head_before_sha", upsertHeadLaterMark, upsertHeadEnvelopeIdentityDue, headComparisons{
		headColumn: "head_sha", stateColumn: "state", merged: "'merged'", otherPull: upsertHeadOtherPull,
		recreated: upsertHeadRecreatedRepo, headRules: upsertHeadRule,
	})

var upsertHeadRule = headRules{credited: "$14::integer", uncredited: "$27::integer", hasIssue: issueNamed}

var upsertHeadReplaced = headCopyOfReplaced("$17::boolean", "stored.head_before_sha", "head_sha")

var upsertHeadOtherPull = `(not ` + upsertHeadReplaced + ` and ` + anotherPullRequest("stored.pull_request_id", "$21::bigint") + `)`

var upsertHeadNewMerge = `((stored.pull_repository_id, stored.pull_request_id)
	is distinct from (` + upsertHeadRepositoryID + `, ` + upsertHeadPullID + `)
	or (not ` + upsertHeadReplaced + ` and (excluded.head_sha <> stored.head_sha
		or (excluded.merge_commit_sha <> '' and excluded.merge_commit_sha <> stored.merge_commit_sha))))`

const upsertHeadRecreatedRepo = `($17::boolean and $20::bigint > 0 and $21::bigint > 0
	and stored.pull_repository_id > 0 and stored.pull_repository_id <> $20::bigint
	and stored.pull_request_id > 0 and stored.pull_request_id <> $21::bigint)`

var upsertHeadBaseConflict = headEventBaseConflict("$17::boolean")

var upsertHeadCountBase = "case when " + upsertHeadBaseConflict + " then stored.base_ref else excluded.base_ref end"

var upsertHeadKeepsBase = `(` + upsertHeadReplaced + ` or ` + upsertHeadBaseConflict + `
	or excluded.base_sha_head is null
	and excluded.head_sha = stored.head_sha and excluded.base_ref = stored.base_ref
	and excluded.event_at is not distinct from stored.event_at)`

const upsertHeadPush = `($17::boolean and excluded.head_before_sha is not null)`

var insertHeadForAttribution = `
	insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state,
		event_at, checked_at, facts_at, attribution_rule, issue_key, attribution_source)
	values ($1, $2, $3, $4, $5, $6, case when $12::boolean then '-infinity'::timestamptz end, $7, $7, ` +
	headRules{credited: "$8::integer", uncredited: "$11::integer", hasIssue: issueNamed}.rule("$9::text") + `, $9, $10)
	on conflict (lower(repo), number) do nothing`

// LockPullRequestHead takes, in tx, the lock every write of repo#number's head row takes
// (store.PullRequestHeadLockOf), held to tx's end: a writer outside this package that must not write
// while the pull request's head moves takes it before it reads the row, and a head write waits for
// it, so either that writer's read and write come before the move or the move comes before its
// read.
func LockPullRequestHead(ctx context.Context, tx pgx.Tx, repo string, number int) error {
	if err := lockHeadLinkReadOf(ctx, tx, repo, number); err != nil {
		return fmt.Errorf("lock the head of %s#%d: %w", repo, number, err)
	}
	return nil
}

func lockHeadLinkReadOf(ctx context.Context, tx pgx.Tx, repo string, number int) error {
	if err := store.LockAdvisory(ctx, tx, store.PullRequestHeadLockOf(repo, number)); err != nil {
		return err
	}
	return markPullRequestWriter(ctx, tx, []string{repo}, []int{number})
}

func lockHeadWrite(ctx context.Context, tx pgx.Tx, repo string, number int) error {
	if err := LockRepositoryHeadWrites(ctx, tx, []string{repo}); err != nil {
		return err
	}
	return lockHeadLinkReadOf(ctx, tx, repo, number)
}

func markPullRequestWriter(ctx context.Context, tx pgx.Tx, repos []string, numbers []int) error {
	_, err := tx.Exec(ctx, store.PullRequestWritersMark, repos, numbers)
	return err
}

func shareHeadLinkReadOf(ctx context.Context, tx pgx.Tx, repo string, number int) error {
	return store.LockAdvisoryShared(ctx, tx, store.PullRequestHeadLockOf(repo, number))
}

func lockObservedPullHead(ctx context.Context, tx pgx.Tx, head PullRequestHead) error {
	return lockWrittenPullHeads(ctx, tx, []report.ResultPullRequest{{
		Repository: head.Repo, Number: head.Number, RepositoryID: head.PullRepositoryID, PullID: head.PullRequestID,
	}})
}

func lockWrittenPullHeads(ctx context.Context, tx pgx.Tx, pulls []report.ResultPullRequest) error {
	if err := LockPullRequestHeadWrites(ctx, tx, pulls); err != nil {
		return err
	}
	repos, numbers := make([]string, len(pulls)), make([]int, len(pulls))
	for i, pull := range pulls {
		repos[i], numbers[i] = pull.Repository, pull.Number
	}
	return markPullRequestWriter(ctx, tx, repos, numbers)
}

// LockPullRequestHeadWrites takes repository and named pull locks before the immutable identities
// already stored at those names or supplied by the caller. Take it before issue owner locks.
func LockPullRequestHeadWrites(ctx context.Context, tx pgx.Tx, pulls []report.ResultPullRequest) error {
	if len(pulls) == 0 {
		return nil
	}
	repositories := make([]string, 0, len(pulls))
	numbers := make([]int, 0, len(pulls))
	var repositoryIDs, pullIDs []int64
	for _, pull := range pulls {
		repositories = append(repositories, strings.ToLower(pull.Repository))
		numbers = append(numbers, pull.Number)
		if pull.RepositoryID > 0 && pull.PullID > 0 {
			repositoryIDs = append(repositoryIDs, pull.RepositoryID)
			pullIDs = append(pullIDs, pull.PullID)
		}
	}
	if err := LockRepositoryHeadWrites(ctx, tx, repositories); err != nil {
		return err
	}
	return lockNamedPullHeads(ctx, tx, repositories, numbers, repositoryIDs, pullIDs)
}

func lockNamedPullHeads(ctx context.Context, tx pgx.Tx, repositories []string, numbers []int, repositoryIDs, pullIDs []int64) error {
	args := make([]string, len(repositories))
	for i, repository := range repositories {
		args[i] = store.PullRequestHeadLockArg(repository, numbers[i])
	}
	var storedRepositoryIDs, storedPullIDs []int64
	if err := store.LockAdvisoriesAndRead(ctx, tx, store.PullRequestHeadAdvisoryKey, args, `
		select coalesce(array_agg(stored.pull_repository_id), '{}'), coalesce(array_agg(stored.pull_request_id), '{}')
		from (select distinct h.pull_repository_id, h.pull_request_id
			from unnest($1::text[], $2::int[]) as named(repo, number)
			join pull_request_heads h on lower(h.repo) = lower(named.repo) and h.number = named.number
			where h.pull_repository_id > 0 and h.pull_request_id > 0) stored`,
		[]any{repositories, numbers}, &storedRepositoryIDs, &storedPullIDs); err != nil {
		return err
	}
	repositoryIDs, pullIDs = append(repositoryIDs, storedRepositoryIDs...), append(pullIDs, storedPullIDs...)
	return store.LockAdvisories(ctx, tx, advisorystore.PullRequestHeadIdentityAdvisoryKey,
		advisorystore.PullRequestHeadIdentityArgs(repositoryIDs, pullIDs))
}

const upsertHeadNewIdentity = `($20::bigint > 0 and $21::bigint > 0 and ($28::boolean or $6 <> 'merged' or $15 <> ''))`

const upsertHeadSameIdentity = `(stored.pull_repository_id > 0 and stored.pull_request_id > 0
	and $21::bigint = stored.pull_request_id
	and ($20::bigint <= 0 or $20::bigint = stored.pull_repository_id))`

var upsertHeadRepositoryID = `coalesce(
	case when not ` + upsertHeadReplaced + ` then excluded.pull_repository_id end,
	case when ` + upsertHeadSameIdentity + ` then stored.pull_repository_id end)`

var upsertHeadPullID = `coalesce(
	case when not ` + upsertHeadReplaced + ` then excluded.pull_request_id end,
	case when ` + upsertHeadSameIdentity + ` then stored.pull_request_id end)`

// A merged, complete envelope without GitHub's ids leaves its identity refresh due whether or not
// it was credited: without the ids attributionHeld credits nobody, and the refresh reads them.
var upsertHeadEnvelopeIdentityDue = `($17::boolean and excluded.state = 'merged' and excluded.attribution_complete
	and ` + upsertHeadPullID + ` is null)`

const insertHeadEnvelopeIdentityDue = `($17::boolean and $6 = 'merged' and $13::boolean and not ` + upsertHeadNewIdentity + `)`

const insertTaskMergeOrder = `($6 = 'merged' and $5 <> '' and $15 <> '' and $11::timestamptz is not null
	and $20::bigint > 0 and $21::bigint > 0 and $8 = 'task_binding' and $13::boolean
	and ($17::boolean or $12::timestamptz is not null))`

var upsertHeadObservesSettledTaskMerge = `(not ` + upsertHeadReplaced + `
	and excluded.state = 'merged' and excluded.base_ref <> '' and excluded.event_at is not null
	and ($17::boolean or (excluded.attribution_complete and excluded.checked_at is not null and stored.unread_marks <= $26::bigint))
	and (excluded.task_base_route_event_at is not null
	     or (stored.state = 'merged' and stored.attribution_source = 'task_binding'
	         and excluded.head_sha = stored.head_sha and excluded.merge_commit_sha = stored.merge_commit_sha
	         and excluded.pull_repository_id = stored.pull_repository_id and excluded.pull_request_id = stored.pull_request_id)))`

const upsertHeadVerifiedRepositoryIdentity = `($22::text is not null and $20::bigint > 0 and $21::bigint > 0)`

const upsertHeadAppliesRepositoryObservation = `(excluded.verified_head_repository is not null and (
	stored.verified_head_repository is distinct from '' or stored.verified_repository_pull_request_id is null or
	(excluded.verified_repository_head_sha, excluded.verified_repository_event_at,
	 excluded.verified_repository_pull_repository_id, excluded.verified_repository_pull_request_id)
	is distinct from
	(stored.verified_repository_head_sha, stored.verified_repository_event_at,
	 stored.verified_repository_pull_repository_id, stored.verified_repository_pull_request_id)))`

var upsertHeadQuery = `
	with written as (insert into pull_request_heads as stored (
		repo, number, head_sha, head_ref, base_ref, state, issue_key, attribution_source,
		title, url, event_at, checked_at, attribution_rule, merge_commit_sha, merged_at, head_before_sha,
		attribution_complete, read_via, facts_at, pull_repository_id, pull_request_id,
		verified_head_repository, verified_repository_head_sha, verified_repository_event_at, pull_request_author,
		verified_repository_pull_repository_id, verified_repository_pull_request_id,
		base_sha, base_sha_head, base_sha_ref, base_sha_event_at, held_repository_id,
		task_base_route_event_at, task_base_route_read_at,
		file_counts, file_counts_head_sha, file_counts_base_ref, file_counts_read_at, pull_created_at
	)
	values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12,
		case when ` + insertHeadEnvelopeIdentityDue + ` then 0 else ` + upsertHeadRule.rule("$7::text") + ` end,
		$15, $16, nullif($18::text, ''), $13, nullif($19::text, ''), $12,
		case when ` + upsertHeadNewIdentity + ` then $20::bigint end,
		case when ` + upsertHeadNewIdentity + ` then $21::bigint end,
		$22::text, $3, $11, nullif($23::text, ''),
		case when ` + upsertHeadVerifiedRepositoryIdentity + ` then $20::bigint end,
		case when ` + upsertHeadVerifiedRepositoryIdentity + ` then $21::bigint end,
		nullif($24::text, ''),
		case when not $17::boolean or $24::text <> '' then $3 end, $5, $11,
		case when $25::bigint > 0 then $25::bigint end,
		case when ` + insertTaskMergeOrder + ` then $11 end,
		case when ` + insertTaskMergeOrder + ` then coalesce($29::timestamptz, clock_timestamp()) end,
		$30::bigint[], case when $30::bigint[] is not null then $3 end,
		case when $30::bigint[] is not null then $5 end, case when $30::bigint[] is not null then $31::timestamptz end,
		$32::timestamptz)
	on conflict (lower(repo), number) do update set
		(` + headLaidColumns + `) = (` + strings.Join(upsertHeadRules, ", ") + `),
		facts_at = ` + upsertHeadFacts + `,
		pull_repository_id = ` + upsertHeadRepositoryID + `,
		pull_request_id = ` + upsertHeadPullID + `,
		held_repository_id = excluded.held_repository_id,
		task_base_refresh_after = case when ` + upsertHeadNewMerge + `
			or ($17::boolean and stored.read_via is not null)
			or (excluded.read_via is not null and excluded.read_via is distinct from stored.read_via)
			or excluded.held_repository_id is distinct from stored.held_repository_id
			then null else stored.task_base_refresh_after end,
		task_base_route_event_at = case when ` + upsertHeadObservesSettledTaskMerge + ` then excluded.event_at
			when ` + upsertHeadNewMerge + ` then null else stored.task_base_route_event_at end,
		task_base_route_read_at = case when ` + upsertHeadObservesSettledTaskMerge + ` then coalesce($29::timestamptz, clock_timestamp())
			when ` + upsertHeadNewMerge + ` then null else stored.task_base_route_read_at end,
		ci_head_version = case when ` + upsertHeadPush + `
			then coalesce(stored.ci_head_version, 0) + 1 else stored.ci_head_version end,
		ci_read_sha = case when ` + upsertHeadPush + ` then null else stored.ci_read_sha end,
		ci_read_version = case when ` + upsertHeadPush + ` then null else stored.ci_read_version end,
		attribution_source = case when $13::boolean
			then excluded.attribution_source when ` + upsertHeadOtherPull + ` then 'none' else stored.attribution_source end,
		title = excluded.title,
		url = excluded.url,
		verified_head_repository = case when ` + upsertHeadAppliesRepositoryObservation + `
			then excluded.verified_head_repository else stored.verified_head_repository end,
		verified_repository_head_sha = case when ` + upsertHeadAppliesRepositoryObservation + `
			then excluded.verified_repository_head_sha else stored.verified_repository_head_sha end,
		verified_repository_event_at = case when ` + upsertHeadAppliesRepositoryObservation + `
			then excluded.verified_repository_event_at else stored.verified_repository_event_at end,
		verified_repository_pull_repository_id = case when ` + upsertHeadAppliesRepositoryObservation + `
			then excluded.verified_repository_pull_repository_id else stored.verified_repository_pull_repository_id end,
		verified_repository_pull_request_id = case when ` + upsertHeadAppliesRepositoryObservation + `
			then excluded.verified_repository_pull_request_id else stored.verified_repository_pull_request_id end,
		pull_request_author = case when ` + upsertHeadRecreatedRepo + ` then excluded.pull_request_author
			else coalesce(stored.pull_request_author, excluded.pull_request_author) end,
		commit_keys_head = case when ` + upsertHeadRecreatedRepo + ` then null else stored.commit_keys_head end,
		commit_keys_base = case when ` + upsertHeadRecreatedRepo + ` then null else stored.commit_keys_base end,
		commit_keys = case when ` + upsertHeadRecreatedRepo + ` then null else stored.commit_keys end,
		commit_trailer_keys = case when ` + upsertHeadRecreatedRepo + ` then null else stored.commit_trailer_keys end,
		commit_keys_version = case when ` + upsertHeadRecreatedRepo + ` then null else stored.commit_keys_version end,
		base_sha = case when ` + upsertHeadKeepsBase + ` then stored.base_sha else excluded.base_sha end,
		base_sha_head = case when ` + upsertHeadKeepsBase + ` then stored.base_sha_head else excluded.base_sha_head end,
		base_sha_ref = case when ` + upsertHeadKeepsBase + ` then stored.base_sha_ref else excluded.base_sha_ref end,
		base_sha_event_at = case when ` + upsertHeadKeepsBase + ` then stored.base_sha_event_at else excluded.base_sha_event_at end,
		base_sha_unordered = case when ` + upsertHeadReplaced + ` then stored.base_sha_unordered
			else ` + upsertHeadBaseConflict + ` end,
		pull_created_at = case when ` + upsertHeadReplaced + ` then stored.pull_created_at
			when ` + upsertHeadOtherPull + ` or ` + upsertHeadRecreatedRepo + ` then excluded.pull_created_at
			else coalesce(stored.pull_created_at, excluded.pull_created_at) end,
		size_read_tried_at = case when not ` + upsertHeadReplaced + `
			and (` + upsertHeadNewMerge + ` or stored.state <> excluded.state or stored.base_ref <> ` + upsertHeadCountBase + `)
			then null else stored.size_read_tried_at end,
		(file_counts, file_counts_head_sha, file_counts_base_ref, file_counts_read_at) = (
			select counts, head, base, read_at from (values
				(excluded.file_counts, excluded.file_counts_head_sha, excluded.file_counts_base_ref, excluded.file_counts_read_at,
					case when not ` + upsertHeadReplaced + ` and excluded.file_counts_base_ref = ` + upsertHeadCountBase + ` then 1 end),
				(stored.file_counts, stored.file_counts_head_sha, stored.file_counts_base_ref, stored.file_counts_read_at,
					case when stored.state = excluded.state and not ` + upsertHeadOtherPull + `
						and (excluded.merged_at is null or stored.merged_at = excluded.merged_at)
						and (` + upsertHeadReplaced + ` or
							(stored.file_counts_head_sha, stored.file_counts_base_ref) = (excluded.head_sha, ` + upsertHeadCountBase + `))
					then 2 end)
			) as observed(counts, head, base, read_at, priority)
			where counts is not null and priority is not null order by read_at desc nulls last, priority limit 1),
		head_before_sha = case when ` + upsertHeadReplaced + ` then stored.head_before_sha
			when excluded.head_before_sha is not null or excluded.head_sha <> stored.head_sha then excluded.head_before_sha
			else stored.head_before_sha end
	where ` + upsertHeadGuard + `
	returning issue_key, $12::timestamptz is not null and stored.checked_at is null and ` + upsertHeadLaterMark + ` as marked)
	select exists (select from written), coalesce((select marked from written), false), (select issue_key from written)`

func upsertHeadRow(ctx context.Context, db store.Queryer, head PullRequestHead) (applied, marked bool, issue *string, err error) {
	mergeCommit, mergedAt := "", (*time.Time)(nil)
	if head.State == "merged" {
		mergeCommit, mergedAt = head.MergeCommitSHA, head.MergedAt
	}
	baseSHA := head.BaseSHA
	if len(baseSHA) != len(head.HeadSHA) || !commitid.Valid(baseSHA) || commitid.Zero(baseSHA) ||
		!commitid.Valid(head.HeadSHA) || commitid.Zero(head.HeadSHA) || head.BaseRef == "" {
		baseSHA = ""
	}
	counts := head.fileCounts
	if (head.State != "open" && (head.State != "merged" || mergedAt == nil)) ||
		!commitid.Valid(head.HeadSHA) || commitid.Zero(head.HeadSHA) || head.BaseRef == "" {
		counts = nil
	}
	credited, uncredited := head.attributionRules()
	var repositoryObservation *string
	if head.VerifiedHeadRepository != "" ||
		(head.headRepositoryDeleted && head.PullRepositoryID > 0 && head.PullRequestID > 0 && head.EventAt != nil && head.HeadSHA != "") {
		repositoryObservation = &head.VerifiedHeadRepository
	}
	err = db.QueryRow(ctx, upsertHeadQuery,
		head.Repo, head.Number, head.HeadSHA, head.HeadRef, head.BaseRef, head.State,
		head.IssueKey, head.AttributionSource, head.Title, head.URL, head.EventAt, head.CheckedAt,
		head.AttributionComplete, credited, mergeCommit, mergedAt, head.FromEvent, head.Before, head.ReadVia,
		head.PullRepositoryID, head.PullRequestID, repositoryObservation, head.PullRequestAuthor, baseSHA,
		head.HeldRepositoryID, head.unreadMarks, uncredited, head.eventOnly, taskMergeObservedAt(ctx, head),
		counts, head.fileCountsReadAt, head.pullCreatedAt,
	).Scan(&applied, &marked, &issue)
	if err != nil {
		return false, false, nil, fmt.Errorf("store the head of %s#%d: %w", head.Repo, head.Number, err)
	}
	if !applied && head.FromEvent && len(counts) != 0 && head.fileCountsReadAt != nil &&
		head.PullRepositoryID > 0 && head.PullRequestID > 0 {
		err := db.QueryRow(ctx, `
			update pull_request_heads
			set file_counts = $7, file_counts_head_sha = $3, file_counts_base_ref = $4, file_counts_read_at = $8,
				pull_created_at = coalesce(pull_created_at, $12)
			where repo = $1 and number = $2 and state = $10
			  and merged_at is not distinct from $11
			  and head_sha = $3 and base_ref = $4
			  and pull_repository_id = $5 and pull_request_id = $6
			  and event_at > $9
			  and (file_counts is null or (file_counts_head_sha, file_counts_base_ref) is distinct from ($3, $4)
			       or file_counts_read_at is null or file_counts_read_at <= $8)
			returning true`,
			head.Repo, head.Number, head.HeadSHA, head.BaseRef, head.PullRepositoryID, head.PullRequestID,
			counts, head.fileCountsReadAt, head.EventAt, head.State, mergedAt, head.pullCreatedAt).Scan(new(bool))
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return false, false, nil, fmt.Errorf("store the size of the unchanged head of %s#%d: %w", head.Repo, head.Number, err)
		}
	}
	return applied, marked, issue, nil
}

var stampPullRequestHeadChecked = stampPullRequestHeadCheckedAs("")

// refusedAnswerDigest marks a row that refused GitHub's answer, apart from one GitHub did not answer
// for, whose digest is empty: only the second is read again for its provider IDs.
const refusedAnswerDigest = "refused-answer"

func stampPullRequestHeadCheckedAs(digest string) string {
	return `
	update pull_request_heads set checked_at = $3, read_inputs_digest = '` + digest + `',
		attribution_rule = coalesce($4::integer, case when checked_at is null then ` + strconv.Itoa(attributionRuleUnidentified) + ` else attribution_rule end),
		base_sha = case when base_sha_unordered then null else base_sha end,
		base_sha_unordered = false,
		base_sha_head = coalesce(base_sha_head, head_sha),
		base_sha_ref = case when base_sha_head is null then base_ref else base_sha_ref end,
		base_sha_event_at = case when base_sha_head is null then event_at else base_sha_event_at end
	where repo = $1 and number = $2 and unread_marks <= $5`
}

// MarkPullRequestHeadChecked stamps checked_at on a row the reconcile read but could not
// complete — the repository unreadable, the pull request gone — so one unreadable pull request
// does not hold the batch every pass. It stamps attribution_rule with it, from the constant and
// not from a parameter, since the row the caller could not read is one the current rule has now
// been offered: that is the same bound the refresh carries, and without it a merged row credited
// to nobody whose pull request is gone would come back to the merged arm every pass for ever. It
// reads no attribution, so it leaves the row's issue and its attribution_complete as the last
// write left them (UpsertPullRequestHead). A read of a parent's pull request that GitHub failed to
// answer now keeps the row's rule instead, and gives a row with no read time, whatever left it
// unread, the rule of one that owes a read (ReadParentPullRequests).
//
// unreadMarks is the number of the newest mark when the read began, 0 where none had been made. A
// row with a later mark is left unread (UpsertPullRequestHead).
func MarkPullRequestHeadChecked(ctx context.Context, pool *store.Pool, repoFull string, number int, unreadMarks int64, now time.Time) error {
	if err := execDiscoveryWrite(ctx, pool, stampPullRequestHeadChecked, repoFull, number, now, AttributionRuleVersion, unreadMarks); err != nil {
		return fmt.Errorf("stamp the head of %s#%d: %w", repoFull, number, err)
	}
	return nil
}

const lateCopyLimit = time.Hour

func settleRefusedAnswer(ctx context.Context, pool *store.Pool, answer PullRequestHead, now time.Time) error {
	if err := execDiscoveryWrite(ctx, pool, stampPullRequestHeadCheckedAs(refusedAnswerDigest)+`
		and coalesce(event_at < $3::timestamptz - $6::interval, true)`,
		answer.Repo, answer.Number, now, AttributionRuleVersion, answer.unreadMarks, lateCopyLimit); err != nil {
		return fmt.Errorf("settle the head of %s#%d, which refuses GitHub's answer: %w", answer.Repo, answer.Number, err)
	}
	return nil
}

func stampRefusedWindowHead(ctx context.Context, pool *store.Pool, repoFull string, number int, unreadMarks int64, now time.Time) error {
	err := execDiscoveryWrite(ctx, pool, `
		with stamped as (`+stampPullRequestHeadChecked+`
			returning number, state, issue_key
		), owed as (
			insert into pull_request_link_reads (repo, number, generation, due_at)
			select lower($1), number, nextval('pull_request_link_read_generations'), clock_timestamp() + $6::interval
			from stamped where state = 'open' and issue_key is null
			on conflict (repo, number) do update set generation = excluded.generation
			returning repo
		)
		select pg_notify($7, '') from owed`,
		repoFull, number, now, AttributionRuleVersion, unreadMarks, windowLinkRetryAfter, mergewindow.MergeWindowChannel)
	if err != nil {
		return fmt.Errorf("stamp the unread head of %s#%d: %w", repoFull, number, err)
	}
	return nil
}

type headCommitKeys struct {
	head, base string
	commitKeys
}

func readCommitKeys(at commitHead, messages []string) *headCommitKeys {
	if messages == nil || at.sha == "" || !at.baseRead {
		return nil
	}
	return &headCommitKeys{head: at.sha, base: at.base, commitKeys: commitKeys{keys: attributiontext.Keys(messages...), trailerKeys: commitTrailerKeys(messages)}}
}

const storeCommitKeys = `
	update pull_request_heads set commit_keys_head = $3, commit_keys_base = $4, commit_keys = $5, commit_trailer_keys = $6,
		commit_keys_version = $7
	where repo = $1 and number = $2 and head_sha = $3 and base_ref = $4`

const storeReadInputs = `update pull_request_heads set read_inputs_digest = $3 where repo = $1 and number = $2`

func storedCommitKeys(ctx context.Context, db store.Queryer, repoFull string, number int, head, base string, pullID int64) (*commitKeys, error) {
	var keys commitKeys
	err := db.QueryRow(ctx, `
		select h.commit_keys, h.commit_trailer_keys, exists (
			select from pull_request_items i
			where i.repo = $6 and i.number = h.number and i.own_inputs->>'head_sha' = $3 and i.own_inputs->>'base_ref' = $4
				and (i.own_inputs->>'version')::integer = $5 and i.own_inputs->'inputs'->'CommitKeys' = to_jsonb(h.commit_keys)
				and i.own_inputs->'inputs'->'CommitTrailerKeys' = to_jsonb(h.commit_trailer_keys)
		) from pull_request_heads h
		where lower(h.repo) = lower($1) and h.number = $2 and h.commit_keys_head = $3 and h.commit_keys_base = $4 and h.commit_keys_version = $5
			and not `+anotherPullRequest("h.pull_request_id", "$7::bigint")+`
		order by h.repo limit 1`, repoFull, number, head, base, attributiontext.Version, refs.RepoKey(repoFull), pullID).Scan(&keys.keys, &keys.trailerKeys, &keys.whole)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return nil, nil
	case err != nil:
		return nil, fmt.Errorf("read the stored commit keys of %s#%d at %s: %w", repoFull, number, head, err)
	}
	return &keys, nil
}
