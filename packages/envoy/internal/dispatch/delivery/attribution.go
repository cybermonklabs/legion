package delivery

import (
	"cmp"
	"context"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/citebody"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/distinct"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const AttributionRuleVersion = 18

type attributionSource string

const (
	sourceTitleBody       attributionSource = "title_body"
	sourceExternalLink    attributionSource = "external_link"
	sourceGitHubIssueLink attributionSource = "github_issue_link"
	sourceBranch          attributionSource = "branch"
	sourceCommitMessage   attributionSource = "commit_message"
	sourceNone            attributionSource = "none"
)

const (
	rankExternalLink = iota
	rankCitedIssue
	rankBranch
	rankSingleTitle
	rankBodyTrailer
	rankCommitTrailer
	rankTitleBodyMention
	rankCommitMention
)

type AttributionInputs struct {
	TitleOnlyKeys     []string
	TitleKeys         []string
	CitedIssues       []string
	BranchKeys        []string
	CommitKeys        []string
	BodyTrailerKeys   []string
	CommitTrailerKeys []string
	HeadRepo          *string
}

var dispatchTrailer = regexp.MustCompile(`(?im)^[ \t]*dispatch:[ \t]+(.*)$`)

func trailerKeys(text string) []string {
	keys := distinct.New()
	addTrailerKeys(keys, text)
	return keys.List()
}

func addTrailerKeys(keys *distinct.Strings, text string) {
	for _, line := range dispatchTrailer.FindAllStringSubmatch(text, -1) {
		keys.Add(issueKeyCandidate.FindAllString(line[1], -1)...)
	}
}

func commitTrailerKeys(messages []string) []string {
	keys := distinct.New()
	for _, message := range messages {
		_, below, _ := strings.Cut(message, "\n")
		addTrailerKeys(keys, below)
	}
	return keys.List()
}

type attributionFacts struct {
	Repo           string
	URL            string
	Title          string
	Body           string
	HeadRef        string
	CommitMessages []string
}

var (
	githubIssuePath     = regexp.MustCompile(`/([\w.-]+)/([\w.-]+)/issues/([1-9][0-9]*)\b`)
	githubBareReference = regexp.MustCompile(`(?:^|[^\w&/#])#([1-9][0-9]{1,5})\b`)
)

const (
	maxHostName   = 253
	citationReach = 2*maxHostName + 1
)

func citesGitHubIssue(text string, pathAt int) bool {
	host := authorityBefore(text, pathAt)
	if host < 0 {
		return false
	}
	parsed, err := url.Parse("//" + text[host:])
	return err == nil && strings.EqualFold(parsed.Hostname(), "github.com") &&
		parsed.EscapedPath() == text[pathAt:]
}

func authorityBefore(body string, pathAt int) int {
	at := pathAt
	digits := at
	for digits > 0 && at-digits < maxHostName && isDigitByte(body[digits-1]) {
		digits--
	}
	if digits < at && digits > 0 && body[digits-1] == ':' {
		at = digits - 1
	}
	start := at
	for start > 0 && at-start < maxHostName && isHostByte(body[start-1]) {
		start--
	}
	if start == at || at-start >= maxHostName {
		return -1
	}
	return start
}

func isDigitByte(b byte) bool { return b >= '0' && b <= '9' }

func isHostByte(b byte) bool {
	return isDigitByte(b) || b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b == '.' || b == '-'
}

func attributionInputsFrom(facts attributionFacts) AttributionInputs {
	titleAndBody := distinct.New()
	titleAndBody.Add(issueKeyCandidate.FindAllString(facts.Title, -1)...)
	titleOnly := titleAndBody.List()
	titleAndBody.Add(issueKeyCandidate.FindAllString(facts.Body, -1)...)
	return AttributionInputs{
		TitleOnlyKeys:     titleOnly,
		TitleKeys:         titleAndBody.List(),
		CitedIssues:       citedIssues(facts.Repo, citebody.New(facts.Body, nil)),
		BranchKeys:        uniqueKeys(strings.ToUpper(facts.HeadRef)),
		CommitKeys:        uniqueKeys(facts.CommitMessages...),
		BodyTrailerKeys:   trailerKeys(facts.Body),
		CommitTrailerKeys: commitTrailerKeys(facts.CommitMessages),
	}
}

func uniqueKeys(texts ...string) []string {
	keys := distinct.New()
	for _, text := range texts {
		keys.Add(issueKeyCandidate.FindAllString(text, -1)...)
	}
	return keys.List()
}

func citedIssues(repo string, body citebody.Body) []string {
	type citation struct {
		at  int
		url string
	}
	citations := []citation{}
	for _, match := range body.Find(githubIssuePath) {
		from := max(0, match[0]-citationReach)
		if !citesGitHubIssue(body.Span(from, match[1]), match[0]-from) {
			continue
		}
		citations = append(citations, citation{match[0], "https://github.com/" + body.Span(match[2], match[3]) + "/" + body.Span(match[4], match[5]) + "/issues/" + body.Span(match[6], match[7])})
	}
	for _, match := range body.Find(githubBareReference) {
		citations = append(citations, citation{match[2], "https://github.com/" + repo + "/issues/" + body.Span(match[2], match[3])})
	}
	slices.SortStableFunc(citations, func(a, b citation) int { return cmp.Compare(a.at, b.at) })
	urls := distinct.New()
	for _, c := range citations {
		urls.Add(c.url)
	}
	return urls.List()
}

type attributionColumns struct {
	URL, TitleKeys, CitedIssues, BranchKeys, CommitKeys, BodyTrailerKeys, CommitTrailerKeys string
	TitleOnlyKeys                                                                           string

	Repo, Number, From, CitedKeys, CitedNs, HeldKeys string
}

const attributionCandidateBound = 25

func attributionCandidates(c attributionColumns) string {
	return `select s.key, s.source, s.rank, s.n from (
	select u.key, u.source, u.rank, u.n, u.rank = min(u.rank) over () as first_source from (
		select l.issue_key as key, '` + string(sourceExternalLink) + `' as source, ` + strconv.Itoa(rankExternalLink) + ` as rank, 0 as n
			from issue_external_links l where lower(l.url) = any(array[lower(` + c.URL + `)])
		union all
		select k.key, '` + string(sourceGitHubIssueLink) + `', ` + strconv.Itoa(rankCitedIssue) + `, k.n
			from unnest(` + c.CitedKeys + `, ` + c.CitedNs + `) k(key, n)
		union all
		select b.key, '` + string(sourceBranch) + `', ` + strconv.Itoa(rankBranch) + `, b.n
			from unnest(` + c.BranchKeys + `) with ordinality b(key, n) where b.key = any(` + c.HeldKeys + `)
		union all
		select min(t.key), '` + string(sourceTitleBody) + `', ` + strconv.Itoa(rankSingleTitle) + `, 1
			from unnest(` + c.TitleOnlyKeys + `) t(key) where t.key = any(` + c.HeldKeys + `)
			having count(*) = 1
		union all
		select t.key, '` + string(sourceTitleBody) + `', ` + strconv.Itoa(rankBodyTrailer) + `, t.n
			from unnest(` + c.BodyTrailerKeys + `) with ordinality t(key, n)
		union all
		select m.key, '` + string(sourceCommitMessage) + `', ` + strconv.Itoa(rankCommitTrailer) + `, m.n
			from unnest(` + c.CommitTrailerKeys + `) with ordinality m(key, n)
		union all
		select t.key, '` + string(sourceTitleBody) + `', ` + strconv.Itoa(rankTitleBodyMention) + `, t.n
			from unnest(` + c.TitleKeys + `) with ordinality t(key, n) where t.key = any(` + c.HeldKeys + `)
		union all
		select m.key, '` + string(sourceCommitMessage) + `', ` + strconv.Itoa(rankCommitMention) + `, m.n
			from unnest(` + c.CommitKeys + `) with ordinality m(key, n) where m.key = any(` + c.HeldKeys + `)
	) u
	) s where s.first_source order by s.n, s.key collate "C" limit ` + strconv.Itoa(attributionCandidateBound)
}

func attributionCitedHeld(c attributionColumns) string {
	return `cited_held as materialized (
		with recursive cited as (
			select distinct ` + c.Repo + ` as pr_repo, ` + c.Number + ` as pr_number, u.n, l.issue_key as key
			from ` + c.From + ` unnest(` + c.CitedIssues + `) with ordinality u(url, n)
				cross join lateral unnest(array[lower(u.url)]) s(spelling)
				join issue_external_links l on lower(l.url) = s.spelling
		), subjects as (select distinct key from cited), ` + refs.IssueRepoTerms + `
		select c.pr_repo, c.pr_number,
			pg_catalog.array_agg(c.key order by c.n, c.key collate "C") as keys,
			pg_catalog.array_agg(c.n order by c.n, c.key collate "C") as ns
		from cited c
			left join issues i on i.key = c.key
			` + refs.IssueRepoJoin + `
		where ` + attributionHeld("c.pr_repo") + `
		group by c.pr_repo, c.pr_number
	)`
}

func attributionKeysHeld(c attributionColumns) string {
	return `keys_held as materialized (
		with recursive named as (
			select distinct ` + c.Repo + ` as pr_repo, ` + c.Number + ` as pr_number, u.key
			from ` + c.From + ` unnest(` + c.BranchKeys + ` || ` + c.TitleKeys + ` || ` + c.CommitKeys + `) u(key)
		), subjects as (select distinct key from named), ` + refs.IssueRepoTerms + `
		select n.pr_repo, n.pr_number, pg_catalog.array_agg(n.key) as keys
		from named n
			join issues i on i.key = n.key
			` + refs.IssueRepoJoin + `
		where ` + attributionHeld("n.pr_repo") + `
		group by n.pr_repo, n.pr_number
	)`
}

func attributionHeld(repo string) string {
	return `coalesce(not ` + refs.IssueRepoTooDeep +
		` and lower(` + refs.IssueRepoResolved + `) = lower(` + repo + `), false)`
}

var attributionOneColumns = attributionColumns{
	URL: "$1", TitleKeys: "$2::text[]", CitedIssues: "$3::text[]",
	BranchKeys: "$4::text[]", CommitKeys: "$5::text[]",
	BodyTrailerKeys: "$7::text[]", CommitTrailerKeys: "$8::text[]",
	TitleOnlyKeys: "$9::text[]",
	Repo:          attributionOneRepo, Number: "0",
	CitedKeys: "(select h.keys from cited_held h)", CitedNs: "(select h.ns from cited_held h)",
	HeldKeys: "(select k.keys from keys_held k)::text[]",
}

const attributionOneRepo = "$6"

const attributionSubjects = `subjects as (
	select distinct key from candidates where key is not null
)`

func attributionCandidatesQuery() string {
	return `with recursive ` + attributionCitedHeld(attributionOneColumns) + `, ` + attributionKeysHeld(attributionOneColumns) + `, candidates as (
	` + attributionCandidates(attributionOneColumns) + `
), ` + attributionSubjects + `, ` + refs.IssueRepoTerms + `
select c.key, c.source, c.rank, c.n, ` + attributionHeld(attributionOneRepo) + ` as held
from candidates c
	left join issues i on i.key = c.key
	` + refs.IssueRepoJoin + `
order by c.n, c.key collate "C"`
}

var attributionRowColumns = attributionColumns{
	URL: "src.url", TitleKeys: "src.attribution_title_keys", CitedIssues: "src.attribution_cited_issues",
	BranchKeys: "src.attribution_branch_keys", CommitKeys: "src.attribution_commit_keys",
	BodyTrailerKeys: "src.attribution_body_trailer_keys", CommitTrailerKeys: "src.attribution_commit_trailer_keys",
	TitleOnlyKeys: "src.attribution_title_only_keys",
	Repo:          "src.repo", Number: "src.number", From: "batch src cross join lateral",
	CitedKeys: "h.keys", CitedNs: "h.ns", HeldKeys: "k.keys",
}

func attributionRowTerms() string {
	return attributionCitedHeld(attributionRowColumns) + `, ` + attributionKeysHeld(attributionRowColumns) + `, candidates as (
			select src.repo as pr_repo, src.number as pr_number, f.key, f.source, f.rank, f.n
			from batch src
			left join cited_held h on h.pr_repo = src.repo and h.pr_number = src.number
			left join keys_held k on k.pr_repo = src.repo and k.pr_number = src.number
			left join lateral (` + attributionCandidates(attributionRowColumns) + `) f on true
		), ` + attributionSubjects + `, ` + refs.IssueRepoTerms
}

func attributionBatchQuery() string {
	return `
		with recursive batch as (
			select repo, number, url, issue_key, updated_at, attribution_title_keys, attribution_cited_issues,
				attribution_branch_keys, attribution_commit_keys, attribution_body_trailer_keys,
				attribution_commit_trailer_keys, attribution_head_repo, attribution_title_only_keys, ` + attributionInputsUnread + ` as unread
			from delivery_pull_requests
			where attribution_title_keys is not null
			order by attribution_checked_at nulls first, repo, number
			limit $1
		), ` + attributionRowTerms() + `, judged as (
			select c.pr_repo, c.pr_number, c.key, c.source, c.rank, c.n, ` + attributionHeld("c.pr_repo") + ` as held
			from candidates c
				left join issues i on i.key = c.key
				` + refs.IssueRepoJoin + `
			where c.key is not null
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
			` + followedHeadJoin("src") + `
			` + ownerRowJoin("src") + `
		order by lower(src.repo), src.number, ` + spellingOrder("src.repo", "") + `
	`
}

func spellingOrder(column, anchor string) string {
	if anchor == "" {
		return column + ` collate "C"`
	}
	return column + ` = ` + anchor + ` desc, ` + column + ` collate "C"`
}

func followedHeadJoin(alias string) string {
	return `left join lateral (
				select h.repo, h.issue_key, h.attribution_source, h.state, h.head_ref, h.attribution_complete, h.reopen_event_at
				from pull_request_heads h
				where lower(h.repo) = lower(` + alias + `.repo) and h.number = ` + alias + `.number
				order by ` + spellingOrder("h.repo", alias+".repo") + ` limit 1
			) h on true`
}

func ownerRowJoin(alias string) string {
	return `left join lateral (
				select d.repo, d.issue_key from delivery_pull_requests d
				where lower(d.repo) = lower(` + alias + `.repo) and d.number = ` + alias + `.number
					and d.attribution_title_keys is not null
				order by ` + spellingOrder("d.repo", "h.repo") + ` limit 1
			) r on true`
}

func resolvedCandidatesQuery() string {
	return `
		with recursive batch as (
			select pr.repo, pr.number, pr.url, pr.attribution_title_keys, pr.attribution_cited_issues,
				pr.attribution_branch_keys, pr.attribution_commit_keys, pr.attribution_body_trailer_keys,
				pr.attribution_commit_trailer_keys, pr.attribution_title_only_keys
			from unnest($1::text[], $2::int[]) as given(repo, number)
			join delivery_pull_requests pr on pr.repo = given.repo and pr.number = given.number
			where pr.attribution_title_keys is not null
		), ` + attributionRowTerms() + `
		select c.pr_repo, c.pr_number, c.key, i.project_key, coalesce(repo.owned, ''),
			coalesce(lower(repo.owned) = lower(c.pr_repo), false),
			` + refs.IssueRepoTooDeep + `
		from candidates c
			left join issues i on i.key = c.key
			` + refs.IssueRepoJoin + `
		order by c.pr_repo, c.pr_number, c.n, c.key collate "C"`
}

type Attributor struct {
	mergeWindow        []string
	mergeBotClaims     []string
	approvalCheck      mergewindow.ApprovalCheck
	mergeableReadSince time.Time
	candidatesQuery    string
	batchQuery         string
	resolvedQuery      string
	headQuery          string
	windowQuery        string
	windowClaimsQuery  string
	mergeInRead        headsStatement
	waits              pageClock
}

func NewAttributor() *Attributor {
	return &Attributor{
		candidatesQuery:   attributionCandidatesQuery(),
		batchQuery:        attributionBatchQuery(),
		resolvedQuery:     resolvedCandidatesQuery(),
		headQuery:         headAttributedQuery(),
		windowQuery:       windowPullRequestsQuery("case when h.issue_key is null then merge_bot_linked_issue(h.url) end", false),
		windowClaimsQuery: windowPullRequestsQuery("null::text", true),
		mergeInRead:       mergeInRead(),
		waits:             clock.Real(),
	}
}

func (a *Attributor) WithMergeWindow(repos []string) *Attributor {
	a.mergeWindow = slices.Clone(repos)
	return a
}

func (a *Attributor) WithMergeBotClaims(repos []string) *Attributor {
	a.mergeBotClaims = slices.Clone(repos)
	return a
}

func (a *Attributor) readsMergeBotClaims(repo string) bool {
	return slices.ContainsFunc(a.mergeBotClaims, func(configured string) bool { return strings.EqualFold(configured, repo) })
}

func (a *Attributor) WithPageWaits(waits pageClock) *Attributor {
	a.waits = waits
	return a
}

func (a *Attributor) WithApprovalCheck(check mergewindow.ApprovalCheck) *Attributor {
	a.approvalCheck = check
	return a
}

func (a *Attributor) WithMergeableReadSince(since time.Time) *Attributor {
	a.mergeableReadSince = since
	return a
}

type attributionCandidate struct {
	key    string
	source attributionSource
	rank   int
	n      int
	held   bool
}

func (a *Attributor) resolveAttributionCandidates(ctx context.Context, db store.Queryer, repo, url string, inputs AttributionInputs) ([]attributionCandidate, error) {
	rows, err := db.Query(ctx, a.candidatesQuery,
		url, inputs.TitleKeys, inputs.CitedIssues, inputs.BranchKeys, inputs.CommitKeys, repo,
		inputs.BodyTrailerKeys, inputs.CommitTrailerKeys, inputs.TitleOnlyKeys)
	if err != nil {
		return nil, fmt.Errorf("resolve the issue of %s: %w", url, err)
	}
	defer rows.Close()
	var candidates []attributionCandidate
	for rows.Next() {
		var candidate attributionCandidate
		if err := rows.Scan(&candidate.key, &candidate.source, &candidate.rank, &candidate.n, &candidate.held); err != nil {
			return nil, fmt.Errorf("resolve the issue of %s: %w", url, err)
		}
		candidates = append(candidates, candidate)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("resolve the issue of %s: %w", url, err)
	}
	return candidates, nil
}

func firstHeldCandidate(candidates []attributionCandidate) int {
	return slices.IndexFunc(candidates, func(candidate attributionCandidate) bool { return candidate.held })
}

const AttributionResolveBatch = 1000

type PullRequestKey struct {
	Repo   string
	Number int
}

type ResolvedCandidate struct {
	Key, Project, Owned string
	OwnedHere, TooDeep  bool
}

func (a *Attributor) ResolvedCandidates(ctx context.Context, q store.Queryer, pulls []PullRequestKey) (map[PullRequestKey][]ResolvedCandidate, error) {
	resolved := map[PullRequestKey][]ResolvedCandidate{}
	if len(pulls) == 0 {
		return resolved, nil
	}
	repos, numbers := make([]string, 0, len(pulls)), make([]int32, 0, len(pulls))
	named := make(map[PullRequestKey]bool, len(pulls))
	for _, pull := range pulls {
		if !named[pull] {
			named[pull] = true
			repos, numbers = append(repos, pull.Repo), append(numbers, int32(pull.Number))
		}
	}
	rows, err := q.Query(ctx, a.resolvedQuery, repos, numbers)
	if err != nil {
		return nil, fmt.Errorf("read the candidates of %d stored pull requests: %w", len(repos), err)
	}
	defer rows.Close()
	for rows.Next() {
		var pull PullRequestKey
		var key, project *string
		var candidate ResolvedCandidate
		if err := rows.Scan(&pull.Repo, &pull.Number, &key, &project, &candidate.Owned, &candidate.OwnedHere, &candidate.TooDeep); err != nil {
			return nil, fmt.Errorf("read the candidates of %d stored pull requests: %w", len(repos), err)
		}
		if key == nil {
			resolved[pull] = nil
			continue
		}
		candidate.Key = *key
		if project != nil {
			candidate.Project = *project
		}
		resolved[pull] = append(resolved[pull], candidate)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the candidates of %d stored pull requests: %w", len(repos), err)
	}
	return resolved, nil
}
