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

// AttributionRuleVersion names the rule this build judges a pull request by: the first source, of
// the five above, that names an issue as above, and of that source's issues the first whose issue
// resolves to the repository the pull request is in. pull_request_heads.attribution_rule records
// the rule that last judged a row, and the reconcile re-judges an open or merged row once when the
// rule that judged it is older than this one (ListStalePullRequestHeads, pull_request_heads.go).
// 0 is what a row written before that column has: the rule that took the first candidate
// outright, whatever repository its issue resolved to. 1 held every candidate to the pull request's
// repository and ranked the title and the body first. 2 is the order above, with the two links and
// the head branch over the title and the body. 6 is the rule of 2, with each merged row's merge
// commit and merge time stored: raising it offers each merged row stored before once more, and
// that refresh stores both from GitHub's answer (RefreshPullRequestHead, headRow). It is 6, not 3,
// because cybermonklabs/legion#4230 numbers its own rules 3 to 5.
// 8 is the rule of 6 with a tie between candidates broken by issue key in byte order
// (collate "C"). It is 8, not 7, because cybermonklabs/legion#4230 numbers its own rule 7.
// 10 is the rule of 8 with the walk stopped at the first source that names an issue (above): where
// that source names no issue of the pull request's repository, nobody is credited rather than an
// issue a later source names, and the commit messages are read only where no earlier source names
// an issue; a `Dispatch:` trailer line ranks above every key its own source only mentions. It is
// 10, not 9, because cybermonklabs/legion#4230 numbers its own rule 9.
// 12 is the rule of 10 with a cited GitHub issue whose linking issue resolves to another
// repository, or to none, no candidate, so the walk goes on to the branch and the trailers: under
// 10 an edit that added a bare #N such an issue links moved a pull request to nobody. It is 12,
// not 11, because cybermonklabs/legion#4230 numbers its own rule 11.
// 14 is the rule of 12 with commit trailers above title and body mentions: quoted evidence in a
// body must not outrank a commit's own statement of its issue.
// 16 is the rule of 14 with one answer for a key that names no issue and a key of an issue of
// another repository: a branch's or a mention's key of such an issue is no candidate, so the walk
// goes on past it, and a trailer's key that names no issue is one, so the walk stops there and
// credits nobody. It is 16, not 15, because cybermonklabs/legion#4230 numbers its own rules odd.
// 18 is the rule of 16 with a title that names exactly one issue of the pull request's repository
// above the body's and the commits' trailers (rankSingleTitle).
// 20 is the rule of 18 with a pull request's whole history read where GitHub cuts its commit list
// at 250 (fetchCommitMessagesWithToken). The commit keys a row stores (attribution_commit_keys,
// UpsertPullRequestHead) are read under 20, so a later raise that changes how commit keys are read
// clears them in its migration. It is 20, not 19, for the reason 16 is not 15.
// 22 is the rule of 20 with a pull request whose head is another repository's held to that
// repository, known by its GitHub id: its title and body are no source, its issue must resolve to
// the head's repository, and no commit is read where no issue can; raising it offers each open or
// merged row once, and that refresh stores its head repository and id (pull_request_heads.head_repo,
// head_repo_id). It is 22, not 21, for the reason 16 is not 15.
//
// Raising this is how a later change to the attribution, or to what a merged row stores, reaches
// the rows already stored. Nothing else revisits every one — the reconcile reads an open or merged
// row a read has stamped again only when a write leaves it unread (ListStalePullRequestHeads), a
// merged row is written once more at most, and the walk of the stored rows (AttributePullRequests)
// judges only the delivery population's merged pull requests, from their stored inputs — so a
// change made without raising it leaves every other pull request judged before it by the rule of
// its day until its next event, and a merged one for good.
//
// A change that alters the keys a merged row stores (what attributionInputsFrom takes from the
// title, body, branch and commits) must also mark those stored inputs unread, as migration
// 20261128154633 did for the trailer keys and 20261215043907 for the head repository
// (attributionInputsUnread). Without that, the head pass reads the head row under the new rule and
// moves it, with its events, and the walk then judges the old stored keys and moves it back, with
// its own; the head row now carries the new rule, so nothing reads it again.
const AttributionRuleVersion = 22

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

// AttributionInputs is what the attribution reads from GitHub, as stored on the pull request's
// row: the issue keys its title and body name, the GitHub issue URLs its body cites, the keys its
// head branch names and the keys its commit messages name, each deduplicated in first-seen order,
//
// HeadRepo is the repository GitHub named for the head branch at the same read, "" where it named
// none (a deleted fork), and nil where it was not read: attributionInputsFrom leaves it nil, and
// the two writers of a delivery row's inputs set it from their read (completePullRequest,
// readAttributionInputs). The walk of the stored rows holds a pull request whose head is in
// another repository to nobody by it, as a read of GitHub does (headInOwnRepository,
// AttributePullRequests).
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

// HeldTo is in with TitleKeys, TitleOnlyKeys, CitedIssues and BodyTrailerKeys empty: a fork's
// pull request's inputs, whose title and body are no source (F2), as headIdentity's fork answer
// says.
func (in AttributionInputs) HeldTo() AttributionInputs {
	in.TitleKeys, in.TitleOnlyKeys, in.CitedIssues, in.BodyTrailerKeys = []string{}, []string{}, []string{}, []string{}
	return in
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

// historyKeys is the commit keys of a stored row's whole read (storedHistory.keysFor), which stand
// in for the commit messages where no messages were read (readCommitPulls, headStandIn). Nil
// wherever messages were read or no keys stand in.
type attributionFacts struct {
	Repo           string
	URL            string
	Title          string
	Body           string
	HeadRef        string
	CommitMessages []string
	historyKeys    *commitKeys
	// keptIssue is the issue a fork's pull request keeps while it names it, and forkGuard that the
	// head is a fork's whose issue no kept issue holds, so no commit is read where no issue can
	// resolve to Repo (headIdentity, heldFacts).
	keptIssue string
	forkGuard bool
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
	mentions, trailers := uniqueKeys(facts.CommitMessages...), commitTrailerKeys(facts.CommitMessages)
	if facts.CommitMessages == nil && facts.historyKeys != nil {
		mentions, trailers = facts.historyKeys.mentions, facts.historyKeys.trailers
	}
	titleAndBody := distinct.New()
	titleAndBody.Add(issueKeyCandidate.FindAllString(facts.Title, -1)...)
	titleOnly := titleAndBody.List()
	titleAndBody.Add(issueKeyCandidate.FindAllString(facts.Body, -1)...)
	return AttributionInputs{
		TitleOnlyKeys:     titleOnly,
		TitleKeys:         titleAndBody.List(),
		CitedIssues:       citedIssues(facts.Repo, citebody.New(facts.Body, nil)),
		BranchKeys:        uniqueKeys(strings.ToUpper(facts.HeadRef)),
		CommitKeys:        mentions,
		BodyTrailerKeys:   trailerKeys(facts.Body),
		CommitTrailerKeys: trailers,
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
	// Held is the repository a candidate's issue must resolve to, and Kept the issue a fork's
	// pull request keeps while it names it (headIdentity's heldName and keptIssue): a candidate is
	// held where its issue resolves to Held or is Kept ("picked candidate held", planB-tables.md).
	Held, Kept string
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
			select distinct ` + c.Repo + ` as pr_repo, ` + c.Number + ` as pr_number, ` + c.Held + ` as held_name,
				` + c.Kept + ` as kept_issue, u.n, l.issue_key as key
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
		where ` + attributionHeldBy("c.held_name", "c.key", "c.kept_issue") + `
		group by c.pr_repo, c.pr_number
	)`
}

func attributionKeysHeld(c attributionColumns) string {
	return `keys_held as materialized (
		with recursive named as (
			select distinct ` + c.Repo + ` as pr_repo, ` + c.Number + ` as pr_number, ` + c.Held + ` as held_name,
				` + c.Kept + ` as kept_issue, u.key
			from ` + c.From + ` unnest(` + c.BranchKeys + ` || ` + c.TitleKeys + ` || ` + c.CommitKeys + `) u(key)
		), subjects as (select distinct key from named), ` + refs.IssueRepoTerms + `
		select n.pr_repo, n.pr_number, pg_catalog.array_agg(n.key) as keys
		from named n
			join issues i on i.key = n.key
			` + refs.IssueRepoJoin + `
		where ` + attributionHeldBy("n.held_name", "n.key", "n.kept_issue") + `
		group by n.pr_repo, n.pr_number
	)`
}

func attributionHeld(repo string) string {
	return `coalesce(not ` + refs.IssueRepoTooDeep +
		` and lower(` + refs.IssueRepoResolved + `) = lower(` + repo + `), false)`
}

// attributionHeldBy is "picked candidate held" (planB-tables.md, "The identity function"): the
// candidate key's issue resolves to held, or key is kept, the issue a fork's pull request keeps.
func attributionHeldBy(held, key, kept string) string {
	return `(` + attributionHeld(held) + ` or coalesce(` + key + ` = ` + kept + `, false))`
}

var attributionOneColumns = attributionColumns{
	URL: "$1", TitleKeys: "$2::text[]", CitedIssues: "$3::text[]",
	BranchKeys: "$4::text[]", CommitKeys: "$5::text[]",
	BodyTrailerKeys: "$7::text[]", CommitTrailerKeys: "$8::text[]",
	TitleOnlyKeys: "$9::text[]",
	Repo:          attributionOneRepo, Number: "0", Held: attributionOneRepo, Kept: "nullif($10::text, '')",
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
select c.key, c.source, c.rank, c.n, ` + attributionHeldBy(attributionOneRepo, "c.key", "nullif($10::text, '')") + ` as held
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
	Repo:          "src.repo", Number: "src.number", From: "batch src cross join lateral", Held: "src.held_name", Kept: "src.kept_issue",
	CitedKeys: "h.keys", CitedNs: "h.ns", HeldKeys: "k.keys",
}

func attributionRowTerms() string {
	return attributionCitedHeld(attributionRowColumns) + `, ` + attributionKeysHeld(attributionRowColumns) + `, candidates as (
			select src.repo as pr_repo, src.number as pr_number, src.held_name, src.kept_issue, f.key, f.source, f.rank, f.n
			from batch src
			left join cited_held h on h.pr_repo = src.repo and h.pr_number = src.number
			left join keys_held k on k.pr_repo = src.repo and k.pr_number = src.number
			left join lateral (` + attributionCandidates(attributionRowColumns) + `) f on true
		), ` + attributionSubjects + `, ` + refs.IssueRepoTerms
}

// attributionBatchInputsQuery is the first of the stored pass's two statements (the tables'
// "Sites" row attributionBatchQuery): the batch's delivery rows, as the pass orders them, each with
// the identity function's stored inputs of the head row it follows, so the pass calls headIdentity
// (source storedPass) on each in Go.
func attributionBatchInputsQuery() string {
	return `
		select pr.repo, pr.number, pr.attribution_head_repo, h.repo is not null,
			coalesce(nullif(h.head_repo, ''), nullif(h.read_via, ''), ''), coalesce(h.read_via, ''), coalesce(h.head_repo_id, 0),
			coalesce(h.issue_key, '')
		from (
			select repo, number, attribution_head_repo, attribution_checked_at from delivery_pull_requests
			where attribution_title_keys is not null
			order by attribution_checked_at nulls first, repo, number
			limit $1
		) pr
		left join lateral (
			select h.repo, h.head_repo, h.read_via, h.head_repo_id, h.issue_key from pull_request_heads h
			where lower(h.repo) = lower(pr.repo) and h.number = pr.number
			order by ` + spellingOrder("h.repo", "pr.repo") + ` limit 1
		) h on true
		order by pr.attribution_checked_at nulls first, pr.repo, pr.number`
}

// attributionBatchQuery judges the batch the first statement read, given as arrays of its rows'
// keys and headIdentity's answers for each (held name, kept issue, fork): a fork row's title,
// title-only, cited and body-trailer inputs are empty (F2), and a candidate is held where its issue
// resolves to the held name or is the kept issue.
func attributionBatchQuery() string {
	return `
		with recursive given as (
			select * from unnest($1::text[], $2::int[], $3::text[], $4::text[], $5::boolean[])
				as g(repo, number, held_name, kept_issue, fork)
		), batch as (
			select pr.repo, pr.number, pr.url, pr.issue_key, pr.updated_at,
				case when g.fork then '{}'::text[] else pr.attribution_title_keys end as attribution_title_keys,
				case when g.fork then '{}'::text[] else pr.attribution_cited_issues end as attribution_cited_issues,
				pr.attribution_branch_keys, pr.attribution_commit_keys,
				case when g.fork then '{}'::text[] else pr.attribution_body_trailer_keys end as attribution_body_trailer_keys,
				pr.attribution_commit_trailer_keys, pr.attribution_head_repo,
				case when g.fork then '{}'::text[] else pr.attribution_title_only_keys end as attribution_title_only_keys,
				` + attributionInputsUnread + ` as unread, g.held_name, nullif(g.kept_issue, '') as kept_issue
			from given g join delivery_pull_requests pr on pr.repo = g.repo and pr.number = g.number
			where pr.attribution_title_keys is not null
		), ` + attributionRowTerms() + `, judged as (
			select c.pr_repo, c.pr_number, c.key, c.source, c.rank, c.n, ` + attributionHeldBy("c.held_name", "c.key", "c.kept_issue") + ` as held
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
				pr.attribution_commit_trailer_keys, pr.attribution_title_only_keys, pr.repo as held_name, null::text as kept_issue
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

// Attributor attributes pull requests to issues, writes the pull_request_heads rows, reads the
// heads an issue's results are compared with, its linked pull requests' included
// (linked_pull_requests.go), and loads the merge window's snapshot (LoadWindowSnapshot).
// NewAttributor builds its statements once. cmd/dispatch's main builds one Attributor and gives
// it to the delivery reconcile (NewReconcile), the intakes (StartIntakes) and the merge window
// (WindowReconcile.WithHeads, and its evaluator's LoadWindowSnapshot). The API builds its own
// (api.NewDeps). mergeWindow is the repositories the merge window runs for (WithMergeWindow),
// none by default, approvalCheck the window's approval check (WithApprovalCheck), none by
// default, waits the clock its own reads wait on between a page's tries (WithPageWaits), the
// real clock by default, and histories the process's memo of whole histories
// (WithCommitHistories), none by default.
type Attributor struct {
	mergeWindow        []string
	mergeBotClaims     []string
	approvalCheck      mergewindow.ApprovalCheck
	mergeableReadSince time.Time
	candidatesQuery    string
	batchInputsQuery   string
	batchQuery         string
	resolvedQuery      string
	headQuery          string
	windowQuery        string
	windowClaimsQuery  string
	mergeInRead        headsStatement
	waits              pageClock
	histories          *CommitHistories
}

// NewAttributor is an Attributor with its statements built, whose own reads wait on the real clock.
func NewAttributor() *Attributor {
	return &Attributor{
		candidatesQuery:   attributionCandidatesQuery(),
		batchInputsQuery:  attributionBatchInputsQuery(),
		batchQuery:        attributionBatchQuery(),
		resolvedQuery:     resolvedCandidatesQuery(),
		headQuery:         headAttributedQuery(),
		windowQuery:       windowPullRequestsQuery("case when h.issue_key is null then merge_bot_linked_issue(h.url) end", false),
		windowClaimsQuery: windowPullRequestsQuery("null::text", true),
		mergeInRead:       mergeInRead(),
		waits:             clock.Real(),
	}
}

// WithMergeWindow gives a the repositories the merge window runs for: the boot's
// DISPATCH_MERGE_WINDOW_REPOS, each `owner/name` lowercased, where the window runs, and none where
// it does not. They are the one list that says which open pull requests a link change owes the
// window a read of (QueueLinkedReads), so the API's Attributor and the process's own are given the
// same list (cmd/dispatch's main, api.NewDeps). It answers a.
func (a *Attributor) WithMergeWindow(repos []string) *Attributor {
	a.mergeWindow = slices.Clone(repos)
	return a
}

// WithMergeBotClaims gives the repositories where the window needs the current pull request body.
func (a *Attributor) WithMergeBotClaims(repos []string) *Attributor {
	a.mergeBotClaims = slices.Clone(repos)
	return a
}

func (a *Attributor) readsMergeBotClaims(repo string) bool {
	return slices.ContainsFunc(a.mergeBotClaims, func(configured string) bool { return strings.EqualFold(configured, repo) })
}

// WithPageWaits makes the reads a caller makes through a itself, which hold no pass's or intake's
// clock (ReadCommitPulls, ReadPullRequestHead, RefreshPullRequestHead and FreshPullRequestHead),
// wait on waits rather than on the real clock NewAttributor gives a. Only a test gives it one, a
// fake (clocktest.Fake) it moves past each wait, so a results read whose GitHub answers 502 spends
// its tries rather than their seconds; the waits themselves are held by delivery's own tests
// (askGitHubPage). waits is a clock, never nil. It answers a.
func (a *Attributor) WithPageWaits(waits pageClock) *Attributor {
	a.waits = waits
	return a
}

// WithCommitHistories gives a the process's memo of whole histories (CommitHistories). With none,
// as NewAttributor leaves it, no memo of whole histories answers a's reads. It answers a.
func (a *Attributor) WithCommitHistories(histories *CommitHistories) *Attributor {
	a.histories = histories
	return a
}

// WithApprovalCheck gives a the merge window's approval check: the boot's
// DISPATCH_MERGE_WINDOW_APPROVAL_CHECK and DISPATCH_MERGE_WINDOW_APPROVAL_APP_ID where the window
// runs, and none where it does not. The window's snapshot reads each pull request's approval by it
// in a repository whose rules require it (LoadWindowSnapshot), and the intake asks the window's
// reconcile for a read of it where a settlement names a run of it (Intake.route,
// recordWindowChecks). It answers a.
func (a *Attributor) WithApprovalCheck(check mergewindow.ApprovalCheck) *Attributor {
	a.approvalCheck = check
	return a
}

// WithMergeableReadSince makes evaluator snapshots require an affirmative mergeability read
// begun at or after this process's database-clock start. Zero leaves ordinary readers unchanged.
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

// resolveAttributionCandidates' heldName and keptIssue are headIdentity's: a candidate is held where
// its issue resolves to heldName or is keptIssue ("" for none).
func (a *Attributor) resolveAttributionCandidates(ctx context.Context, db store.Queryer, heldName, keptIssue, url string, inputs AttributionInputs) ([]attributionCandidate, error) {
	rows, err := db.Query(ctx, a.candidatesQuery,
		url, inputs.TitleKeys, inputs.CitedIssues, inputs.BranchKeys, inputs.CommitKeys, heldName,
		inputs.BodyTrailerKeys, inputs.CommitTrailerKeys, inputs.TitleOnlyKeys, keptIssue)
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

// AttributionResolveBatch is how many stored rows one reconcile pass resolves again
// (AttributePullRequests): a 28-day population is about 4,000 rows, so a pass costs a bounded
// few milliseconds however large the table grows, and the walk comes round to every row in a
// handful of passes at today's size.
const AttributionResolveBatch = 1000

// PullRequestKey names one stored pull request: its repository and its number.
type PullRequestKey struct {
	Repo   string
	Number int
}

// ResolvedCandidate is one issue a stored pull request's sources name, as ResolvedCandidates
// answers it: the issue's key and its project ("" where no issue row holds the key); the
// repository the issue's own chain names (repo.owned of refs.IssueRepoTerms: itself or the
// nearest ancestor of its project that names one), as it is stored, "" where none does,
// so the issue resolves to its project's default repository; whether that repository is the pull
// request's, as attributionHeld compares them; and whether the chain's walk ran out of depth,
// which every reader of a resolved repository refuses.
type ResolvedCandidate struct {
	Key, Project, Owned string
	OwnedHere, TooDeep  bool
}

// ResolvedCandidates reads through q, from the database alone, the ranked candidates of each of
// pulls whose attribution inputs are stored (resolvedCandidatesQuery), by pull request: every
// candidate the first of its sources that names an issue names, best first, with what its holding
// is made of (ResolvedCandidate). A pull request whose inputs name no issue has no candidate, and
// one whose inputs are not stored, or that no row holds, is not in the answer.
// AttributePullRequests picks an issue using the project's current default repository.
// ResolvedCandidates returns the information a caller needs to make the pick against a different
// set of project defaults, without rewriting stored attribution. A citation and a branch's or a
// mention's key are held before the first source is chosen, by the current defaults
// (attributionCitedHeld, attributionKeysHeld), so that pick is the caller's for the links and the
// trailers' keys alone. One statement, whatever the number of pull requests: one walk resolves
// every candidate's issue together, as the batch's does.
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
