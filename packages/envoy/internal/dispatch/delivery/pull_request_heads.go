package delivery

import (
	"cmp"
	"context"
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
	"github.com/sjawhar/envoy/httpoutage"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type PullRequestHead struct {
	Repo                     string
	Number                   int
	HeadSHA                  string
	HeadRef                  string
	BaseRef                  string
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
	attributionCheck         *headAttributionCheck
	windowClaimKey           string
	windowClaimRead          bool
	windowClaimInRepo        bool
	windowAttributionPending bool
}

type headAttributionCheck struct {
	attributor *Attributor
	facts      attributionFacts
	headRepo   string
}

const storeWindowClaim = `
	with written as (
		insert into merge_bot_pull_request_claims as claim (repo, number, head_sha, updated_at, body_issue_key, head_in_repo)
		select h.repo, h.number, h.head_sha, h.event_at, $3, $4
		from pull_request_heads h where h.repo = $1 and h.number = $2 and h.state = 'open'
			and h.head_sha = $5 and h.event_at is not distinct from $6::timestamptz
		on conflict (repo, number) do update set
			(head_sha, updated_at, body_issue_key, head_in_repo) =
			(excluded.head_sha, excluded.updated_at, excluded.body_issue_key, excluded.head_in_repo)
		where (claim.head_sha, claim.updated_at, claim.body_issue_key, claim.head_in_repo) is distinct from
			(excluded.head_sha, excluded.updated_at, excluded.body_issue_key, excluded.head_in_repo)
		returning 1
	)
	select pg_notify($7, '') from written`

func PullRequestHeadState(state string, merged bool) string {
	if merged {
		return "merged"
	}
	if state == "closed" {
		return "closed"
	}
	return "open"
}

func envelopeHeadState(payload map[string]string) (state string, stated bool) {
	merged := payload["merged"] == "true"
	if given := payload["state"]; given != "" || merged {
		return PullRequestHeadState(given, merged), true
	}
	switch payload["action"] {
	case "closed":
		return "closed", true
	case "opened", "reopened":
		return "open", true
	}
	return "open", false
}

var ErrHeadNotStored = errors.New("the pull request's head row was not stored")

func markHeadNotStored(err error) error {
	return fmt.Errorf("%w: %w", ErrHeadNotStored, err)
}

func UpsertPullRequestHead(ctx context.Context, pool *store.Pool, broker *events.Broker, head PullRequestHead) error {
	_, err := upsertPullRequestHead(ctx, pool, broker, head)
	return err
}

func upsertPullRequestHead(ctx context.Context, pool *store.Pool, broker *events.Broker, head PullRequestHead) (string, error) {
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return "", fmt.Errorf("%w: open the write of the head of %s#%d: %w", ErrHeadNotStored, head.Repo, head.Number, err)
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	if claimed, err := claimEffect(ctx, tx, effectPullRequestHead); err != nil || !claimed {
		if err != nil {
			return "", fmt.Errorf("%w: record the delivery of the head of %s#%d: %w", ErrHeadNotStored, head.Repo, head.Number, err)
		}
		return "", nil
	}
	written, err := upsertPullRequestHeadInTx(ctx, tx, broker, head)
	if err != nil {
		return "", err
	}
	if err := tx.Commit(ctx); err != nil {
		return "", fmt.Errorf("%w: store the head of %s#%d: %w", ErrHeadNotStored, written.repo, head.Number, err)
	}
	for _, event := range written.moved {
		broker.Publish(event)
	}
	return written.repo, nil
}

type headWritten struct {
	repo  string
	moved []model.Event
}

func upsertPullRequestHeadInTx(ctx context.Context, tx pgx.Tx, broker *events.Broker, head PullRequestHead) (headWritten, error) {
	seedsBranch := head.seedsBranch()
	records := broker != nil && head.AttributionComplete
	if _, err := tx.Exec(ctx, refs.PullRequestHeadLock, head.Repo, head.Number); err != nil {
		return headWritten{}, markHeadNotStored(err)
	}
	if err := endCommitPullReads(ctx, tx, head.Repo, head.HeadSHA); err != nil {
		return headWritten{}, markHeadNotStored(err)
	}
	repo, err := storedHeadSpelling(ctx, tx, head.Repo, head.Number)
	if err != nil {
		return headWritten{}, err
	}
	var moved []model.Event
	if repo != head.Repo {
		var writes *string
		if records {
			writes = head.IssueKey
		}
		dropped, err := rekeyAndDropHead(ctx, tx, broker, head.Repo, repo, head.Number, writes)
		if err != nil {
			return headWritten{}, markHeadNotStored(err)
		}
		moved = dropped
	}
	head.Repo = repo
	left, stored, err := headIssueBefore(ctx, tx, head.Repo, head.Number)
	if err != nil {
		return headWritten{}, err
	}
	if !stored {
		before, err := attributionBefore(ctx, tx, head.Repo, head.Number)
		if err != nil {
			return headWritten{}, markHeadNotStored(err)
		}
		left = before.issue
		if !head.AttributionComplete {
			head.IssueKey, head.AttributionSource = before.issue, before.source
		}
		if head.attributionCheck != nil {
			if _, err := tx.Exec(ctx, insertHeadForAttribution,
				head.Repo, head.Number, head.HeadSHA, head.HeadRef, head.BaseRef, head.State,
				head.EventAt, head.CheckedAt, AttributionRuleVersion, left, before.source); err != nil {
				return headWritten{}, markHeadNotStored(err)
			}
			if left, _, err = headIssueBefore(ctx, tx, head.Repo, head.Number); err != nil {
				return headWritten{}, err
			}
		}
	}
	overtaken := false
	if check := head.attributionCheck; check != nil {
		again, err := check.attributor.headAttribution(ctx, silentLog, tx, check.facts, check.headRepo)
		if err != nil {
			return headWritten{}, markHeadNotStored(err)
		}
		overtaken = !sameText(again.issueKey, head.IssueKey) || again.source != head.AttributionSource
		if overtaken {
			head.AttributionComplete, head.IssueKey = false, left
		} else {
			head.AttributionReason = again.reason
		}
	}
	applied, err := upsertHeadRow(ctx, tx, head)
	if err != nil {
		return headWritten{}, err
	}
	written := headWritten{repo: head.Repo}
	if applied {
		if head.windowClaimRead {
			if _, err := tx.Exec(ctx, storeWindowClaim, head.Repo, head.Number, head.windowClaimKey,
				head.windowClaimInRepo, head.HeadSHA, head.EventAt, mergewindow.MergeWindowChannel); err != nil {
				return headWritten{}, markHeadNotStored(err)
			}
		}
		recordMove := records && !sameText(left, head.IssueKey)
		if recordMove {
			if _, err := claimEffect(ctx, tx, effectAttribution); err != nil {
				return headWritten{}, markHeadNotStored(err)
			}
		}
		if written.moved, err = writeHeadAttributionAndLinkRead(ctx, tx, broker, head, left, recordMove); err != nil {
			return headWritten{}, markHeadNotStored(err)
		}
	}
	if head.windowAttributionPending && applied {
		if _, err := tx.Exec(ctx, incompleteWindowAttribution, head.Repo, head.Number, windowLinkRetryAfter, mergewindow.MergeWindowChannel); err != nil {
			return headWritten{}, markHeadNotStored(err)
		}
	}
	if overtaken && applied {
		if unread, owed := head.attributionCheck.attributor.oweWindowReads(ctx, tx, head.Repo, head.Number, true); unread != nil || owed != nil {
			if unread != nil {
				return headWritten{}, markHeadNotStored(unread)
			}
			return headWritten{}, markHeadNotStored(owed)
		}
	}
	if err := writeHeadLifetime(ctx, tx, head); err != nil {
		return headWritten{}, err
	}
	if seedsBranch {
		if err := writeBranchCommit(ctx, tx, head.Repo, head.BaseRef, head.MergeCommitSHA, true, time.Now()); err != nil {
			return headWritten{}, fmt.Errorf("%w: %w", ErrHeadNotStored, err)
		}
	}
	if applied && head.AttributionComplete {
		if _, err := tx.Exec(ctx, followHeadIssue, head.Repo, head.Number, head.IssueKey); err != nil {
			return headWritten{}, markHeadNotStored(err)
		}
	}
	written.moved = append(moved, written.moved...)
	return written, nil
}

func storedHeadSpelling(ctx context.Context, tx pgx.Tx, repo string, number int) (string, error) {
	var stored string
	err := tx.QueryRow(ctx, `
		select repo from pull_request_heads where lower(repo) = lower($1) and number = $2 order by repo limit 1
	`, repo, number).Scan(&stored)
	if err == nil {
		return stored, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return "", fmt.Errorf("%w: read the spelling %s#%d is stored under: %w", ErrHeadNotStored, repo, number, err)
	}
	return repo, nil
}

func pullRequestReadVia(ctx context.Context, db store.Queryer, repoFull string, number int) (string, error) {
	var readVia string
	err := db.QueryRow(ctx, `
		select coalesce(read_via, '') from pull_request_heads where lower(repo) = lower($1) and number = $2 order by repo limit 1
	`, repoFull, number).Scan(&readVia)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read the repository %s#%d was learned through: %w", repoFull, number, err)
	}
	return readVia, nil
}

func writeHeadLifetime(ctx context.Context, tx pgx.Tx, head PullRequestHead) error {
	closes := head.State != "open"
	if closes || head.Reopened {
		if _, err := tx.Exec(ctx, endHeadLifetime, head.Repo, head.Number, closes, head.Reopened, head.EventAt); err != nil {
			return fmt.Errorf("%w: bound the open lifetime of %s#%d: %w", ErrHeadNotStored, head.Repo, head.Number, err)
		}
	}
	if head.Before != "" {
		if _, err := tx.Exec(ctx, recordFormerHead, head.Repo, head.Number, head.Before, head.EventAt); err != nil {
			return fmt.Errorf("%w: record the head %s#%d left: %w", ErrHeadNotStored, head.Repo, head.Number, err)
		}
	}
	return nil
}

const endHeadLifetime = `
	with bounds as (
		update pull_request_heads h set
			closed_at = case when $3::boolean
				then greatest(coalesce(h.closed_at, '-infinity'::timestamptz), coalesce($5::timestamptz, now()))
				else h.closed_at end,
			opened_at = case when $4::boolean
				then greatest(coalesce(h.opened_at, '-infinity'::timestamptz), coalesce($5::timestamptz, now()))
				else h.opened_at end
		where h.repo = $1 and h.number = $2
		returning greatest(h.closed_at, h.opened_at) as cutoff
	)
	delete from pull_request_former_heads f using bounds
	where lower(f.repo) = any(check_states_repo_spellings($1)) and f.number = $2
		and bounds.cutoff is not null and (f.event_at is null or f.event_at <= bounds.cutoff)`

const recordFormerHead = `
	insert into pull_request_former_heads (repo, number, head_sha, event_at)
	select h.repo, h.number, $3, $4::timestamptz from pull_request_heads h
	where h.repo = $1 and h.number = $2 and h.state = 'open'
		and (greatest(h.closed_at, h.opened_at) is null or $4::timestamptz > greatest(h.closed_at, h.opened_at))
	on conflict (repo, number, head_sha) do update
		set event_at = greatest(pull_request_former_heads.event_at, excluded.event_at)`

func (head PullRequestHead) seedsBranch() bool {
	return head.State == "merged" && head.BaseRef != "" && head.MergeCommitSHA != ""
}

const AttributionEventType = "issue.pull_request_attribution_changed"

var AttributionEventActor = model.Actor{Kind: "system", ID: "delivery-attribution"}

type IssuePullRequestAttributionEventPayload struct {
	Repo   string  `json:"repo"`
	Number int     `json:"number"`
	URL    string  `json:"url"`
	From   *string `json:"from"`
	To     *string `json:"to"`
	Source string  `json:"source"`
	Reason string  `json:"reason"`
}

func attributionMoveEvents(repo string, number int, url string, from, to *string, source, reason string) []model.Event {
	payload := IssuePullRequestAttributionEventPayload{
		Repo: repo, Number: number, URL: url, From: from, To: to, Source: source, Reason: reason,
	}
	moves := make([]model.Event, 0, 2)
	for _, issue := range []*string{from, to} {
		if issue != nil {
			moves = append(moves, model.Event{IssueKey: issue, Type: AttributionEventType, Actor: AttributionEventActor, Payload: payload})
		}
	}
	return moves
}

func writeHeadAttributionAndLinkRead(
	ctx context.Context, tx pgx.Tx, broker *events.Broker, head PullRequestHead, left *string, recordMove bool,
) ([]model.Event, error) {
	var changes []model.Event
	if recordMove {
		changes = attributionMoveEvents(head.Repo, head.Number, head.URL, left, head.IssueKey, head.AttributionSource, head.AttributionReason)
		if err := broker.LockOwners(ctx, tx, changes...); err != nil {
			return nil, fmt.Errorf("record the attribution of %s#%d: %w", head.Repo, head.Number, err)
		}
	}
	if err := store.RunWrite(ctx, tx, func(batch *store.WriteBatch) error {
		for i, event := range changes {
			if err := broker.QueueAppend(batch, event, func(written model.Event) {
				changes[i] = written
			}); err != nil {
				return fmt.Errorf("record the attribution of %s#%d: %w", head.Repo, head.Number, err)
			}
		}
		batch.Queue("unpark the linked read", unparkLinkedRead, head.Repo, head.Number)
		return nil
	}); err != nil {
		return nil, err
	}
	return changes, nil
}

var followHeadIssue = `
	update delivery_pull_requests pr
	set issue_key = $3::text, attribution_inputs_stale = true, attribution_gone_since = null, attribution_retry_after = null,
		updated_at = greatest(clock_timestamp(), pr.updated_at + interval '1 microsecond')
	from (
		select stored.repo, stored.number, h.repo as head_repo
		from delivery_pull_requests stored
		` + followedHeadJoin("stored") + `
		where lower(stored.repo) = lower($1) and stored.number = $2
	) followed
	where pr.repo = followed.repo and pr.number = followed.number and followed.head_repo = $1
		and pr.issue_key is distinct from $3::text`

func headIssueBefore(ctx context.Context, tx pgx.Tx, repoFull string, number int) (*string, bool, error) {
	var issue *string
	err := tx.QueryRow(ctx, `
		select issue_key from pull_request_heads where repo = $1 and number = $2 for no key update
	`, repoFull, number).Scan(&issue)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("%w: read the issue of %s#%d: %w", ErrHeadNotStored, repoFull, number, err)
	}
	return issue, true, nil
}

type creditBefore struct {
	issue  *string
	source string
}

func attributionBefore(ctx context.Context, tx pgx.Tx, repoFull string, number int) (creditBefore, error) {
	var headed bool
	var headIssue, headSource, recordIssue, movedBy *string
	err := tx.QueryRow(ctx, `
		select h.repo is not null, h.issue_key, h.attribution_source, r.issue_key,
			(select e.payload->>'source' from events e
			where e.issue_key = r.issue_key and e.type = $3 and e.payload->>'to' = r.issue_key
				and lower(e.payload->>'repo') = lower(pr.repo) and e.payload->>'number' = pr.number::text
			order by e.seq desc limit 1)
		from (select $1::text as repo, $2::int as number) pr
		`+followedHeadJoin("pr")+`
		`+ownerRowJoin("pr"), repoFull, number, AttributionEventType).Scan(&headed, &headIssue, &headSource, &recordIssue, &movedBy)
	if err != nil {
		return creditBefore{}, fmt.Errorf("read what %s#%d is credited to: %w", repoFull, number, err)
	}
	switch {
	case headed:
		return creditBefore{issue: headIssue, source: *headSource}, nil
	case recordIssue != nil && movedBy != nil:
		return creditBefore{issue: recordIssue, source: *movedBy}, nil
	}
	return creditBefore{issue: recordIssue, source: string(sourceNone)}, nil
}

const ownContextRollbackBound = 2 * time.Second

func rollbackOnItsOwnContext(ctx context.Context, tx pgx.Tx) {
	rollback, cancel := context.WithTimeout(context.WithoutCancel(ctx), ownContextRollbackBound)
	defer cancel()
	_ = tx.Rollback(rollback)
}

const headLaidColumns = `head_sha, base_ref, state, issue_key, event_at, checked_at, head_ref, merge_commit_sha, merged_at, attribution_rule, attribution_complete, read_via`

type headComparisons struct {
	headColumn, stateColumn, merged string
}

func headLaidRules(complete, hasMerge, hasReadVia, fromEvent, replacedHead string, compare headComparisons) (rules []string, guard string) {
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
	state := "excluded.state"
	checked := "case when " + readConflict + " then null else excluded.checked_at end"
	rule := "case when excluded.checked_at is null then stored.attribution_rule else excluded.attribution_rule end"
	headSHA, baseRef, headRef := "excluded.head_sha", "excluded.base_ref", "excluded.head_ref"
	readVia := "case when " + hasReadVia + " then excluded.read_via else stored.read_via end"
	if fromEvent != "" {
		readVia = "case when " + fromEvent + " then null when " + hasReadVia + " then excluded.read_via else stored.read_via end"
		noNewer := "(" + fromEvent + " and not coalesce(excluded.event_at > stored.event_at, false))"
		unordered := "(" + noNewer + " and " + stateDiffers + " and " + writeState + " <> " + compare.merged + ")"
		state = "case when " + unordered + " then 'open' else excluded.state end"
		moved := "(" + noNewer + " and " + headDiffers + ")"
		checked = "case when " + unordered + " or " + moved + " or " + readConflict + " then null when " + noNewer + " then stored.checked_at else excluded.checked_at end"
		rule = "case when " + noNewer + " or excluded.checked_at is null then stored.attribution_rule else excluded.attribution_rule end"
		if replacedHead != "" {
			replaced := headCopyOfReplaced(fromEvent, replacedHead, compare.headColumn)
			headSHA = "case when " + replaced + " then stored.head_sha else excluded.head_sha end"
			baseRef = "case when " + replaced + " then stored.base_ref else excluded.base_ref end"
			headRef = "case when " + replaced + " then stored.head_ref else excluded.head_ref end"
		}
	}
	return []string{
		headSHA, baseRef, state,
		"case when " + complete + " then excluded.issue_key else stored.issue_key end",
		"coalesce(excluded.event_at, stored.event_at)",
		checked,
		headRef,
		"case when " + hasMerge + " then excluded.merge_commit_sha else stored.merge_commit_sha end",
		"coalesce(excluded.merged_at, stored.merged_at)",
		rule,
		complete,
		readVia,
	}, guard
}

func headCopyOfReplaced(fromEvent, replacedHead, headColumn string) string {
	return "(" + fromEvent + " and not coalesce(excluded.event_at > stored.event_at, false) and coalesce(excluded." +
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

var upsertHeadRules, upsertHeadGuard = headLaidRules("$13::boolean", "excluded.merge_commit_sha <> ''", "excluded.read_via is not null",
	"$17::boolean", "stored.head_before_sha", headComparisons{headColumn: "head_sha", stateColumn: "state", merged: "'merged'"})

var upsertHeadReplaced = headCopyOfReplaced("$17::boolean", "stored.head_before_sha", "head_sha")

const upsertHeadPush = `($17::boolean and excluded.head_before_sha is not null)`

const insertHeadForAttribution = `
	insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state,
		event_at, checked_at, attribution_rule, issue_key, attribution_source)
	values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11) on conflict (repo, number) do nothing`

func LockPullRequestHead(ctx context.Context, tx pgx.Tx, repo string, number int) error {
	if _, err := tx.Exec(ctx, refs.PullRequestHeadLock, repo, number); err != nil {
		return fmt.Errorf("lock the head of %s#%d: %w", repo, number, err)
	}
	return nil
}

const linkReadHeadState = `h.state in ('open', 'merged')`

const unparkLinkedRead = `
	with made_due as (
		update pull_request_link_reads l set due_at = clock_timestamp()
		where l.repo = lower($1) and l.number = $2 and l.due_at = 'infinity'
			and exists (select from pull_request_heads h
				where h.repo = $1 and h.number = $2 and ` + linkReadHeadState + `)
		returning l.repo
	)
	select pg_notify('` + MergeWindowRefreshChannel + `', repo) from made_due`

var upsertHeadQuery = `
	with written as (insert into pull_request_heads as stored (
		repo, number, head_sha, head_ref, base_ref, state, issue_key, attribution_source,
		title, url, event_at, checked_at, attribution_rule, merge_commit_sha, merged_at, head_before_sha,
		attribution_complete, read_via
	)
	values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $14, $15, $16, nullif($18::text, ''), $13, nullif($19::text, ''))
	on conflict (repo, number) do update set
		(` + headLaidColumns + `) = (` + strings.Join(upsertHeadRules, ", ") + `),
		ci_head_version = case when ` + upsertHeadPush + `
			then coalesce(stored.ci_head_version, 0) + 1 else stored.ci_head_version end,
		ci_read_sha = case when ` + upsertHeadPush + ` then null else stored.ci_read_sha end,
		ci_read_version = case when ` + upsertHeadPush + ` then null else stored.ci_read_version end,
		attribution_source = case when $13::boolean
			then excluded.attribution_source else stored.attribution_source end,
		title = excluded.title,
		url = excluded.url,
		head_before_sha = case when ` + upsertHeadReplaced + ` then stored.head_before_sha
			when excluded.head_before_sha is not null or excluded.head_sha <> stored.head_sha then excluded.head_before_sha
			else stored.head_before_sha end
	where ` + upsertHeadGuard + `
	returning 1)
	select exists (select from written)`

func upsertHeadRow(ctx context.Context, db store.Queryer, head PullRequestHead) (bool, error) {
	mergeCommit, mergedAt := "", (*time.Time)(nil)
	if head.State == "merged" {
		mergeCommit, mergedAt = head.MergeCommitSHA, head.MergedAt
	}
	var applied bool
	err := db.QueryRow(ctx, upsertHeadQuery,
		head.Repo, head.Number, head.HeadSHA, head.HeadRef, head.BaseRef, head.State,
		head.IssueKey, head.AttributionSource, head.Title, head.URL, head.EventAt, head.CheckedAt,
		head.AttributionComplete, AttributionRuleVersion, mergeCommit, mergedAt, head.FromEvent, head.Before, head.ReadVia,
	).Scan(&applied)
	if err != nil {
		return false, fmt.Errorf("%w: store the head of %s#%d: %w", ErrHeadNotStored, head.Repo, head.Number, err)
	}
	return applied, nil
}

func rekeyAndDropHead(ctx context.Context, tx pgx.Tx, broker *events.Broker, dropped, survivingRepo string, number int, writes *string) ([]model.Event, error) {
	if _, err := tx.Exec(ctx, refs.PullRequestHeadLock, survivingRepo, number); err != nil {
		return nil, err
	}
	var moved []model.Event
	if broker != nil {
		var err error
		if moved, err = dropMoveEvents(ctx, tx, broker, dropped, survivingRepo, number, writes); err != nil {
			return nil, err
		}
	}
	if _, err := tx.Exec(ctx, `select check_states_rekey_former_heads($1, $2, $3)`, dropped, survivingRepo, number); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, `delete from pull_request_heads where repo = $1 and number = $2`, dropped, number); err != nil {
		return nil, err
	}
	return moved, nil
}

func dropMoveEvents(ctx context.Context, tx pgx.Tx, broker *events.Broker, dropped, survivingRepo string, number int, writes *string) ([]model.Event, error) {
	rows, err := tx.Query(ctx, `
		select repo, issue_key, attribution_source, url from pull_request_heads
		where number = $1 and repo in ($2, $3)
		order by repo collate "C"
		for no key update`, number, dropped, survivingRepo)
	if err != nil {
		return nil, err
	}
	type row struct {
		issue       *string
		source, url string
	}
	found := map[string]row{}
	for rows.Next() {
		var repo string
		var r row
		if err := rows.Scan(&repo, &r.issue, &r.source, &r.url); err != nil {
			rows.Close()
			return nil, err
		}
		found[repo] = r
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	left, leftFound := found[dropped]
	kept, keptFound := found[survivingRepo]
	if !leftFound || !keptFound || sameText(left.issue, kept.issue) {
		return nil, nil
	}
	moved := attributionMoveEvents(survivingRepo, number, kept.url, left.issue, kept.issue, kept.source,
		"the head row stored as "+dropped+" was dropped for the one stored as "+survivingRepo)
	owners := moved
	if writes != nil {
		owners = append(moved[:len(moved):len(moved)], model.Event{IssueKey: writes})
	}
	if err := broker.LockOwners(ctx, tx, owners...); err != nil {
		return nil, err
	}
	if err := store.RunWrite(ctx, tx, func(batch *store.WriteBatch) error {
		for i, event := range moved {
			if err := broker.QueueAppend(batch, event, func(written model.Event) { moved[i] = written }); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return nil, err
	}
	return moved, nil
}

type AttributedHead struct {
	Repo            string
	Number          int
	HeadSHA         string
	HeadRef         string
	InRepo          bool
	Open            bool
	CheckedAt       *time.Time
	EventAt         *time.Time
	LinkedRepo      string
	PullRepo        string
	MergedAt        *time.Time
	AttributionRule int
	MergeRank       int
}

func (head AttributedHead) ApplicabilityBranch() string {
	if !head.InRepo {
		return ""
	}
	return head.HeadRef
}

type MergeTime struct {
	Repo            string
	Number          int
	MergedAt        *time.Time
	AttributionRule int
}

func (head AttributedHead) RowRepo() string {
	return cmp.Or(head.PullRepo, head.Repo)
}

func (head AttributedHead) MergeTime() MergeTime {
	return MergeTime{Repo: head.RowRepo(), Number: head.Number, MergedAt: head.MergedAt, AttributionRule: head.AttributionRule}
}

type headsStatement struct {
	writer, answered string
}

func newHeadsStatement(terms, statement string, args int, keeps string) headsStatement {
	with := "with recursive "
	if terms != "" {
		with += terms + ",\n\t"
	}
	return headsStatement{
		writer:   with + storedHeadsRelation + "\n" + statement,
		answered: with + answeredHeadsRelation(args+1, keeps) + "\n" + statement,
	}
}

func (s headsStatement) query(answers HeadAnswers, args ...any) (string, []any) {
	if answers.empty() {
		return s.writer, args
	}
	return s.answered, append(args, answers.args()...)
}

const storedHeadsRelation = `pull_request_heads (repo, number, ` + headLaidColumns + `) as not materialized (
		select repo, number, ` + headLaidColumns + ` from public.pull_request_heads)`

func answeredHeadsRelation(first int, keeps string) string {
	parameters := make([]string, len(answerArrays))
	arrayOf := make(map[string]answerArray, len(answerArrays))
	for index, array := range answerArrays {
		parameters[index] = fmt.Sprintf("$%d::%s[] as %s", first+index, array.kind, array.name)
		arrayOf[array.name] = array
	}
	columns := strings.Split(headLaidColumns, ", ")
	rules, guard := headLaidRules("excluded.attribution_complete", "excluded.has_merge_commit", "excluded.has_read_via", "", "", headComparisons{
		headColumn: "head_code", stateColumn: "state_code", merged: strconv.Itoa(int(headStateCode("merged"))),
	})
	applies := "(" + guard + ")"
	lay := func(column, rule string) string {
		return fmt.Sprintf("case when not stored.found then excluded.%s when %s then %s else stored.%s end",
			column, applies, rule, column)
	}
	started := make([]string, len(columns))
	excluded := make([]string, len(columns), len(columns)+4)
	laying := make([]string, len(columns))
	laid := make([]string, len(columns))
	var storedNames, stored, carried []string
	for index, column := range columns {
		laying[index] = lay(column, rules[index])
		if arrayOf[column].kind == "text" {
			started[index] = "0::bigint"
			excluded[index] = "stored.next_place as " + column
			laid[index] = fmt.Sprintf("case laid.%s when 0 then laid.stored_%s else %s end",
				column, column, arrayOf[column].at("laid."+column))
			storedNames = append(storedNames, "stored_"+column)
			stored = append(stored, "stored."+column)
			carried = append(carried, "stored.stored_"+column)
			continue
		}
		started[index] = "stored." + column
		excluded[index] = arrayOf[column].at("stored.next_place") + " as " + column
		laid[index] = "laid." + column
	}
	excluded = append(excluded,
		arrayOf["has_merge_commit"].at("stored.next_place")+" as has_merge_commit",
		arrayOf["head_code"].at("stored.next_place")+" as head_code",
		arrayOf["state_code"].at("stored.next_place")+" as state_code",
		arrayOf["has_read_via"].at("stored.next_place")+" as has_read_via")
	startedCodes := "coalesce((select code.head_code from unnest(" + arrayOf["head_sha"].sql() + ", " +
		arrayOf["head_code"].sql() + ") as code (head_sha, head_code) where code.head_sha = stored.head_sha limit 1), 0), " +
		storedStateCode("stored.state")
	if rules[slices.Index(columns, "head_sha")] != "excluded.head_sha" || rules[slices.Index(columns, "state")] != "excluded.state" {
		panic("answeredHeadsRelation: a read's head or state rule is no longer the write's own value, so head_code and state_code no longer follow it")
	}
	layingCodes := lay("head_code", "excluded.head_code") + ", " + lay("state_code", "excluded.state_code")
	unnest := func(names ...string) string {
		arrays := make([]string, len(names))
		for index, column := range names {
			arrays[index] = arrayOf[column].sql()
		}
		return `unnest(` + strings.Join(arrays, ", ") + `) with ordinality as answer (` +
			strings.Join(names, ", ") + `, place)`
	}
	kept, keptPulls := "true", ""
	if keeps != "" {
		kept = "(lower(answer.repo), answer.number) in (select pull.repo, pull.number from kept_pulls pull)"
		keptPulls = `kept_pulls as materialized (
		select distinct lower(answer.repo) as repo, answer.number from ` + unnest("repo", "number", "head_sha") + `
		where ` + keeps + `
	),
	`
	}
	return `answers as materialized (
		select ` + strings.Join(parameters, ", ") + `
	),
	answered_heads as (
		select answer.*,
			row_number() over pull as step,
			lead(answer.place, 1, 0::bigint) over pull as next_place
		from ` + unnest("repo", "number") + `
		window pull as (partition by lower(answer.repo), answer.number order by answer.place)
	),
	` + keptPulls + `answer_places as materialized (
		select array_agg(answer.next_place order by answer.place) as next_places from answered_heads answer
	),
	laid_heads (repo, number, next_place, found, head_code, state_code, ` + headLaidColumns + `, ` + strings.Join(storedNames, ", ") + `) as (
		select coalesce(stored.repo, answer.repo),
			answer.number, answer.place, stored.repo is not null, ` + startedCodes + `,
			` + strings.Join(started, ", ") + `,
			` + strings.Join(stored, ", ") + `
		from answered_heads answer
		left join lateral (
			select spelled.* from public.pull_request_heads spelled
			where lower(spelled.repo) = lower(answer.repo) and spelled.number = answer.number
			order by spelled.repo
			limit 1
		) stored on true
		where answer.step = 1 and ` + kept + `
		union all
		select stored.repo, stored.number, (select places.next_places from answer_places places)[stored.next_place],
			true, ` + layingCodes + `,
			` + strings.Join(laying, ",\n\t\t\t") + `,
			` + strings.Join(carried, ", ") + `
		from laid_heads stored
		cross join lateral (select ` + strings.Join(excluded, ", ") + `) excluded
		where stored.next_place <> 0
	),
	pull_request_heads (repo, number, ` + headLaidColumns + `) as not materialized (
		select repo, number, ` + headLaidColumns + ` from (
			select repo, number, ` + headLaidColumns + `, false as laid from public.pull_request_heads
			union all
			select laid.repo, laid.number, ` + strings.Join(laid, ", ") + `, true from laid_heads laid
			where laid.next_place = 0
		) heads
		where heads.laid or (heads.repo, heads.number) not in (
			select laid.repo, laid.number from laid_heads laid where laid.next_place = 0
			union all
			select answer.repo, answer.number from answered_heads answer where ` + kept + `)
	)`
}

type HeadAnswers struct {
	columns   answerColumns
	merges    []PullRequestHead
	runs      map[pullRequestKey]heldRun
	headCodes map[string]int32
}

type pullRequestKey struct {
	repo   string
	number int
}

type heldRun struct {
	place, held int
}

type answerColumns struct {
	repo, headSHA, baseRef, state, headRef, mergeCommit, readVia []string
	number, attributionRule, headCode, stateCode                 []int32
	issueKey                                                     []*string
	complete, hasMerge, hasReadVia                               []bool
	eventAt, checkedAt, mergedAt                                 moments
}

type answerArray struct {
	name, kind, present string
}

var answerArrays = [...]answerArray{
	{"repo", "text", ""}, {"number", "integer", ""}, {"head_sha", "text", ""}, {"base_ref", "text", ""},
	{"state", "text", ""}, {"issue_key", "text", ""}, {"attribution_complete", "boolean", ""},
	{"event_at", "timestamptz", "has_event_at"}, {"checked_at", "timestamptz", "has_checked_at"},
	{"has_event_at", "boolean", ""}, {"has_checked_at", "boolean", ""},
	{"head_ref", "text", ""}, {"merge_commit_sha", "text", ""},
	{"merged_at", "timestamptz", "has_merged_at"}, {"has_merged_at", "boolean", ""},
	{"attribution_rule", "integer", ""}, {"has_merge_commit", "boolean", ""},
	{"head_code", "integer", ""}, {"state_code", "integer", ""},
	{"read_via", "text", "has_read_via"}, {"has_read_via", "boolean", ""},
}

var headStates = [...]string{"open", "closed", "merged"}

func PullRequestHeadStates() []string { return slices.Clone(headStates[:]) }

func headStateCode(state string) int32 {
	return int32(slices.Index(headStates[:], state) + 1)
}

func storedStateCode(column string) string {
	code := "case " + column
	for index, state := range headStates {
		code += fmt.Sprintf(" when '%s' then %d", state, index+1)
	}
	return code + " else 0 end"
}

func (a answerArray) sql() string {
	return "(select answers." + a.name + " from answers)"
}

func (a answerArray) at(place string) string {
	element := a.sql() + "[" + place + "]"
	if a.present == "" {
		return element
	}
	return "case when " + answerArray{name: a.present}.sql() + "[" + place + "] then " + element + " end"
}

func (a *HeadAnswers) Add(pulls CommitPulls) {
	c := &a.columns
	for _, head := range pulls.Heads {
		if head.State != "merged" {
			head.MergeCommitSHA, head.MergedAt = "", nil
		}
		if head.seedsBranch() && !pulls.stamped {
			a.merges = append(a.merges, head)
		}
		pull := pullRequestKey{repo: strings.ToLower(head.Repo), number: head.Number}
		run, known := a.runs[pull]
		held := 1
		if known && c.equalsButCheckedAt(run.place, head) {
			appends := run.held == 1 || (run.held == 2 && c.checkedAt.present[run.place] && head.CheckedAt == nil)
			if !appends {
				c.checkedAt.set(run.place, head.CheckedAt)
				continue
			}
			held = run.held + 1
		}
		if a.runs == nil {
			a.runs, a.headCodes = map[pullRequestKey]heldRun{}, map[string]int32{}
		}
		a.runs[pull] = heldRun{place: len(c.repo), held: held}
		headCode, coded := a.headCodes[head.HeadSHA]
		if !coded {
			headCode = int32(len(a.headCodes) + 1)
			a.headCodes[head.HeadSHA] = headCode
		}
		c.repo = append(c.repo, head.Repo)
		c.number = append(c.number, int32(head.Number))
		c.headSHA = append(c.headSHA, head.HeadSHA)
		c.baseRef = append(c.baseRef, head.BaseRef)
		c.state = append(c.state, head.State)
		c.issueKey = append(c.issueKey, head.IssueKey)
		c.complete = append(c.complete, head.AttributionComplete)
		c.eventAt.add(head.EventAt)
		c.checkedAt.add(head.CheckedAt)
		c.headRef = append(c.headRef, head.HeadRef)
		c.mergeCommit = append(c.mergeCommit, head.MergeCommitSHA)
		c.mergedAt.add(head.MergedAt)
		c.attributionRule = append(c.attributionRule, int32(AttributionRuleVersion))
		c.hasMerge = append(c.hasMerge, head.MergeCommitSHA != "")
		c.headCode = append(c.headCode, headCode)
		c.stateCode = append(c.stateCode, headStateCode(head.State))
		c.readVia = append(c.readVia, head.ReadVia)
		c.hasReadVia = append(c.hasReadVia, head.ReadVia != "")
	}
}

func (c *answerColumns) equalsButCheckedAt(place int, head PullRequestHead) bool {
	return c.repo[place] == head.Repo && c.headSHA[place] == head.HeadSHA && c.baseRef[place] == head.BaseRef &&
		c.state[place] == head.State && c.headRef[place] == head.HeadRef && c.mergeCommit[place] == head.MergeCommitSHA &&
		sameText(c.issueKey[place], head.IssueKey) && c.complete[place] == head.AttributionComplete &&
		sameMoment(c.mergedAt.at(place), head.MergedAt) &&
		sameMoment(c.eventAt.at(place), head.EventAt) && c.readVia[place] == head.ReadVia
}

func sameText(left, right *string) bool {
	if left == nil || right == nil {
		return left == nil && right == nil
	}
	return *left == *right
}

func sameMoment(left, right *time.Time) bool {
	if left == nil || right == nil {
		return left == nil && right == nil
	}
	return left.Equal(*right)
}

type moments struct {
	times   []time.Time
	present []bool
}

func (m *moments) add(moment *time.Time) {
	var held time.Time
	if moment != nil {
		held = *moment
	}
	m.times, m.present = append(m.times, held), append(m.present, moment != nil)
}

func (m *moments) set(place int, moment *time.Time) {
	m.times[place], m.present[place] = time.Time{}, moment != nil
	if moment != nil {
		m.times[place] = *moment
	}
}

func (m *moments) at(place int) *time.Time {
	if !m.present[place] {
		return nil
	}
	return &m.times[place]
}

func (a HeadAnswers) empty() bool {
	return len(a.columns.repo) == 0
}

func (a HeadAnswers) args() []any {
	c := a.columns
	return []any{
		c.repo, c.number, c.headSHA, c.baseRef, c.state, c.issueKey, c.complete, c.eventAt.times, c.checkedAt.times,
		c.eventAt.present, c.checkedAt.present,
		c.headRef, c.mergeCommit, c.mergedAt.times, c.mergedAt.present, c.attributionRule, c.hasMerge,
		c.headCode, c.stateCode, c.readVia, c.hasReadVia,
	}
}

var headsAttributedQuery = `
	select repo, number, head_sha, head_ref, is_open, checked_at, event_at, linked_repo, pull_repo, merged_at, attribution_rule,
		row_number() over (partition by is_open order by ` + NewestMergeFirst + `, pull_repo) as merge_rank,
		pull_request_head_in_repo(coalesce(nullif(pull_repo, ''), repo), number) as in_repo from (
		select distinct on (lower(repo), number, head_sha, checked_at, event_at, pull_repo)
			repo, number, head_sha, head_ref, is_open, checked_at, event_at, linked_repo, pull_repo, merged_at, attribution_rule
		from (
			select coalesce(h.read_via, h.repo) as repo, h.number, h.head_sha, h.head_ref, h.state = 'open' as is_open,
				h.checked_at, h.event_at, '' as linked_repo,
				case when h.read_via is null then '' else h.repo end as pull_repo, h.merged_at, h.attribution_rule
			from pull_request_heads h
			where h.issue_key = $1 and h.state in ('open', 'merged') and ` + HeadWinsItsSpellings + `
			union all
			select h.repo, h.number, h.head_sha, h.head_ref, h.state = 'open', h.checked_at, h.event_at, l.repo, '',
				h.merged_at, h.attribution_rule
			from linked_pulls l
			` + linkedHeadJoin + `
			where h.state in ('open', 'merged') and ` + HeadWinsItsSpellings + `
				and h.read_via is null
		) arms
		order by lower(repo), number, head_sha, checked_at, event_at, pull_repo, linked_repo desc
	) heads
	order by greatest(checked_at, event_at) desc nulls last, number desc, repo, pull_repo`

const HeadWinsItsSpellings = `not exists (
				select 1 from pull_request_heads other
				where lower(other.repo) = lower(h.repo) and other.number = h.number and other.repo < h.repo)`

var (
	headsAttributedWriterRead   = "with recursive " + linkedPullRequestTerms() + ",\n\t" + storedHeadsRelation + "\n" + headsAttributedQuery
	headsAttributedAnsweredRead = "with recursive " + linkedPullRequestTerms() + ",\n\t" + answeredHeadsRelation(2, "") + "\n" + headsAttributedQuery
)

func (a *Attributor) HeadsAttributedTo(ctx context.Context, q store.Queryer, issueKey string, answers HeadAnswers) ([]AttributedHead, error) {
	var rows pgx.Rows
	var err error
	if answers.empty() {
		rows, err = q.Query(ctx, headsAttributedWriterRead, issueKey)
	} else {
		rows, err = q.Query(ctx, headsAttributedAnsweredRead, append([]any{issueKey}, answers.args()...)...)
	}
	if err != nil {
		return nil, fmt.Errorf("read the pull request heads of %s: %w", issueKey, err)
	}
	defer rows.Close()
	var heads []AttributedHead
	for rows.Next() {
		var head AttributedHead
		if err := rows.Scan(&head.Repo, &head.Number, &head.HeadSHA, &head.HeadRef, &head.Open, &head.CheckedAt, &head.EventAt,
			&head.LinkedRepo, &head.PullRepo, &head.MergedAt, &head.AttributionRule, &head.MergeRank, &head.InRepo); err != nil {
			return nil, fmt.Errorf("read the pull request heads of %s: %w", issueKey, err)
		}
		heads = append(heads, head)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the pull request heads of %s: %w", issueKey, err)
	}
	return heads, nil
}

type NewestHead struct {
	Repo    string
	Number  int
	HeadSHA string
}

func NewestPullRequestHead(ctx context.Context, q store.Queryer, issueKey string, answers HeadAnswers) (NewestHead, bool, error) {
	query, args := newestPullRequestHeadRead.query(answers, issueKey)
	var head NewestHead
	err := q.QueryRow(ctx, query, args...).Scan(&head.Repo, &head.Number, &head.HeadSHA)
	if errors.Is(err, pgx.ErrNoRows) {
		return NewestHead{}, false, nil
	}
	if err != nil {
		return NewestHead{}, false, fmt.Errorf("read the newest pull request head of %s: %w", issueKey, err)
	}
	return head, true, nil
}

var newestPullRequestHeadQuery = `
	select coalesce(read_via, repo), number, head_sha from pull_request_heads
	where issue_key = $1 and state in ('open', 'merged')
	order by state = 'open' desc, ` + NewestMergeFirst + `
	limit 1`

var newestPullRequestHeadRead = newHeadsStatement("", newestPullRequestHeadQuery, 1, "")

func HeadStoredAt(ctx context.Context, q store.Queryer, repoFull, sha, issueKey string, answers HeadAnswers) (stored, unattributed bool, err error) {
	query, args := headStoredAtRead.query(answers, repoFull, sha, issueKey)
	if err = q.QueryRow(ctx, query, args...).Scan(&stored, &unattributed); err != nil {
		return false, false, fmt.Errorf("read the stored pull request heads of %s at %s: %w", repoFull, sha, err)
	}
	return stored, unattributed, nil
}

var headStoredAtQuery = `
	select count(*) > 0,
		coalesce(bool_or(not attribution_complete and issue_key is distinct from $3::text), false)
	from pull_request_heads
	where lower(repo) = lower($1) and head_sha = $2 and state in ('open', 'merged')`

var headStoredAtRead = newHeadsStatement("", headStoredAtQuery, 3, headStoredAtAnswers)

const headStoredAtAnswers = `lower(answer.repo) = lower($1) and answer.head_sha = $2
	or (lower(answer.repo), answer.number) in (` + headsStoredAtCommit + `)`

const headsStoredAtCommit = `select lower(repo), number from public.pull_request_heads where lower(repo) = lower($1) and head_sha = $2`

const PullRequestHeadBatch = 200

func ListStalePullRequestHeads(ctx context.Context, pool *store.Pool, limit int) ([]PullRequestHead, error) {
	heads, err := listStaleHeads(ctx, pool, `
		select repo, number from pull_request_heads
		where read_via is null
		  and ((state = 'open' and checked_at is null)
		    or (state = 'merged' and checked_at is null))
		order by repo, number
		limit $1
	`, limit)
	if err != nil {
		return nil, err
	}
	rejudge := min(RejudgedHeadsPerPass, limit-len(heads))
	if rejudge <= 0 {
		return heads, nil
	}
	rejudged, err := listStaleHeads(ctx, pool, `
		select repo, number from pull_request_heads
		where read_via is null
		  and ((state = 'open' and attribution_rule < $1 and checked_at is not null)
		    or (state = 'merged' and attribution_rule < $1 and checked_at is not null))
		order by state <> 'open', checked_at, repo, number
		limit $2
	`, AttributionRuleVersion, rejudge)
	if err != nil {
		return nil, err
	}
	return append(heads, rejudged...), nil
}

const RejudgedHeadsPerPass = 50

func listStaleHeads(ctx context.Context, pool *store.Pool, query string, args ...any) ([]PullRequestHead, error) {
	rows, err := pool.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list the stale pull request heads: %w", err)
	}
	defer rows.Close()
	var heads []PullRequestHead
	for rows.Next() {
		var head PullRequestHead
		if err := rows.Scan(&head.Repo, &head.Number); err != nil {
			return nil, fmt.Errorf("list the stale pull request heads: %w", err)
		}
		heads = append(heads, head)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list the stale pull request heads: %w", err)
	}
	return heads, nil
}

const stampPullRequestHeadChecked = `
	update pull_request_heads set checked_at = $3, attribution_rule = $4
	where repo = $1 and number = $2`

func MarkPullRequestHeadChecked(ctx context.Context, pool *store.Pool, repoFull string, number int, now time.Time) error {
	_, err := pool.Exec(ctx, stampPullRequestHeadChecked, repoFull, number, now, AttributionRuleVersion)
	if err != nil {
		return fmt.Errorf("stamp the head of %s#%d: %w", repoFull, number, err)
	}
	return nil
}

func stampRefusedWindowHead(ctx context.Context, pool *store.Pool, repoFull string, number int, now time.Time) error {
	_, err := pool.Exec(ctx, `
		with stamped as (`+stampPullRequestHeadChecked+`
			returning number, state, issue_key
		), owed as (
			insert into pull_request_link_reads (repo, number, generation, due_at)
			select lower($1), number, nextval('pull_request_link_read_generations'), clock_timestamp() + $5::interval
			from stamped where state = 'open' and issue_key is null
			on conflict (repo, number) do update set generation = excluded.generation
			returning repo
		)
		select pg_notify($6, '') from owed`,
		repoFull, number, now, AttributionRuleVersion, windowLinkRetryAfter, mergewindow.MergeWindowChannel)
	if err != nil {
		return fmt.Errorf("stamp the unread head of %s#%d: %w", repoFull, number, err)
	}
	return nil
}

var pullRequestLink = regexp.MustCompile(pullRequestURLPattern)

func (a *Attributor) LeaveLinkedHeadsUnread(ctx context.Context, pool *store.Pool, urls []string) error {
	repos, numbers := linkedPulls(urls)
	if len(repos) == 0 {
		return nil
	}
	tx, err := pool.Begin(store.WithoutBeforeCommit(ctx))
	if err != nil {
		return fmt.Errorf("begin leaving the heads of %d linked pull requests unread: %w", len(repos), err)
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	if err := leaveHeadsUnread(ctx, tx, repos, numbers); err != nil {
		return fmt.Errorf("leave the heads of %d linked pull requests unread: %w", len(repos), err)
	}
	return tx.Commit(ctx)
}

func linkedPulls(urls []string) (repos []string, numbers []int64) {
	repos = make([]string, 0, len(urls))
	numbers = make([]int64, 0, len(urls))
	for _, url := range urls {
		part := pullRequestLink.FindStringSubmatch(strings.ToLower(url))
		if part == nil || part[2] == "." || part[2] == ".." {
			continue
		}
		number, _ := strconv.ParseInt(part[3], 10, 64)
		repos = append(repos, part[1]+"/"+part[2])
		numbers = append(numbers, number)
	}
	return repos, numbers
}

func leaveHeadsUnread(ctx context.Context, db refs.Execer, repos []string, numbers []int64) error {
	_, err := db.Exec(ctx, `
		update pull_request_heads h set checked_at = null
		from unnest($1::text[], $2::bigint[]) as linked(repo, number)
		where lower(h.repo) = lower(linked.repo) and h.number = linked.number
			and h.state in ('open', 'merged') and h.checked_at is not null
	`, repos, numbers)
	return err
}

func (a *Attributor) QueueLinkedReads(b *store.WriteBatch, urls []string) {
	if len(a.mergeWindow) == 0 {
		return
	}
	repos, numbers := linkedPulls(urls)
	if len(repos) == 0 {
		return
	}
	b.Queue("owe the merge window the reads of the linked pull requests", linkedReadsOwed,
		repos, numbers, a.mergeWindow, MergeWindowRefreshChannel, mergewindow.MergeWindowChannel)
}

const linkedReadsOwed = `
	with owed as (
		select distinct lower(linked.repo) as repo, linked.number
		from unnest($1::text[], $2::bigint[]) as linked(repo, number)
		left join lateral (
			select h.state from pull_request_heads h
			where lower(h.repo) = lower(linked.repo) and h.number = linked.number
				and ` + linkReadHeadState + `
			order by (h.state = 'open') desc limit 1
		) h on true
		where lower(linked.repo) in (select lower(w) from unnest($3::text[]) w)
			and (h.state is null or h.state = 'open')
	), written as (
		insert into pull_request_link_reads (repo, number, generation, due_at)
		select repo, number, nextval('pull_request_link_read_generations'), clock_timestamp()
		from owed order by repo, number
		on conflict (repo, number) do update set generation = excluded.generation, due_at = excluded.due_at
		returning repo
	)
	select pg_notify($4, notified.repo), pg_notify($5, '') from (select distinct repo from written) notified`

const incompleteWindowAttribution = `
	with owed as (
		insert into pull_request_link_reads (repo, number, generation, due_at)
		values (lower($1), $2, nextval('pull_request_link_read_generations'), clock_timestamp() + $3::interval)
		on conflict (repo, number) do update set generation = excluded.generation
		returning repo
	)
	select pg_notify($4, '') from owed`

func (a *Attributor) oweWindowReads(ctx context.Context, db refs.Execer, repo string, number int, stopOnError bool) (unread, owed error) {
	repos, numbers := []string{repo}, []int64{int64(number)}
	unread = leaveHeadsUnread(ctx, db, repos, numbers)
	if (stopOnError && unread != nil) || len(a.mergeWindow) == 0 {
		return unread, nil
	}
	_, owed = db.Exec(ctx, linkedReadsOwed, repos, numbers, a.mergeWindow, MergeWindowRefreshChannel, mergewindow.MergeWindowChannel)
	return unread, owed
}

func (a *Attributor) leaveUnreadIfOvertaken(ctx context.Context, pool *store.Pool, read *headRead) error {
	again, err := a.headAttribution(ctx, silentLog, pool, read.facts, read.headRepo)
	if read.commitReadRefused && again.commitMessagesCanDecide() {
		again.refuseCommitRead()
	}
	held := err == nil && sameText(again.issueKey, read.head.IssueKey) && again.source == read.head.AttributionSource
	if held && read.readVia != "" {
		var readVia string
		readVia, err = pullRequestReadVia(ctx, pool, read.head.Repo, read.head.Number)
		held = err == nil && readVia == read.readVia
	}
	if held {
		return nil
	}
	unread, owed := a.oweWindowReads(ctx, pool, read.head.Repo, read.head.Number, false)
	return errors.Join(errors.Join(err, unread), owed)
}

var silentLog = slog.New(slog.DiscardHandler)

var mergedPullRequestSubject = regexp.MustCompile(`^Merge pull request #([1-9][0-9]{0,8}) from |\(#([1-9][0-9]{0,8})\)$`)

func pushMergedNumber(subject string) int64 {
	match := mergedPullRequestSubject.FindStringSubmatch(strings.TrimSpace(subject))
	if match == nil {
		return 0
	}
	number, _ := strconv.ParseInt(match[1]+match[2], 10, 64)
	return number
}

func (a *Attributor) LeaveClosedHeadsUnread(ctx context.Context, pool *store.Pool, repository, branch, after, subject string) (int64, error) {
	merged := pushMergedNumber(subject)
	deleted := commitid.Zero(after)
	if merged == 0 && !deleted {
		return 0, nil
	}
	tag, err := pool.Exec(ctx, `
		update pull_request_heads set checked_at = null
		where lower(repo) = lower($1) and state = 'open' and checked_at is not null
		  and ((number = $2 and base_ref = $3) or ($4 and head_ref = $3))
	`, repository, merged, branch, deleted)
	if err != nil {
		return 0, fmt.Errorf("leave the open heads a push to %s of %s names unread: %w", branch, repository, err)
	}
	return tag.RowsAffected(), nil
}

func headInOwnRepository(repoFull, headRepo string) bool {
	return headRepo != "" && strings.EqualFold(headRepo, repoFull)
}

type headAttributionResult struct {
	issueKey             *string
	source               string
	reason               string
	rank                 int
	named                bool
	messages             []string
	ownHead              bool
	complete             bool
	commitReadRefused    bool
	commitReadUnanswered bool
}

func (r *headAttributionResult) commitMessagesCanDecide() bool {
	return r.ownHead && !(r.named && r.rank < rankCommitTrailer)
}

func (r *headAttributionResult) refuseCommitRead() {
	r.issueKey, r.source, r.complete = nil, string(sourceNone), false
	r.commitReadRefused = true
}

func commitReadRefusedForGood(err error) bool {
	var refused *githubapp.StatusError
	var tooLarge *githubapp.ResponseTooLargeError
	switch {
	case RepositoryUnreadable(err), errors.Is(err, githubapp.ErrCommitPageUndecodable), errors.As(err, &tooLarge):
		return true
	case errors.As(err, &refused):
		return !httpoutage.Is(refused.Status)
	}
	return false
}

func (a *Attributor) headAttribution(ctx context.Context, logger *slog.Logger, db store.Queryer, facts attributionFacts, headRepo string) (headAttributionResult, error) {
	attributed := headAttributionResult{
		ownHead:  headInOwnRepository(facts.Repo, headRepo),
		complete: headRepo != "",
	}
	inputs := attributionInputsFrom(facts)
	candidates, err := a.resolveAttributionCandidates(ctx, db, facts.Repo, facts.URL, inputs)
	var picked, passed *attributionCandidate
	held := -1
	if len(candidates) > 0 {
		passed = &candidates[0]
		if held = firstHeldCandidate(candidates); held >= 0 {
			picked = &candidates[held]
		}
	}
	issue, source := attributedTo(facts.Repo, headRepo, picked)
	attributed.issueKey, attributed.source = issue, string(source)
	attributed.reason = attributionReasonOf(facts.Repo, headRepo, picked, passed, func(candidate attributionCandidate) string {
		return candidate.decidingInput(facts.URL, facts.HeadRef, inputs.CitedIssues, &facts)
	})
	if err != nil || len(candidates) == 0 {
		return attributed, err
	}
	attributed.named = true
	attributed.rank = candidates[0].rank
	if !attributed.ownHead {
		logger.Info("dispatch delivery: a pull request whose head is in another repository names an issue",
			"repo", facts.Repo, "head_repo", headRepo, "issue", candidates[0].key, "source", string(candidates[0].source))
		return attributed, nil
	}
	passedOver := candidates
	if held >= 0 {
		passedOver = candidates[:held]
	}
	if len(passedOver) > 0 {
		keys := make([]string, 0, len(passedOver))
		for _, candidate := range passedOver {
			keys = append(keys, candidate.key)
		}
		settled := ""
		if attributed.issueKey != nil {
			settled = *attributed.issueKey
		}
		logger.Info("dispatch delivery: a pull request names an issue of another repository",
			"repo", facts.Repo, "passed_over", strings.Join(keys, " "), "issue", settled, "source", attributed.source)
	}
	return attributed, nil
}

func (a *Attributor) attributeHead(ctx context.Context, waits pageClock, logger *slog.Logger, pool *store.Pool, client *githubapp.Client, token func() (string, error), messages *CommitMessageReads, facts attributionFacts, headRepo, pullRepo string, number int) (headAttributionResult, error) {
	attributed, err := a.headAttribution(ctx, logger, pool, facts, headRepo)
	if err != nil || !attributed.commitMessagesCanDecide() {
		return attributed, err
	}
	owner, repo, err := refs.SplitGitHubRepo(pullRepo)
	if err != nil {
		return headAttributionResult{source: string(sourceNone)}, err
	}
	read, readErr := messages.read(ctx, waits, client, token, owner, repo, number)
	if readErr != nil {
		if limited, ok := githubapp.AsRateLimit(readErr); ok {
			return headAttributionResult{source: string(sourceNone)}, limited
		}
		logger.Debug("dispatch delivery: a pull request head is attributed without its commit messages",
			"repo", pullRepo, "number", number, "error", readErr)
		githubreads.NoteFailuref(ctx, "attribute the head of %s PR #%d without its commit messages: %w", pullRepo, number, readErr)
		attributed.refuseCommitRead()
		attributed.commitReadUnanswered = !commitReadRefusedForGood(readErr)
		return attributed, nil
	}
	facts.CommitMessages = read
	attributed, err = a.headAttribution(ctx, logger, pool, facts, headRepo)
	attributed.messages = read
	return attributed, err
}

func headRow(repoFull, readVia string, payload pullRequestPayload, attributed headAttributionResult, checkedAt *time.Time) PullRequestHead {
	return PullRequestHead{
		Repo: repoFull, Number: payload.Number, HeadSHA: payload.Head.SHA, HeadRef: payload.Head.Ref,
		BaseRef: payload.Base.Ref, State: PullRequestHeadState(payload.State, payload.Merged || payload.MergedAt != nil),
		IssueKey: attributed.issueKey, AttributionSource: attributed.source, AttributionReason: attributed.reason,
		AttributionComplete: attributed.complete, Title: payload.Title, URL: payload.HTMLURL,
		ReadVia: readVia,
		EventAt: payload.UpdatedAt, CheckedAt: checkedAt, MergeCommitSHA: mergeCommitOf(payload),
		MergedAt: payload.MergedAt,
	}
}

func headRepositoryOf(payload pullRequestPayload, repoFull string) string {
	if payload.Head.Repo == nil {
		return ""
	}
	if base := payload.Base.Repo.FullName; base != "" && strings.EqualFold(payload.Head.Repo.FullName, base) {
		return repoFull
	}
	return payload.Head.Repo.FullName
}

func crossRepositoryBase(payload pullRequestPayload, repoFull string) string {
	base := payload.Base.Repo.FullName
	if payload.Head.Repo == nil || base == "" || strings.EqualFold(base, repoFull) || !strings.EqualFold(payload.Head.Repo.FullName, repoFull) {
		return ""
	}
	return base
}

func parentRepositoryOf(payload pullRequestPayload, repoFull, forkParent string) string {
	base := crossRepositoryBase(payload, repoFull)
	if base == "" || !strings.EqualFold(base, forkParent) {
		return ""
	}
	return base
}

func readThroughRowKey(ctx context.Context, client *githubapp.Client, payload pullRequestPayload, repoFull string, forkParent func(context.Context) (string, error)) (key, readVia string, skip bool, err error) {
	base := crossRepositoryBase(payload, repoFull)
	if base == "" {
		return repoFull, "", false, nil
	}
	parentOfFork, err := forkParent(ctx)
	if err != nil {
		if errors.Is(err, githubapp.ErrRepositoryUnreadable) {
			return "", "", true, nil
		}
		_, limited := githubapp.AsRateLimit(err)
		return "", "", !limited, fmt.Errorf("read the parent of %s, which %s#%d may be a pull request of: %w", repoFull, base, payload.Number, err)
	}
	parent := parentRepositoryOf(payload, repoFull, parentOfFork)
	if parent == "" {
		slog.Info("dispatch delivery: a commit's pull request is of a repository neither its own nor its parent",
			"repo", repoFull, "number", payload.Number, "base_repo", base, "parent", parentOfFork)
		return "", "", true, nil
	}
	parentOwner, parentName, splitErr := refs.SplitGitHubRepo(parent)
	if splitErr != nil {
		return repoFull, "", false, nil
	}
	installed, err := installedForEvents(ctx, client, parentOwner, parentName)
	if err != nil {
		if errors.Is(err, githubapp.ErrRepositoryUnreadable) {
			return "", "", true, nil
		}
		_, limited := githubapp.AsRateLimit(err)
		return "", "", !limited, fmt.Errorf("read whether the App is installed on %s, the repository of %s#%d: %w", parent, parent, payload.Number, err)
	}
	if installed {
		return repoFull, "", false, nil
	}
	return parent, repoFull, false, nil
}

func mergeCommitOf(payload pullRequestPayload) string {
	if payload.MergeCommitSHA == nil {
		return ""
	}
	return *payload.MergeCommitSHA
}

func (a *Attributor) attributePayload(ctx context.Context, waits pageClock, pool *store.Pool, client *githubapp.Client, messages *CommitMessageReads, token, heldTo, pullRepo string, payload pullRequestPayload) (headAttributionResult, error) {
	headRepo := heldHeadRepository(payload, heldTo, pullRepo)
	attributed, err := a.attributeHead(ctx, waits, slog.Default(), pool, client, func() (string, error) { return token, nil },
		messages, heldFacts(heldTo, pullRepo, payload), headRepo, pullRepo, payload.Number)
	if err == nil && headRepo == "" {
		attributed.complete = true
	}
	return attributed, err
}

func payloadFacts(repoFull string, payload pullRequestPayload) attributionFacts {
	return attributionFacts{
		Repo: repoFull, URL: payload.HTMLURL, Title: payload.Title, Body: payload.Body,
		HeadRef: payload.Head.Ref,
	}
}

func heldFacts(heldTo, pullRepo string, payload pullRequestPayload) attributionFacts {
	facts := payloadFacts(heldTo, payload)
	if !strings.EqualFold(heldTo, pullRepo) {
		facts.Title, facts.Body = "", ""
	}
	return facts
}

func heldHeadRepository(payload pullRequestPayload, heldTo, pullRepo string) string {
	if payload.Head.Repo != nil && !strings.EqualFold(heldTo, pullRepo) {
		return heldTo
	}
	return headRepositoryOf(payload, heldTo)
}

func (a *Attributor) RefreshPullRequestHead(
	ctx context.Context, pool *store.Pool, client *githubapp.Client, broker *events.Broker, messages *CommitMessageReads,
	repoFull string, number int, now time.Time,
) error {
	_, err := a.freshPullRequestHead(ctx, a.waits, pool, client, broker, messages, repoFull, number, now, false)
	return err
}

type FreshHead struct {
	PullRequestHead
	HeadRepository       string
	Locked               bool
	BaseArchived         bool
	CommitReadUnanswered bool
}

func (h FreshHead) FromFork() bool { return !headInOwnRepository(h.Repo, h.HeadRepository) }

func (a *Attributor) FreshPullRequestHead(
	ctx context.Context, pool *store.Pool, client *githubapp.Client, broker *events.Broker,
	repoFull string, number int, now time.Time,
) (FreshHead, bool, error) {
	read, err := a.freshPullRequestHead(ctx, a.waits, pool, client, broker, nil, repoFull, number, now, false)
	return read.head, read.answered, err
}

func (a *Attributor) servesWindow(repo string) bool {
	return slices.ContainsFunc(a.mergeWindow, func(configured string) bool { return strings.EqualFold(configured, repo) })
}

func (a *Attributor) refreshPullRequestHead(
	ctx context.Context, waits pageClock, pool *store.Pool, client *githubapp.Client, broker *events.Broker,
	repoFull string, number int, now time.Time, owedRead bool,
) (attributed bool, err error) {
	read, err := a.freshPullRequestHead(ctx, waits, pool, client, broker, nil, repoFull, number, now, owedRead)
	return read.answered && read.head.AttributionComplete, err
}

type headRefresh struct {
	head     FreshHead
	answered bool
	refusal  error
}

func (a *Attributor) freshPullRequestHead(
	ctx context.Context, waits pageClock, pool *store.Pool, client *githubapp.Client, broker *events.Broker,
	messages *CommitMessageReads, repoFull string, number int, now time.Time, owedRead bool,
) (headRefresh, error) {
	read, stamp, err := a.readPullRequestHead(ctx, waits, pool, client, messages, repoFull, number, now)
	if stamp {
		if !owedRead && a.servesWindow(repoFull) {
			return headRefresh{refusal: read.refusal}, errors.Join(err, stampRefusedWindowHead(ctx, pool, repoFull, number, now))
		}
		return headRefresh{refusal: read.refusal}, errors.Join(err, MarkPullRequestHeadChecked(ctx, pool, repoFull, number, now))
	}
	if err != nil {
		return headRefresh{}, err
	}
	head := &read.head
	head.windowAttributionPending = !owedRead && head.State == "open" && !head.AttributionComplete &&
		a.servesWindow(head.Repo)
	if err := UpsertPullRequestHead(ctx, pool, broker, *head); err != nil {
		return headRefresh{}, err
	}
	if err := a.leaveUnreadIfOvertaken(ctx, pool, &read); err != nil {
		return headRefresh{}, err
	}
	return headRefresh{
		head: FreshHead{
			PullRequestHead:      *head,
			HeadRepository:       read.headRepo,
			Locked:               read.locked,
			BaseArchived:         read.baseArchived,
			CommitReadUnanswered: read.commitReadUnanswered,
		},
		answered: true,
	}, nil
}

type headRead struct {
	head                 PullRequestHead
	refusal              error
	facts                attributionFacts
	headRepo             string
	readVia              string
	commitReadRefused    bool
	commitReadUnanswered bool
	locked               bool
	baseArchived         bool
}

func (a *Attributor) readPullRequestHead(
	ctx context.Context, waits pageClock, pool *store.Pool, client *githubapp.Client,
	messages *CommitMessageReads, repoFull string, number int, now time.Time,
) (headRead, bool, error) {
	owner, repo, err := refs.SplitGitHubRepo(repoFull)
	if err != nil {
		return headRead{}, true, err
	}
	readVia, err := pullRequestReadVia(ctx, pool, repoFull, number)
	if err != nil {
		return headRead{}, false, err
	}
	heldTo, tokenOwner, tokenRepo := repoFull, owner, repo
	if readVia != "" {
		heldTo = readVia
		if tokenOwner, tokenRepo, err = refs.SplitGitHubRepo(readVia); err != nil {
			return headRead{}, true, err
		}
	}
	token, err := client.RepositoryToken(ctx, tokenOwner, tokenRepo)
	if err != nil {
		if RepositoryUnreadable(err) {
			return headRead{refusal: err}, true, nil
		}
		return headRead{}, false, fmt.Errorf("mint installation token for %s PR #%d: %w", repoFull, number, err)
	}
	payload, err := fetchPullRequestPayload(ctx, waits, client, token, owner, repo, number)
	if err != nil {
		if errors.Is(err, ErrPullRequestNotFound) || RepositoryUnreadable(err) {
			return headRead{refusal: err}, true, nil
		}
		return headRead{}, false, err
	}
	attributed, err := a.attributePayload(ctx, waits, pool, client, messages, token, heldTo, repoFull, payload)
	if err != nil {
		return headRead{}, false, err
	}
	checkedAt := &now
	if attributed.commitReadUnanswered && readVia == "" {
		checkedAt = nil
	}
	facts := heldFacts(heldTo, repoFull, payload)
	facts.CommitMessages = attributed.messages
	head := headRow(repoFull, "", payload, attributed, checkedAt)
	if head.State == "open" && a.readsMergeBotClaims(repoFull) {
		head.windowClaimKey, head.windowClaimRead = dispatchClaimKey(payload.Body), true
		head.windowClaimInRepo = headInOwnRepository(repoFull, headRepositoryOf(payload, repoFull))
	}
	return headRead{
		head:                 head,
		facts:                facts,
		headRepo:             heldHeadRepository(payload, heldTo, repoFull),
		readVia:              readVia,
		locked:               payload.Locked,
		baseArchived:         payload.Base.Repo.Archived,
		commitReadRefused:    attributed.commitReadRefused,
		commitReadUnanswered: attributed.commitReadUnanswered,
	}, false, nil
}

func (a *Attributor) ReadPullRequestHead(
	ctx context.Context, pool *store.Pool, client *githubapp.Client, messages *CommitMessageReads,
	repoFull string, number int, now time.Time, answers HeadAnswers,
) (CommitPulls, error) {
	read, stamp, err := a.readPullRequestHead(ctx, a.waits, pool, client, messages, repoFull, number, now)
	if !stamp {
		if err != nil {
			return CommitPulls{}, err
		}
		return CommitPulls{Heads: []PullRequestHead{read.head}}, nil
	}
	head, found, readErr := headForRefresh(ctx, pool, repoFull, number, answers)
	if readErr != nil || !found {
		return CommitPulls{}, errors.Join(err, readErr)
	}
	head.CheckedAt = &now
	return CommitPulls{Heads: []PullRequestHead{head}, stamped: true}, err
}

func RepositoryUnreadable(err error) bool {
	return errors.Is(err, githubapp.ErrNoInstallation) || errors.Is(err, githubapp.ErrRepositoryUnreadable)
}

func (a *Attributor) ReadThroughCommitPulls(
	ctx context.Context, pool *store.Pool, client *githubapp.Client, broker *events.Broker,
	repoFull, sha string, now time.Time,
) (written int, atHead bool, err error) {
	pulls, readErr := a.ReadCommitPulls(ctx, pool, client, nil, repoFull, sha, now)
	written, err = StoreCommitPulls(ctx, pool, broker, pulls)
	if err == nil {
		err = readErr
	}
	return written, pulls.AtHead, err
}

type CommitPulls struct {
	Heads     []PullRequestHead
	AtHead    bool
	OtherBase bool
	stamped   bool
}

func (a *Attributor) ReadCommitPulls(
	ctx context.Context, pool *store.Pool, client *githubapp.Client, messages *CommitMessageReads, repoFull, sha string, now time.Time,
) (CommitPulls, error) {
	owner, repo, token, err := repositoryRead(ctx, client, repoFull)
	if err != nil {
		return CommitPulls{}, err
	}
	payloads, err := fetchCommitPullPayloads(ctx, a.waits, client, owner, repo, sha)
	if err != nil {
		return CommitPulls{}, err
	}
	var pulls CommitPulls
	var parentLookupErr error
	var parentOfRepo string
	parentRead := false
	forkParent := func(ctx context.Context) (string, error) {
		if !parentRead {
			parent, err := fetchRepositoryParent(ctx, a.waits, client, token, owner, repo)
			if err != nil {
				return "", err
			}
			parentOfRepo, parentRead = parent, true
		}
		return parentOfRepo, nil
	}
	for _, payload := range payloads {
		if base := payload.Base.Repo.FullName; base == "" || !strings.EqualFold(base, repoFull) {
			pulls.OtherBase = true
		}
		key, readVia, skip, err := readThroughRowKey(ctx, client, payload, repoFull, forkParent)
		if err != nil {
			if !skip {
				return pulls, err
			}
			if parentLookupErr == nil {
				parentLookupErr = err
			}
		}
		if skip {
			continue
		}
		if payload.Head.SHA == sha {
			pulls.AtHead = true
		}
		attributed, err := a.attributePayload(ctx, a.waits, pool, client, messages, token, repoFull, key, payload)
		if err != nil {
			return pulls, err
		}
		head := headRow(key, readVia, payload, attributed, nil)
		if attributed.complete {
			facts := heldFacts(repoFull, key, payload)
			facts.CommitMessages = attributed.messages
			head.CheckedAt = &now
			head.attributionCheck = &headAttributionCheck{attributor: a, facts: facts, headRepo: heldHeadRepository(payload, repoFull, key)}
		}
		pulls.Heads = append(pulls.Heads, head)
	}
	return pulls, parentLookupErr
}

func StoreCommitPulls(ctx context.Context, pool *store.Pool, broker *events.Broker, pulls CommitPulls) (int, error) {
	written := 0
	for _, head := range pulls.Heads {
		if err := UpsertPullRequestHead(ctx, pool, broker, head); err != nil {
			return written, err
		}
		written++
	}
	return written, nil
}

func mergeLearnedOnBranch(answers HeadAnswers, repoFull, branch, sha string) bool {
	for _, head := range answers.merges {
		if strings.EqualFold(head.Repo, repoFull) && head.BaseRef == branch && head.MergeCommitSHA == sha {
			return true
		}
	}
	return false
}

func (in *Intake) recordPullRequestHead(ctx context.Context, payload map[string]string, number int) ([]string, error) {
	repoFull := payload["repo"]
	owner, repo, err := refs.SplitGitHubRepo(repoFull)
	if err != nil {
		return nil, err
	}
	if written, err := effectClaimed(ctx, in.pool, effectPullRequestHead); err != nil {
		return nil, markHeadNotStored(fmt.Errorf("read whether the delivery wrote the head of %s#%d: %w", repoFull, number, err))
	} else if written {
		return nil, nil
	}
	facts := attributionFacts{
		Repo: repoFull, URL: payload["url"], Title: payload["title"], Body: payload["body"],
		HeadRef: payload["head_ref"],
	}
	headRepo := payload["head_repo"]
	attributed := headAttributionResult{source: string(sourceNone)}
	if payload["body_truncated"] == "true" {
		attributed.complete = headRepo != "" && !headInOwnRepository(repoFull, headRepo)
	} else {
		attributed, err = in.attributor.attributeHead(ctx, in.clock, in.tuning.log, in.pool, in.github,
			func() (string, error) { return in.github.RepositoryToken(ctx, owner, repo) },
			in.headCommits.commitReads(repoFull, number, payload), facts, headRepo, facts.Repo, number)
		if limited, ok := githubapp.AsRateLimit(err); ok {
			in.tuning.log.Warn("dispatch delivery: a pull request head is written without its commit messages: rate limit",
				"repo", repoFull, "number", number, "error", limited)
			attributed, err = headAttributionResult{source: string(sourceNone)}, nil
		}
		if err != nil {
			return nil, markHeadNotStored(err)
		}
		if attributed.messages != nil && payload["head_sha"] != "" {
			in.headCommits.keep(repoFull, number, payload["head_sha"], payload["base_ref"], attributed.messages)
		}
	}
	state, stated := envelopeHeadState(payload)
	var checkedAt *time.Time
	if attributed.complete && stated {
		now := time.Now()
		checkedAt = &now
	}
	var check *headAttributionCheck
	if attributed.complete {
		facts.CommitMessages = attributed.messages
		check = &headAttributionCheck{attributor: in.attributor, facts: facts, headRepo: headRepo}
	}
	before, reopened := envelopeHeadMove(payload)
	var claim string
	claimRead := state == "open" && payload["body_truncated"] != "true" && headRepo != "" && in.attributor.readsMergeBotClaims(repoFull)
	if claimRead {
		claim = dispatchClaimKey(facts.Body)
	}
	return attributed.messages, UpsertPullRequestHead(ctx, in.pool, in.events, PullRequestHead{
		Repo: repoFull, Number: number, HeadSHA: payload["head_sha"], HeadRef: payload["head_ref"],
		BaseRef: payload["base_ref"], State: state,
		IssueKey: attributed.issueKey, AttributionSource: attributed.source, AttributionReason: attributed.reason,
		AttributionComplete: attributed.complete, Title: payload["title"], URL: payload["url"],
		EventAt: envelopeTime(payload["updated_at"]), CheckedAt: checkedAt,
		MergeCommitSHA: payload["merge_commit_sha"], MergedAt: envelopeTime(payload["merged_at"]),
		FromEvent: true, Before: before, Reopened: reopened, attributionCheck: check,
		windowClaimKey: claim, windowClaimRead: claimRead, windowClaimInRepo: headInOwnRepository(repoFull, headRepo),
	})
}

func envelopeTime(value string) *time.Time {
	if value == "" {
		return nil
	}
	at, err := time.Parse(time.RFC3339, value)
	if err != nil {
		return nil
	}
	return &at
}
