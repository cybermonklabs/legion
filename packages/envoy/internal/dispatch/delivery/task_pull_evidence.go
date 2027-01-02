package delivery

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// ReadOriginalTaskPull reads an explicitly named pull through the installation for its own repository.
func (a *Attributor) ReadOriginalTaskPull(ctx context.Context, pool *store.Pool, client *githubapp.Client, repository string, number int, now time.Time) (PullRequestHead, error) {
	owner, repo, err := refs.SplitGitHubRepo(repository)
	if err != nil {
		return PullRequestHead{}, err
	}
	token, err := client.RepositoryToken(ctx, owner, repo)
	if err != nil {
		return PullRequestHead{}, err
	}
	payload, err := fetchPullRequestPayload(ctx, a.waits, client, token, owner, repo, number)
	if err != nil {
		return PullRequestHead{}, err
	}
	if payload.Number != number || !strings.EqualFold(payload.Base.Repo.FullName, repository) ||
		payload.UpdatedAt == nil || payload.Head.Ref == "" || !commitid.Valid(payload.Head.SHA) ||
		payload.User.Login == "" || payload.Base.Ref == "" || (payload.State != "open" && payload.State != "closed") {
		return PullRequestHead{}, fmt.Errorf("GitHub did not return exact pull request evidence for %s#%d", repository, number)
	}
	headRepo := headRepositoryOf(payload, repository)
	facts := payloadFacts(repository, payload)
	attributed, err := a.attributeHead(ctx, a.waits, slog.Default(), pool, client,
		func(context.Context) (string, error) { return token, nil }, nil,
		headCommitRead{at: payloadCommitHead(payload)}, facts, headRepo, repository, number)
	if err != nil {
		return PullRequestHead{}, err
	}
	head := headRow(repository, "", payload, attributed, &now)
	if attributed.commitReadUnanswered {
		head.CheckedAt = nil
	}
	if attributed.complete {
		facts.CommitMessages, facts.commits = attributed.messages, attributed.commits
		head.attributionCheck = &headAttributionCheck{attributor: a, facts: facts, headRepo: headRepo}
	}
	return head, nil
}

// TaskPullAttributedTo resolves the issue using the named pull's captured inputs and the caller's transaction.
func TaskPullAttributedTo(ctx context.Context, tx pgx.Tx, head PullRequestHead, issue string) (bool, error) {
	check := head.attributionCheck
	if check == nil {
		return false, nil
	}
	attributed, err := check.attributor.headAttribution(ctx, silentLog, tx, check.facts, check.headRepo)
	if err != nil {
		return false, err
	}
	if attributed.commitMessagesCanDecide() && check.facts.CommitMessages == nil && check.facts.commits == nil {
		return false, nil
	}
	return attributed.complete && !attributed.keptForID && attributed.issueKey != nil && *attributed.issueKey == issue, nil
}

// LockTaskPullItemSources takes the locks on the keys and the addresses by which the save of a plan settles storing, the pull
// requests that it stores as GitHub answered, before its first write of one of them. Two pull requests can share a commit, so
// it first ends the holds of their commits, as every write of a head does before these locks. A pull request that it only
// binds leaves a mark, which takes none.
func LockTaskPullItemSources(ctx context.Context, tx pgx.Tx, storing []PullRequestHead) error {
	repos, numbers, sources := make([]string, len(storing)), make([]int, len(storing)), make([]itemSources, len(storing))
	for index, head := range storing {
		repos[index], numbers[index], sources[index] = head.Repo, head.Number, head.itemSources()
	}
	byCommit := slices.SortedFunc(slices.Values(storing), func(a, b PullRequestHead) int {
		return cmp.Or(strings.Compare(strings.ToLower(a.Repo), strings.ToLower(b.Repo)), strings.Compare(a.HeadSHA, b.HeadSHA))
	})
	return store.AsOwner(ctx, tx, store.OwnerStoresPullRequestHeads, func(tx pgx.Tx) error {
		for _, head := range byCommit {
			if err := endCommitPullReads(ctx, tx, head.Repo, head.HeadSHA); err != nil {
				return err
			}
		}
		return lockUnfoundItemSources(ctx, tx, repos, numbers, sources...)
	})
}

// RecordObservedTaskPullHead stores provider facts within the plan selection transaction. Where they
// show another pull request than the one that the row credits to an issue, the row loses that issue
// and broker appends the loss, so the transaction holds the owner of the row's issue. The caller
// publishes the returned events after its commit.
func RecordObservedTaskPullHead(ctx context.Context, tx pgx.Tx, broker *events.Broker, head PullRequestHead) ([]model.Event, error) {
	head.IssueKey = nil
	head.AttributionSource = string(sourceNone)
	head.AttributionReason = ""
	head.AttributionComplete = false
	head.CheckedAt = nil
	head.attributionCheck = nil
	var written headWritten
	if err := store.AsOwner(ctx, tx, store.OwnerStoresPullRequestHeads, func(tx pgx.Tx) (err error) {
		written, err = upsertPullRequestHeadInTx(ctx, tx, broker, head)
		return err
	}); err != nil {
		return nil, err
	}
	// The import names this pull request and reads it by its number, so a result's commit read no
	// longer holds back its identity.
	if _, err := tx.Exec(ctx, endCommitReadMark, head.Repo, head.Number); err != nil {
		return nil, fmt.Errorf("end the commit read mark of %s#%d: %w", head.Repo, head.Number, err)
	}
	return written.moved, nil
}

// ReadOpeningGitHubKind distinguishes a GitHub issue from a pull at a native import's repository and number.
func (a *Attributor) ReadOpeningGitHubKind(ctx context.Context, client *githubapp.Client, repository string, number int) (string, error) {
	owner, repo, err := refs.SplitGitHubRepo(repository)
	if err != nil {
		return "", err
	}
	token, err := client.RepositoryToken(ctx, owner, repo)
	if err != nil {
		return "", err
	}
	path := fmt.Sprintf("/repos/%s/%s/issues/%d", url.PathEscape(owner), url.PathEscape(repo), number)
	body, status, header, err := readGitHubPage(ctx, a.waits, client, token, path)
	if err != nil {
		return "", err
	}
	if err := githubapp.CheckRepositoryResponse(status, header, body, repository, path); err != nil {
		return "", err
	}
	var issue struct {
		Number        int       `json:"number"`
		RepositoryURL string    `json:"repository_url"`
		PullRequest   *struct{} `json:"pull_request"`
	}
	if err := json.Unmarshal(body, &issue); err != nil {
		return "", err
	}
	repositoryURL, err := url.Parse(issue.RepositoryURL)
	if err != nil || issue.Number != number || !strings.EqualFold(repositoryURL.Path, "/repos/"+repository) {
		return "", fmt.Errorf("GitHub did not return the opening reference %s#%d", repository, number)
	}
	if issue.PullRequest != nil {
		return "pull_request", nil
	}
	return "issue", nil
}

const taskPullAttributionReason = "the selected plan binds this pull request to its original task"

// IssuesMergedThrough answers the issues whose pull requests merged through one of pulls, by the stored
// heads and by the state that pulls carry. A plan that binds such a pull request tells each issue that
// waits for one of these, so it asks for them before its locks. It leaves out a pull request that a
// task has already, since that one is not bound again.
func IssuesMergedThrough(ctx context.Context, q store.Queryer, pulls []PullRequestHead) ([]string, error) {
	repos, numbers := make([]string, len(pulls)), make([]int, len(pulls))
	heads, bases, states := make([]string, len(pulls)), make([]string, len(pulls)), make([]string, len(pulls))
	for index, pull := range pulls {
		repos[index], numbers[index] = pull.Repo, pull.Number
		heads[index], bases[index], states[index] = pull.HeadSHA, pull.BaseRef, pull.State
	}
	rows, err := q.Query(ctx, `
		with recursive named as (
			select given.repo, given.number, given.head_sha, given.base_ref, given.state
			from unnest($1::text[], $2::int[], $3::text[], $4::text[], $5::text[]) as given(repo, number, head_sha, base_ref, state)
			where not exists (select from workflow_task_pull_requests bound
				where bound.repo = given.repo and bound.number = given.number)
		), merged as (
			select 0 as depth, repo, number, head_sha, base_ref, null::text as issue_key from named where state = 'merged'
			union
			select 0, h.repo, h.number, h.head_sha, h.base_ref, null::text
			from named join pull_request_heads h on lower(h.repo) = lower(named.repo) and h.number = named.number
			where h.state = 'merged'
			union
			select landed.depth + 1, h.repo, h.number, h.head_sha, h.base_ref, h.issue_key
			from merged landed join pull_request_heads h on lower(h.repo) = lower(landed.repo) and h.number <> landed.number
				and h.base_ref = landed.base_ref and h.merge_commit_sha = landed.head_sha
			where landed.depth < 8 and h.state = 'merged' and h.merge_commit_sha <> ''
		)
		select distinct issue_key from merged where issue_key is not null order by issue_key`,
		repos, numbers, heads, bases, states)
	if err != nil {
		return nil, fmt.Errorf("read the issues whose pull requests merged through the named ones: %w", err)
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// ErrIssueNotLocked says that a write would tell an issue whose lock its transaction did not take in time.
var ErrIssueNotLocked = errors.New("the write would tell an issue that its transaction has not locked")

// RecordTaskPullAttribution records the binding's source while the selecting transaction holds the pull and issue locks.
// It preserves the head's checked read and captured read inputs. The caller publishes the returned events after its commit.
// locked are the issues whose locks the transaction took: an event for another one ends the write with ErrIssueNotLocked.
func RecordTaskPullAttribution(ctx context.Context, tx pgx.Tx, broker *events.Broker, repo string, number int, issue string, locked []string) (appended []model.Event, err error) {
	owners := make([]store.Owner, len(locked))
	for index, key := range locked {
		owners[index] = store.IssueOwner(key)
	}
	err = store.AsOwner(ctx, tx, store.OwnerStoresPullRequestHeads, func(tx pgx.Tx) (err error) {
		appended, err = recordTaskPullAttribution(ctx, tx, broker, repo, number, issue, owners)
		return err
	})
	var changed *finalizationOwnersChanged
	if errors.As(err, &changed) {
		return nil, ErrIssueNotLocked
	}
	return appended, err
}

func recordTaskPullAttribution(ctx context.Context, tx pgx.Tx, broker *events.Broker, repo string, number int, issue string, held []store.Owner) ([]model.Event, error) {
	left, found, _, err := headIssueBefore(ctx, tx, repo, number)
	if err != nil {
		return nil, err
	}
	if !found || left != nil && *left != issue {
		return nil, fmt.Errorf("the head of %s#%d cannot be attributed to %s", repo, number, issue)
	}
	head := PullRequestHead{Repo: repo, Number: number, IssueKey: &issue,
		AttributionSource: string(sourceTaskBinding), AttributionReason: taskPullAttributionReason, AttributionComplete: true}
	if err := tx.QueryRow(ctx, `
		update pull_request_heads set issue_key = $3, attribution_source = $4, attribution_complete = true
		where repo = $1 and number = $2 returning url, state`,
		repo, number, issue, head.AttributionSource).Scan(&head.URL, &head.State); err != nil {
		return nil, err
	}
	appended, err := writeHeadAttributionAndLinkRead(ctx, tx, broker, head, left, false, broker != nil && left == nil, held)
	if err != nil {
		return nil, err
	}
	_, err = tx.Exec(ctx, followHeadIssue, repo, number, issue)
	return appended, err
}

const legacyTaskPullRepositoryObservation = `
	((lower(h.verified_head_repository) = lower(h.repo)
	  and h.verified_repository_head_sha = h.head_sha and h.verified_repository_event_at = h.event_at
	  and h.verified_repository_pull_repository_id is null and h.verified_repository_pull_request_id is null)
	 or exists (
		select from merge_bot_pull_request_claims old
		where old.repo = h.repo and old.number = h.number and old.head_sha = h.head_sha
		  and old.updated_at = h.event_at and old.head_in_repo
		  and old.verified_pull_repository_id is null and old.verified_pull_request_id is null))`

const currentImportedTaskPullPlacements = `
	select a.task_key, l.placement
	from workflow_task_imports i
	join workflow_task_attempts a on a.issue_key = i.issue_key and a.plan_id = i.plan_id::text
	join workflow_task_slots s on s.issue_key = a.issue_key and s.task_key = a.task_key and s.attempt = a.id
	cross join lateral (
		select launch, session, agent_key, placement, retired
		from workflow_run_launches where issue_key = a.issue_key and run_id = a.id and kind = 'task'
		order by launch desc limit 1
	) l
	where i.issue_key = h.issue_key and a.task->>'role' = 'implementer'
	  and not l.retired and l.session <> '' and l.agent_key <> ''
	  and l.placement->>'pull_request' = h.number::text
	  and i.contents->'attempts' @> jsonb_build_array(jsonb_build_object(
		'id', a.id::text, 'launches', jsonb_build_array(jsonb_build_object(
			'number', l.launch, 'session', l.session, 'agent_key', l.agent_key, 'placement', l.placement))))`

const taskPullBindingMatchesImport = `(b.repo = lower(l.placement->>'repository')
	or (b.task_key = l.task_key and b.original_repository_id::text = nullif(l.placement->>'repository_id', '0')))`

// Both recovery paths use the same binding decision for the candidate head. A
// disputed binding cannot supply identifiers to a second current placement.
const legacyTaskPullsNeedingRepositoryProof = `
	from pull_request_heads h` + store.PullRequestRepositoryProofJoins + `
	where (h.state = 'open' or (h.state = 'merged' and h.base_ref <> '' and h.merge_commit_sha <> ''))
	  and h.read_via is null and h.checked_at is not null and h.event_at is not null
	  and h.attribution_complete and h.pull_repository_id > 0 and h.pull_request_id > 0
	  and exists (
		with raw_bindings as (
			select b.repo, b.task_key, b.original_repository_id, b.original_pull_request_id
			from workflow_task_pull_requests b where b.number = h.number and b.issue_key = h.issue_key
		), placements as (
			select l.task_key, l.placement,
			       (coalesce(l.placement->>'repository_id', '0') not in ('0', h.pull_repository_id::text)
				or coalesce(l.placement->>'pull_id', '0') not in ('0', h.pull_request_id::text)
				or exists (
					select from raw_bindings b where ` + taskPullBindingMatchesImport + `
					  and (b.original_repository_id <> h.pull_repository_id
					    or b.original_pull_request_id <> h.pull_request_id))) as conflicting
			from (` + currentImportedTaskPullPlacements + `) l
		), bindings as (
			select b.*,
			       (exists (
					select from placements l where l.conflicting and ` + taskPullBindingMatchesImport + `
				) or exists (
					select from events e cross join lateral (values (e.payload->'opening_github_reference')) subject(ref)
					where e.issue_key = h.issue_key and e.type in ('issue.created', 'issue.updated')
					  and lower(ref->>'repository') = b.repo and ref->>'number' = h.number::text and ref->>'kind' = 'pull_request'
					  and (coalesce(ref->>'repository_id', '0') not in ('0', h.pull_repository_id::text)
					    or coalesce(ref->>'pull_id', '0') not in ('0', h.pull_request_id::text))
				)) as disputed
			from raw_bindings b
		)
		select 1 where exists (
			select from bindings
			where not disputed and original_repository_id = h.pull_repository_id and original_pull_request_id = h.pull_request_id
		) or (h.state = 'merged' and exists (
		select from placements l
		left join lateral (
			select min(b.original_repository_id) filter (where not b.disputed) as repository_id,
			       min(b.original_pull_request_id) filter (where not b.disputed) as pull_id,
			       bool_or(b.disputed and (b.original_repository_id is not null or b.original_pull_request_id is not null)) as disputed
			from bindings b where ` + taskPullBindingMatchesImport + `
		) binding on true
		left join lateral (
			select ref->>'repository_id' as repository_id, ref->>'pull_id' as pull_id
			from events e cross join lateral (values (e.payload->'opening_github_reference')) subject(ref)
			where e.issue_key = h.issue_key and e.type in ('issue.created', 'issue.updated')
			  and lower(ref->>'repository') = lower(l.placement->>'repository')
			  and ref->>'number' = h.number::text and ref->>'kind' = 'pull_request'
			  and (ref ? 'repository_id' or ref ? 'pull_id')
			order by (e.type = 'issue.created') desc, (ref ? 'pull_id') desc, e.seq limit 1
		) opening on true
		where ((coalesce(nullif(l.placement->>'repository_id', '0'), binding.repository_id::text, opening.repository_id) is not null
		    and coalesce(nullif(l.placement->>'pull_id', '0'), binding.pull_id::text, opening.pull_id) is not null)
		    or (binding.disputed is not true and lower(l.placement->>'repository') = lower(h.repo)
		        and ` + legacyTaskPullRepositoryObservation + `))
		  and l.placement->>'place_key' = h.head_ref
		  and not l.conflicting
		  and coalesce(opening.repository_id, '0') in ('0', h.pull_repository_id::text)
		  and coalesce(opening.pull_id, '0') in ('0', h.pull_request_id::text)))
	  )
	  and h.repo = (
		select p.repo from pull_request_heads p
		where p.number = h.number and p.issue_key = h.issue_key and p.state in ('open', 'merged')
		  and p.pull_repository_id = h.pull_repository_id and p.pull_request_id = h.pull_request_id
		  and p.attribution_complete
		order by ` + store.BoundPullObservationOrder + ` limit 1)
	  and (` + store.PullRequestRepositoryProof + `) is null`

const legacyTaskPullRepositorySubject = `
	select h.issue_key, h.state, h.head_sha, h.head_ref, h.base_ref, h.merge_commit_sha, h.event_at, h.checked_at,
	       h.facts_at, h.unread_marks, h.task_repository_refresh_after
	` + legacyTaskPullsNeedingRepositoryProof + `
	  and h.repo = $1 and h.number = $2 and h.pull_repository_id = $3 and h.pull_request_id = $4
	  and h.attribution_rule >= $5
	  and (h.task_repository_refresh_after is null or h.task_repository_refresh_after <= $6)`

func (r *Reconcile) refreshBoundPullRepository(ctx context.Context, row PullRequestHead, now time.Time) error {
	repositoryID, pullID := row.PullRepositoryID, row.PullRequestID
	var issue, state, head, branch, base, merge string
	var eventAt, checkedAt time.Time
	var factsAt, previousOffer *time.Time
	var unreadMarks int64
	err := r.pool.QueryRow(ctx, legacyTaskPullRepositorySubject, row.Repo, row.Number, repositoryID, pullID, AttributionRuleVersion, now).
		Scan(&issue, &state, &head, &branch, &base, &merge, &eventAt, &checkedAt, &factsAt, &unreadMarks, &previousOffer)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	owner, repo, readErr := refs.SplitGitHubRepo(row.Repo)
	invalidRepository := readErr != nil
	var pull pullRequestPayload
	if readErr == nil {
		var token string
		token, readErr = r.github.RepositoryToken(ctx, owner, repo)
		if readErr == nil {
			pull, readErr = fetchPullRequestPayload(ctx, r.clock, r.github, token, owner, repo, row.Number)
		}
	}
	matched := readErr == nil && pull.Number == row.Number && pull.ID == pullID &&
		pull.Base.Repo.ID == repositoryID && pull.Base.Repo.FullName != "" &&
		pull.Head.SHA == head && pull.Base.Ref == base &&
		(state == "open" && pull.State == "open" && !pull.Merged && pull.Head.Ref == branch ||
			state == "merged" && pull.State == "closed" && pull.Merged && pull.MergeCommitSHA != nil && *pull.MergeCommitSHA == merge) &&
		pull.UpdatedAt != nil && !pull.UpdatedAt.Before(eventAt)
	var repositoryObservation *string
	var size pullSizeObservation
	if matched {
		size = pull.sizeObservation()
		headRepo := pull.Head.Repo
		switch {
		case pull.headRepositoryDeleted:
			repositoryObservation = new("")
		case headRepo != nil && headRepo.ID > 0 && headRepo.FullName != "":
			sameID := headRepo.ID == repositoryID
			sameName := strings.EqualFold(headRepo.FullName, pull.Base.Repo.FullName)
			if sameID && sameName {
				repositoryObservation = &row.Repo
			}
			if !sameID && !sameName {
				repositoryObservation = &headRepo.FullName
				if strings.EqualFold(headRepo.FullName, row.Repo) {
					repositoryObservation = new("")
				}
			}
		}
	}
	replaced := readErr == nil && pull.Number == row.Number && pull.Base.Repo.ID > 0 && pull.ID > 0 &&
		(pull.Base.Repo.ID != repositoryID || pull.ID != pullID)
	refused := invalidRepository || replaced
	writeErr := duty.WriteFenced(store.AsideFromRequest(ctx), r.pool, pgx.TxOptions{}, func(tx pgx.Tx) error {
		if err := LockRepositoryHeadWrites(ctx, tx, []string{row.Repo}); err != nil {
			return err
		}
		if err := lockHeadLinkReadOf(ctx, tx, row.Repo, row.Number); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `
			update pull_request_heads as stored set
				verified_head_repository = coalesce($14::text, stored.verified_head_repository),
				verified_repository_head_sha = case when $14 is not null then $8 else stored.verified_repository_head_sha end,
				verified_repository_event_at = case when $14 is not null then $11 else stored.verified_repository_event_at end,
				verified_repository_pull_repository_id = case when $14 is not null then $3 else stored.verified_repository_pull_repository_id end,
				verified_repository_pull_request_id = case when $14 is not null then $4 else stored.verified_repository_pull_request_id end,
				task_repository_refresh_after = case when $14 is not null then null when $15 then 'infinity'::timestamptz else $16 end,
				pull_created_at = coalesce(stored.pull_created_at, $23),
				(file_counts, file_counts_head_sha, file_counts_base_ref, file_counts_read_at) = (
					select observed.counts, observed.head, observed.base, observed.read_at
					from (values
						($21::bigint[], $8::text, $9::text, $22::timestamptz, true),
						(stored.file_counts, stored.file_counts_head_sha, stored.file_counts_base_ref, stored.file_counts_read_at, false)
					) as observed(counts, head, base, read_at, incoming)
					where observed.counts is not null
					order by ((observed.head, observed.base) = (stored.head_sha, stored.base_ref)) desc nulls last,
						observed.read_at desc nulls last, observed.incoming desc limit 1)
			where stored.repo = $1 and stored.number = $2
			  and stored.pull_repository_id = $3 and stored.pull_request_id = $4
			  and stored.issue_key = $7 and stored.head_sha = $8 and stored.base_ref = $9
			  and stored.merge_commit_sha = $10 and stored.event_at = $11 and stored.checked_at = $12
			  and stored.facts_at is not distinct from $13 and stored.unread_marks = $17
			  and stored.task_repository_refresh_after is not distinct from $18
			  and stored.state = $19 and stored.head_ref = $20
			  and exists (`+legacyTaskPullRepositorySubject+`)`,
			row.Repo, row.Number, repositoryID, pullID, AttributionRuleVersion, now,
			issue, head, base, merge, eventAt, checkedAt, factsAt,
			repositoryObservation, refused, now.Add(2*r.tickInterval()), unreadMarks, previousOffer, state, branch,
			size.Counts, pull.fileCountsReadAt, size.CreatedAt)
		return err
	})
	return errors.Join(readErr, writeErr)
}
