package delivery

import (
	"context"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/attributiontext"
	"github.com/sjawhar/envoy/internal/dispatch/github"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// GitHubItemUse is what Dispatch's stored links and pull-request claims say of one item to a
// caller. It names no project or issue, so a caller can be answered from it about hidden records.
type GitHubItemUse struct {
	Hidden         bool
	UnobservedKind bool
}

// PullRequestItemUse includes claim projects only for an admitted identity. TargetProjectKeys
// carries EveryProjectTarget while unread words require an every-project reader. Observed says that
// Dispatch holds a record of the pull request, and says it of an admitted one alone, so it tells no
// caller a hidden pull request from one that Dispatch never saw.
type PullRequestItemUse struct {
	GitHubItemUse
	TargetProjectKeys []string
	Observed          bool
}

// ReadPullRequestItemUses reads all identities in one statement and keeps their input order.
// q must see every project's rows in the same snapshot that established projects and everyProject.
// Hidden and unknown-kind answers contain no claim projects.
//
// A renamed repository's pull request is stored and linked under each of its names, so it is judged
// under all that Dispatch stores. A project that names a repository by a former name hides no words
// under the present one.
func ReadPullRequestItemUses(ctx context.Context, q store.Queryer, pulls []PullRequestKey, projects []string, everyProject, open bool) ([]PullRequestItemUse, error) {
	return ReadPullRequestItemUsesWithAnswers(ctx, q, pulls, projects, everyProject, open, HeadAnswers{})
}

// ReadPullRequestItemUsesWithAnswers classifies the exact response-only head evidence without
// storing it. q and the viewer's grants must share one snapshot; only admitted targets leave it.
func ReadPullRequestItemUsesWithAnswers(ctx context.Context, q store.Queryer, pulls []PullRequestKey, projects []string, everyProject, open bool, answers HeadAnswers) ([]PullRequestItemUse, error) {
	items := make([]PullRequestKey, len(pulls))
	for index, pull := range pulls {
		items[index] = PullRequestKey{Repo: refs.RepoKey(pull.Repo), Number: pull.Number}
	}
	var evidence []byte
	if len(pulls) != 0 && !answers.empty() {
		var err error
		if evidence, err = answers.itemArgs(ctx, q, pulls); err != nil {
			return nil, fmt.Errorf("prepare response-only pull request evidence: %w", err)
		}
	}
	return readItemUses(ctx, q, items, projects, everyProject, open, evidence)
}

// ReadGitHubItemUse classifies an item of repository (owner/name) against projects, the ones its
// reader sees, and everyProject, whether those projects cover every current Dispatch project.
// kind is number, commit (a whole or an abbreviated id) or branch.
//
// q must see the rows of every project: read as the reader, a hidden claim would come back as no
// claim. The answer names no project or issue, so a reader can be answered from it.
func ReadGitHubItemUse(ctx context.Context, q store.Queryer, repository, kind, id string, projects []string, everyProject, open bool) (GitHubItemUse, error) {
	repository = refs.RepoKey(repository)
	var pulls []PullRequestKey
	switch kind {
	case "number":
		number, err := strconv.ParseInt(id, 10, 64)
		if err != nil || number < 1 || number > math.MaxInt32 {
			return GitHubItemUse{}, nil
		}
		pulls = []PullRequestKey{{Repo: repository, Number: int(number)}}
	case "commit", "branch":
		query := itemCommitQuery
		if kind == "branch" {
			query = itemBranchQuery
		}
		rows, err := q.Query(ctx, query, repository, id)
		if err != nil {
			return GitHubItemUse{}, fmt.Errorf("read the pull requests a %s of %s heads: %w", kind, repository, err)
		}
		if pulls, err = pgx.CollectRows(rows, pgx.RowToStructByPos[PullRequestKey]); err != nil {
			return GitHubItemUse{}, fmt.Errorf("read the pull requests a %s of %s heads: %w", kind, repository, err)
		}
	default:
		return GitHubItemUse{}, fmt.Errorf("a GitHub item has no kind %q", kind)
	}
	uses, err := readItemUses(ctx, q, pulls, projects, everyProject, open, nil)
	if err != nil {
		return GitHubItemUse{}, err
	}
	for _, item := range uses {
		if item.Hidden || kind == "number" && item.UnobservedKind {
			return item.GitHubItemUse, nil
		}
	}
	if kind != "branch" || everyProject {
		return GitHubItemUse{}, nil
	}
	named, err := branchNamesHiddenIssue(ctx, q, id, projects)
	return GitHubItemUse{Hidden: named}, err
}

func branchNamesHiddenIssue(ctx context.Context, q store.Queryer, branch string, projects []string) (bool, error) {
	keys := attributiontext.Keys(strings.ToUpper(branch))
	if len(keys) == 0 {
		return false, nil
	}
	var named bool
	if err := q.QueryRow(ctx, `select exists (select from issues where key = any($1::text[]) and project_key <> all($2::text[]))`,
		keys, nonNil(projects)).Scan(&named); err != nil {
		return false, fmt.Errorf("read the issues that a branch names: %w", err)
	}
	return named, nil
}

// QueueObservedPullRequest records an observed pull request so reconciliation can read its words.
// It never overwrites an existing record, and never records an issue as permanently not a PR.
// It gives up where another write about the pull request is open, since a read asks for it (giveUpOnLock).
// q may be a pool or a transaction with no pull-request row locks unless it already holds P.
func QueueObservedPullRequest(ctx context.Context, q windowDB, repository string, number int) error {
	owner, name, err := refs.ParseGitHubRepo(repository)
	if err != nil {
		return err
	}
	if number < 1 || number > math.MaxInt32 {
		return fmt.Errorf("invalid pull request number %d", number)
	}
	tx, err := q.Begin(ctx)
	if err != nil {
		return err
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	if _, err := tx.Exec(ctx, giveUpOnLock); err != nil {
		return err
	}
	if err := lockHeadLinkReadOf(ctx, tx, owner+"/"+name, number); err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `
		insert into pull_request_items (repo, number, item_claims_unread, item_words_unread)
		values ($1, $2, true, true)
		on conflict (repo, number) do nothing`, owner+"/"+name, number)
	if err != nil {
		return fmt.Errorf("queue observed pull request %s/%s#%d: %w", owner, name, number, err)
	}
	if _, err := tx.Exec(ctx, waitForLocks); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// ListObservedUnreadPullRequests returns up to limit observed pull requests whose words are still
// to be read: never read whole, or changed since by a push or an edit. One that waits for a retry
// comes after every other. Without everyWord it returns only those that no head row
// is stored of, since any other head is read by its events and the pass over the stale heads.
func ListObservedUnreadPullRequests(ctx context.Context, pool *store.Pool, limit int, now time.Time, everyWord bool) ([]PullRequestKey, error) {
	if limit <= 0 {
		return nil, nil
	}
	rows, err := pool.Query(ctx, `
		select i.repo, i.number
		from pull_request_items i
		where (i.item_claims_unread or i.own_words_owed_head is not null or $3 and i.item_words_unread)
			and ($3 or not exists (select from pull_request_heads h
				where regexp_replace(lower(h.repo), '\.git$', '') = i.repo and h.number = i.number))
			and (i.item_claims_retry_after is null or i.item_claims_retry_after <= $2)
		order by i.item_claims_retry_after nulls first, i.repo collate "C", i.number
		limit $1`, limit, now, everyWord)
	if err != nil {
		return nil, fmt.Errorf("list observed unread pull requests: %w", err)
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[PullRequestKey])
}

const itemRepositoryNames = `repository_identities as materialized (` + github.RepositoryIdentitiesSQLForNobody + `
	), names as materialized (
		select $1::text as name
		union
		select other.name from repository_identities asked
		join repository_identities other using (repository_id)
		where asked.name = $1
	)`

func repositoryNameNowSQLForNobody(id string) string {
	return `select last.repository from (
		select repository from public.github_repository_observations
		where source = 'github_delivery' and repository_id = ` + id + `
		order by observed_at desc, source_key desc limit 1
	) last
	where not exists (
		select from public.github_repository_observations answered
		where answered.source = 'repository_authority_rest' and answered.repository_id = ` + id + ` and not exists (
			select from public.github_repository_observations known
			where known.source = 'github_delivery' and known.repository_id = ` + id + `
				and lower(answered.queried_repository) in (lower(known.repository), lower(known.previous_repository))))`
}

const itemHeadRecords = `(
			select repo, number, head_sha, head_ref, read_via from pull_request_item_heads
			union all
			select repo, number, lower(head_sha), coalesce(head_ref, ''), regexp_replace(lower(coalesce(read_via, '')), '\.git$', '')
			from pull_request_item_claim_marks where head_sha <> ''
		)`

const itemCommitQuery = `
	with ` + itemRepositoryNames + `, heading (repo, number) as (
		select regexp_replace(lower(h.repo), '\.git$', ''), h.number from pull_request_heads h
		where (lower(h.repo) = any(array(select name from names)) or lower(h.read_via) = any(array(select name from names)))
			and starts_with(lower(h.head_sha), lower($2))
		union
		select regexp_replace(lower(f.repo), '\.git$', ''), f.number from pull_request_former_heads f
		where starts_with(lower(f.head_sha), lower($2)) and (lower(f.repo) = any(array(select name from names)) or exists (
			select from pull_request_heads h
			where lower(h.repo) = lower(f.repo) and h.number = f.number and lower(h.read_via) = any(array(select name from names))))
		union
		select ih.repo, ih.number from ` + itemHeadRecords + ` ih
		where (ih.repo = any(array(select name from names)) or ih.read_via = any(array(select name from names)))
			and starts_with(ih.head_sha, lower($2))
	)
	select repo, number from heading`

const itemBranchQuery = `
	with ` + itemRepositoryNames + `, heading (repo, number) as (
		select regexp_replace(lower(h.repo), '\.git$', ''), h.number from pull_request_heads h
		where h.head_ref = $2 and (lower(h.read_via) = any(array(select name from names))
			or (lower(h.repo) = any(array(select name from names)) and h.read_via is null and pull_request_head_in_repo(h.repo, h.number)
				and not exists (select from delivery_pull_requests d
					where lower(d.repo) = lower(h.repo) and d.number = h.number
						and lower(d.attribution_head_repo) <> all(array(select name from names)))))
		union
		select ih.repo, ih.number from ` + itemHeadRecords + ` ih
		where ih.head_ref = $2 and (ih.read_via = any(array(select name from names))
			or (ih.repo = any(array(select name from names)) and ih.read_via = '' and pull_request_head_in_repo(ih.repo, ih.number)
				and not exists (select from delivery_pull_requests d
					where lower(d.repo) = ih.repo and d.number = ih.number
						and lower(d.attribution_head_repo) <> all(array(select name from names)))))
	)
	select repo, number from heading`

func readItemUses(ctx context.Context, q store.Queryer, pulls []PullRequestKey, projects []string, everyProject, open bool, evidence []byte) ([]PullRequestItemUse, error) {
	if len(pulls) == 0 {
		return nil, nil
	}
	repositories := make([]string, len(pulls))
	numbers := make([]int, len(pulls))
	for index, pull := range pulls {
		repositories[index], numbers[index] = pull.Repo, pull.Number
	}
	relations, claimQuery, observed := "", "public.pull_request_item_current_claims(p.repo, p.number)", "c.observed"
	args := []any{repositories, numbers}
	if evidence != nil {
		args = append(args, evidence)
		relations = itemAnswerReadRelations + ", "
		claimQuery = itemAnswerClaimQuery
		observed = pullRequestItemObserved("c.repo", "c.number", "item_effective_heads", "item_effective_deliveries")
	}
	projectParam := fmt.Sprintf("$%d::text[]", len(args)+1)
	everyParam := fmt.Sprintf("$%d::boolean", len(args)+2)
	openParam := fmt.Sprintf("$%d::boolean", len(args)+3)
	args = append(args, projects, everyProject, open)
	decision := pullRequestItemDecisionQuery(observed, projectParam, everyParam, openParam, "true")
	rows, err := q.Query(ctx, `with recursive repository_identities as materialized (`+github.RepositoryIdentitiesSQLForNobody+`
		), repository_names as materialized (
			select asked.name as asked, other.name,
				coalesce(other.name = (select lower(last.repository) from (`+repositoryNameNowSQLForNobody("other.repository_id")+`) last), true) as present
			from repository_identities asked
			join repository_identities other on other.repository_id = asked.repository_id and other.name <> asked.name
		), item_listed as materialized (
			select p.repo, p.number, p.place, true as present
			from unnest($1::text[], $2::integer[]) with ordinality as p(repo, number, place)
			union all
			select regexp_replace(other.name, '\.git$', ''), p.number, p.place, other.present
			from unnest($1::text[], $2::integer[]) with ordinality as p(repo, number, place)
			join repository_names other on other.asked = p.repo
		), `+relations+`claims as materialized (
			select p.repo, p.number, p.place, p.present, c.*
			from item_listed p
			cross join lateral `+claimQuery+` c
		), `+pullRequestItemNamedSQL(observed, projectParam)+`
		select c.place, c.words_unread, d.hidden,
			case when d.unobserved_kind and not c.present then exists (`+refs.GitHubItemLinkIssueKeysSQL("c.repo", "c.number")+`) else d.unobserved_kind end,
			d.target_project_keys, `+observed+`
		from claims c cross join lateral (`+decision+`) d`, args...)
	if err != nil {
		return nil, fmt.Errorf("read the claims of %d pull requests: %w", len(pulls), err)
	}
	uses := make([]PullRequestItemUse, len(pulls))
	wordsRead, linkedElsewhere := make([]bool, len(pulls)), make([]bool, len(pulls))
	var place int
	var wordsUnread bool
	var judged PullRequestItemUse
	if _, err := pgx.ForEachRow(rows, []any{&place, &wordsUnread, &judged.Hidden, &judged.UnobservedKind, &judged.TargetProjectKeys, &judged.Observed}, func() error {
		use := &uses[place-1]
		use.Hidden = use.Hidden || judged.Hidden
		use.UnobservedKind = use.UnobservedKind || judged.UnobservedKind
		use.Observed = use.Observed || judged.Observed
		use.TargetProjectKeys = append(use.TargetProjectKeys, judged.TargetProjectKeys...)
		wordsRead[place-1] = wordsRead[place-1] || judged.Observed && !wordsUnread
		linkedElsewhere[place-1] = linkedElsewhere[place-1] || !judged.Observed && len(judged.TargetProjectKeys) != 0
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read the claims of %d pull requests: %w", len(pulls), err)
	}
	for index := range uses {
		use := &uses[index]
		if use.Observed {
			use.Hidden = use.Hidden || use.UnobservedKind && !wordsRead[index]
			use.UnobservedKind = false
			if linkedElsewhere[index] && !wordsRead[index] {
				use.TargetProjectKeys = append(use.TargetProjectKeys, store.EveryProjectTarget)
			}
		}
		if use.Hidden || use.UnobservedKind {
			*use = PullRequestItemUse{GitHubItemUse: GitHubItemUse{Hidden: use.Hidden, UnobservedKind: !use.Hidden}}
			continue
		}
		slices.Sort(use.TargetProjectKeys)
		use.TargetProjectKeys = slices.Compact(use.TargetProjectKeys)
	}
	return uses, nil
}
