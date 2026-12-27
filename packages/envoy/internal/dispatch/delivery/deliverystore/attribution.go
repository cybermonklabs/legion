package deliverystore

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/deliverydata"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// AttributionCandidateBound limits ranked issue candidates read for repository resolution.
const AttributionCandidateBound = 25

// AttributionInputsUnread selects rows without a complete, current attribution input read.
const AttributionInputsUnread = `(attribution_title_keys is null or attribution_body_trailer_keys is null or attribution_head_repo is null or attribution_title_only_keys is null or attribution_inputs_stale)`

const attributionHeldHere = `coalesce(not ` + refs.IssueRepoTooDeepText + ` and lower(` + refs.IssueRepoResolvedText + `) = lower(c.pr_repo), false)`
const attributionCitedAndKeysHeld = `cited_held as materialized (
	with recursive cited as (
		select distinct src.repo as pr_repo, src.number as pr_number, u.n, l.issue_key as key
		from batch src cross join lateral unnest(src.attribution_cited_issues) with ordinality u(url, n)
		cross join lateral unnest(array[lower(u.url)]) s(spelling)
		join issue_external_links l on lower(l.url) = s.spelling
	), subjects as (select distinct key from cited), ` + refs.IssueRepoTermsText + `
	select c.pr_repo, c.pr_number,
		pg_catalog.array_agg(c.key order by c.n, c.key collate "C") as keys,
		pg_catalog.array_agg(c.n order by c.n, c.key collate "C") as ns
	from cited c left join issues i on i.key = c.key ` + refs.IssueRepoJoin + `
	where ` + attributionHeldHere + `
	group by c.pr_repo, c.pr_number
), keys_held as materialized (
	with recursive named as (
		select distinct src.repo as pr_repo, src.number as pr_number, u.key
		from batch src cross join lateral unnest(src.attribution_branch_keys || src.attribution_title_keys || src.attribution_commit_keys) u(key)
	), subjects as (select distinct key from named), ` + refs.IssueRepoTermsText + `
	select n.pr_repo, n.pr_number, pg_catalog.array_agg(n.key) as keys
	from named n join issues i on i.key = n.key ` + refs.IssueRepoJoin + `
	where coalesce(not ` + refs.IssueRepoTooDeepText + ` and lower(` + refs.IssueRepoResolvedText + `) = lower(n.pr_repo), false)
	group by n.pr_repo, n.pr_number
)`
const attributionCandidatesTerms = `candidates as (
	select src.repo as pr_repo, src.number as pr_number, f.key, f.source, f.rank, f.n
	from batch src
	left join cited_held h on h.pr_repo = src.repo and h.pr_number = src.number
	left join keys_held k on k.pr_repo = src.repo and k.pr_number = src.number
	left join lateral (
		select s.key, s.source, s.rank, s.n from (
			select u.key, u.source, u.rank, u.n, u.rank = min(u.rank) over () as first_source from (
				select l.issue_key as key, '` + string(deliverydata.AttributionSourceExternalLink) + `' as source, ` + string(rune('0'+deliverydata.AttributionRankExternalLink)) + ` as rank, 0 as n
				from issue_external_links l where lower(l.url) = any(array[lower(src.url)])
				union all
				select k.key, '` + string(deliverydata.AttributionSourceGitHubIssueLink) + `', ` + string(rune('0'+deliverydata.AttributionRankCitedIssue)) + `, k.n from unnest(h.keys, h.ns) k(key, n)
				union all
				select b.key, '` + string(deliverydata.AttributionSourceBranch) + `', ` + string(rune('0'+deliverydata.AttributionRankBranch)) + `, b.n from unnest(src.attribution_branch_keys) with ordinality b(key, n) where b.key = any(k.keys)
				union all
				select min(t.key), '` + string(deliverydata.AttributionSourceTitleBody) + `', ` + string(rune('0'+deliverydata.AttributionRankSingleTitle)) + `, 1 from unnest(src.attribution_title_only_keys) t(key) where t.key = any(k.keys) having count(*) = 1
				union all
				select t.key, '` + string(deliverydata.AttributionSourceTitleBody) + `', ` + string(rune('0'+deliverydata.AttributionRankBodyTrailer)) + `, t.n from unnest(src.attribution_body_trailer_keys) with ordinality t(key, n)
				union all
				select m.key, '` + string(deliverydata.AttributionSourceCommitMessage) + `', ` + string(rune('0'+deliverydata.AttributionRankCommitTrailer)) + `, m.n from unnest(src.attribution_commit_trailer_keys) with ordinality m(key, n)
				union all
				select t.key, '` + string(deliverydata.AttributionSourceTitleBody) + `', ` + string(rune('0'+deliverydata.AttributionRankTitleBodyMention)) + `, t.n from unnest(src.attribution_title_keys) with ordinality t(key, n) where t.key = any(k.keys)
				union all
				select m.key, '` + string(deliverydata.AttributionSourceCommitMessage) + `', ` + string(rune('0'+deliverydata.AttributionRankCommitMention)) + `, m.n from unnest(src.attribution_commit_keys) with ordinality m(key, n) where m.key = any(k.keys)
			) u
		) s where s.first_source order by s.n, s.key collate "C" limit ` + string(rune('0'+AttributionCandidateBound/10)) + string(rune('0'+AttributionCandidateBound%10)) + `
	) f on true
)`
const attributionRowTerms = attributionCitedAndKeysHeld + `, ` + attributionCandidatesTerms + `,
	subjects as (select distinct key from candidates where key is not null), ` + refs.IssueRepoTermsText

const followedHeadJoinPR = `left join lateral (
	select h.repo, h.issue_key, h.attribution_source, h.state, h.head_ref, h.attribution_complete, h.reopen_event_at
	from pull_request_heads h where lower(h.repo) = lower(pr.repo) and h.number = pr.number
	order by h.repo = pr.repo desc, h.repo collate "C" limit 1
) h on true`
const followedHeadJoinSrc = `left join lateral (
	select h.repo, h.issue_key, h.attribution_source, h.state, h.head_ref, h.attribution_complete, h.reopen_event_at
	from pull_request_heads h where lower(h.repo) = lower(src.repo) and h.number = src.number
	order by h.repo = src.repo desc, h.repo collate "C" limit 1
) h on true`
const ownerRowJoinPR = `left join lateral (
	select d.repo, d.issue_key from delivery_pull_requests d
	where lower(d.repo) = lower(pr.repo) and d.number = pr.number and d.attribution_title_keys is not null
	order by d.repo = h.repo desc, d.repo collate "C" limit 1
) r on true`
const ownerRowJoinSrc = `left join lateral (
	select d.repo, d.issue_key from delivery_pull_requests d
	where lower(d.repo) = lower(src.repo) and d.number = src.number and d.attribution_title_keys is not null
	order by d.repo = h.repo desc, d.repo collate "C" limit 1
) r on true`

// AttributionCandidatesStatement resolves ranked candidates for one pull request, stopping at
// the highest-precedence source that names any candidate (external link, held cited GitHub issue,
// held branch key, single held title key, body trailer, commit trailer, held title/body mention,
// held commit mention). Ties break by first-seen order then issue key in byte order (collate "C"),
// bounded by AttributionCandidateBound.
var AttributionCandidatesStatement = store.NewStatement("delivery.resolveAttributionCandidates", `with recursive batch as (
	select $6::text as repo, 0 as number, $1::text as url,
		$2::text[] as attribution_title_keys, $3::text[] as attribution_cited_issues,
		$4::text[] as attribution_branch_keys, $5::text[] as attribution_commit_keys,
		$7::text[] as attribution_body_trailer_keys, $8::text[] as attribution_commit_trailer_keys,
		$9::text[] as attribution_title_only_keys
), `+attributionRowTerms+`
select c.key, c.source, c.rank, c.n, `+attributionHeldHere+` as held
from candidates c left join issues i on i.key = c.key `+refs.IssueRepoJoin+`
where c.key is not null
order by c.n, c.key collate "C"`, store.Read)

// AttributionBatchStatement judges a bounded population of stored pull requests ordered
// deterministically by (lower(repo), number, repo collate "C"), paired with each row's followed
// head and owning repository spelling so duplicate spellings do not oscillate or double-count attribution.
var AttributionBatchStatement = store.NewStatement("delivery.judgeStoredPullRequests", `
	with recursive batch as (
		select repo, number, url, issue_key, updated_at, attribution_title_keys, attribution_cited_issues,
			attribution_branch_keys, attribution_commit_keys, attribution_body_trailer_keys,
			attribution_commit_trailer_keys, attribution_head_repo, attribution_title_only_keys, `+AttributionInputsUnread+` as unread
		from delivery_pull_requests where attribution_title_keys is not null
		order by attribution_checked_at nulls first, repo, number limit $1
	), `+attributionRowTerms+`, judged as (
		select c.pr_repo, c.pr_number, c.key, c.source, c.rank, c.n, `+attributionHeldHere+` as held
		from candidates c left join issues i on i.key = c.key `+refs.IssueRepoJoin+` where c.key is not null
	), picked as (
		select distinct on (pr_repo, pr_number) pr_repo, pr_number, key, source, rank, n
		from judged where held order by pr_repo, pr_number, n, key collate "C"
	), passed as (
		select distinct on (pr_repo, pr_number) pr_repo, pr_number, key, rank, n
		from judged order by pr_repo, pr_number, n, key collate "C"
	)
	select src.repo, src.number, src.url, src.issue_key, src.updated_at, src.unread, src.attribution_head_repo, src.attribution_cited_issues,
		p.key, p.source, p.rank, p.n, f.key, f.rank, f.n,
		h.repo, h.issue_key, h.state, h.head_ref, h.attribution_complete, r.repo, r.issue_key
	from batch src
	left join picked p on p.pr_repo = src.repo and p.pr_number = src.number
	left join passed f on f.pr_repo = src.repo and f.pr_number = src.number
	`+followedHeadJoinSrc+`
	`+ownerRowJoinSrc+`
	order by lower(src.repo), src.number, src.repo collate "C"`, store.Read)
var resolvedCandidatesStatement = store.NewStatement("delivery.resolvedCandidates", `
	with recursive batch as (
		select pr.repo, pr.number, pr.url, pr.attribution_title_keys, pr.attribution_cited_issues,
			pr.attribution_branch_keys, pr.attribution_commit_keys, pr.attribution_body_trailer_keys,
			pr.attribution_commit_trailer_keys, pr.attribution_title_only_keys
		from unnest($1::text[], $2::int[]) as given(repo, number)
		join delivery_pull_requests pr on pr.repo = given.repo and pr.number = given.number
		where pr.attribution_title_keys is not null
	), `+attributionRowTerms+`
	select c.pr_repo, c.pr_number, c.key, i.project_key, coalesce(repo.owned, ''),
		coalesce(lower(repo.owned) = lower(c.pr_repo), false), `+refs.IssueRepoTooDeepText+`
	from candidates c left join issues i on i.key = c.key `+refs.IssueRepoJoin+`
	order by c.pr_repo, c.pr_number, c.n, c.key collate "C"`, store.Read)

// AttributionCandidate is a ranked issue candidate from persisted attribution inputs.
type AttributionCandidate struct {
	Key     string
	Source  deliverydata.AttributionSource
	Rank, N int
	Held    bool
}

// ResolveAttributionCandidates resolves candidates from the first attribution source that names one.
// Cited GitHub issues and ordinary key mentions must resolve to repo before source selection;
// external links and Dispatch trailers claim their source even if they resolve elsewhere,
// stopping the walk and crediting nobody rather than falling through to lower-precedence sources.
func ResolveAttributionCandidates(ctx context.Context, db any, repo, url string, inputs deliverydata.AttributionInputs) ([]AttributionCandidate, error) {
	rows, err := store.RunOn(db).QueryStatement(ctx, AttributionCandidatesStatement,
		url, inputs.TitleKeys, inputs.CitedIssues, inputs.BranchKeys, inputs.CommitKeys, repo,
		inputs.BodyTrailerKeys, inputs.CommitTrailerKeys, inputs.TitleOnlyKeys)
	if err != nil {
		return nil, fmt.Errorf("resolve the issue of %s: %w", url, err)
	}
	candidates, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (AttributionCandidate, error) {
		var candidate AttributionCandidate
		err := row.Scan(&candidate.Key, &candidate.Source, &candidate.Rank, &candidate.N, &candidate.Held)
		return candidate, err
	})
	if err != nil {
		return nil, fmt.Errorf("resolve the issue of %s: %w", url, err)
	}
	return candidates, nil
}

// ResolvedCandidates reads through q, from the database alone, the ranked candidates of each of
// pulls whose attribution inputs are stored (resolvedCandidatesStatement), by pull request: every
// candidate the first of its sources that names an issue names, best first, with what its holding
// is made of (ResolvedCandidate). A pull request whose inputs name no issue has no candidate, and
// one whose inputs are not stored, or that no row holds, is not in the answer.
// AttributePullRequests picks an issue using the project's current default repository.
// ResolvedCandidates returns the information a caller needs to make the pick against a different
// set of project defaults, without rewriting stored attribution. A citation and a branch's or a
// mention's key are held before the first source is chosen, by the current defaults
// (attributionCitedAndKeysHeld), so that pick is the caller's for the links and the
// trailers' keys alone. One statement, whatever the number of pull requests: one walk resolves
// every candidate's issue together, as the batch's does.
func ResolvedCandidates(ctx context.Context, db any, pulls []deliverydata.PullRequestKey) (map[deliverydata.PullRequestKey][]deliverydata.ResolvedCandidate, error) {
	resolved := map[deliverydata.PullRequestKey][]deliverydata.ResolvedCandidate{}
	if len(pulls) == 0 {
		return resolved, nil
	}
	repos, numbers := make([]string, 0, len(pulls)), make([]int32, 0, len(pulls))
	named := make(map[deliverydata.PullRequestKey]bool, len(pulls))
	for _, pull := range pulls {
		if !named[pull] {
			named[pull] = true
			repos, numbers = append(repos, pull.Repo), append(numbers, int32(pull.Number))
		}
	}
	rows, err := store.RunOn(db).QueryStatement(ctx, resolvedCandidatesStatement, repos, numbers)
	if err != nil {
		return nil, fmt.Errorf("read the candidates of %d stored pull requests: %w", len(repos), err)
	}
	type candidateRow struct {
		pull         deliverydata.PullRequestKey
		key, project *string
		candidate    deliverydata.ResolvedCandidate
	}
	found, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (candidateRow, error) {
		var found candidateRow
		err := row.Scan(&found.pull.Repo, &found.pull.Number, &found.key, &found.project, &found.candidate.Owned, &found.candidate.OwnedHere, &found.candidate.TooDeep)
		return found, err
	})
	if err != nil {
		return nil, fmt.Errorf("read the candidates of %d stored pull requests: %w", len(repos), err)
	}
	for _, row := range found {
		if row.key == nil {
			resolved[row.pull] = nil
			continue
		}
		row.candidate.Key = *row.key
		if row.project != nil {
			row.candidate.Project = *row.project
		}
		resolved[row.pull] = append(resolved[row.pull], row.candidate)
	}
	return resolved, nil
}
