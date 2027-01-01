package delivery

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/attributiontext"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/distinct"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// AttributionRuleVersion names the rule this build judges a pull request by: the first source, of
// the five above, that names an issue as above, and of that source's issues the first that is held
// for the repository the pull request is in (attributionCandidateHeld). pull_request_heads.attribution_rule records
// the rule that last judged a row. Rule-based GitHub reads use AttributionGitHubReadRule
// (ListStalePullRequestHeads, listDueParentPullRequests).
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
//
// A change that alters the keys a merged row stores (what attributionInputsFrom takes from the
// title, body, branch and commits) must also mark those stored inputs unread, as migration
// 20261128154633 did for the trailer keys and 20261215043907 for the head repository
// (attributionInputsUnread). Without that, the head pass reads the head row under the new rule and
// moves it, with its events, and the walk then judges the old stored keys and moves it back, with
// its own; the head row now carries the new rule, so nothing reads it again.
// Two other stores of such inputs record the parser that read them instead, attributiontext.Version, and
// read as none at another: the commit keys a head write stores (pull_request_heads.commit_keys and
// commit_trailer_keys beside commit_keys_version, storedCommitKeys), and the body inputs a
// listener carries in a cut envelope (`body_inputs`, attributiontext.ParseBodyInputs). The digest of a
// read's other inputs (read_inputs_digest, readInputsDigest) folds the version in, so a digest of
// another version equals no event's. A change to the parser's readings raises attributiontext.Version, and those
// inputs are read again from GitHub rather than judged by this rule.
// Rule 20 also refreshes stored pull requests to collect the repository and pull request IDs, and
// holds an issue only for the GitHub repository id its project recorded (attributionHeld).
// 22 is the rule of 20 with the head branch's one key, the title's one key, and an issue's exact
// external link to the pull request, held by any repository id the issue's project recorded, not
// only the id of the repository the issue resolves to (attributionProjectHeld): an issue's
// repository is often only its project's default, and one issue's work spans its project's
// repositories, so the key a branch or a title names wins over a key that only the body or a commit
// names. A branch that names two such keys is held as under 20. A key of an issue whose project
// recorded no such id or names its repository no more, and a private project's key where a public
// merge window check shows the pull request, still answer as a key that names no issue (rule 16).
// An issue its project holds this way is kept for an unknown id of its own repository only while a
// trailer, a mention or a citation names it (storedIssueUnidentified). It is 22, not 21, because
// cybermonklabs/legion#4230 numbers its own rules odd.
// 23 is the rule of 22 with a pull request whose head is another repository's held to that
// repository, known by its GitHub id: its title and body are no source, its issue must be held for
// the head's repository (attributionCandidateHeld), and no commit is read where no issue can; a parent's pull request is
// keyed under the parent whether or not the App is installed on it. It applies to new observations
// and to the delivery pass that judges merged rows from stored inputs (AttributePullRequests).
// The head reconcile can also stamp an already-judged same-repository row from stored evidence
// (settleSameRepositoryHeads).
// It is 23, not 24: cybermonklabs/legion#4230, whose rules are odd, closed unmerged.
//
// A pull request with its head in its own repository keeps its existing issue while either
// repository id is unknown: the pull request's or the one recorded by the issue's project.
// Dispatch learns each id from a read of its own, so applying a verdict reached before both are
// known would take the issue from a merged pull request that no later event restores.
// The issue is only kept, never given: a pull request credited to nobody stays so until its ids
// hold an issue. A row whose ids stay unknown, as one written before Dispatch kept them, keeps its
// issue by its name alone. A results read that crosses names takes no row without an id (api/core's
// mergedIn, workflowstore's sameRepository), and one that does not takes its walk's rows by name, as
// main does, so neither tells a repository that took the name from the one that had it by such a row. The rule a head write stores follows from the issue the row ends with
// (PullRequestHead.attributionRules), since a write that did not read every source keeps the row's.
// A row that keeps an issue this way stores attributionRuleUnidentified. A row that ends with no
// issue and that an id recorded later could credit stores attributionRuleUncredited: it names an
// issue key, or no project had recorded its repository's id, so its commits were not read. The
// reconcile judges each again once the id is recorded (ListStalePullRequestHeads).
// attributionRuleUnidentified on a row with no issue waits for nothing: the row owes a read.
//
// An id counts as recorded after the row's last read by facts_at and not by checked_at, which a read
// that GitHub did not answer moves too, and with a minute to spare (headAwaitsRepositoryID): an id's
// record can commit while a read is judged without it, and the database's clock stamps the id while
// the server's stamps the read.
//
// A stored issue is kept only for the pull request it was given to (anotherPullRequest): a
// repository that takes the name of another gives its pull requests the other's numbers. The write
// compares the id that it names, also where the row stores none, as for a merge without its commit.
// The issue is read before the ids that judge it (headAttribution), so an id recorded between the two
// credits the issue at once or leaves it kept and the row due, where the other order would miss it.
const AttributionRuleVersion = 23

// AttributionGitHubReadRule is the oldest rule whose rows owe no GitHub read for a raised rule:
// a row judged by an older rule is read again (ListStalePullRequestHeads, listDueParentPullRequests,
// the task pull reads and the merge time fill), and a row at this rule is stamped under
// AttributionRuleVersion from its stored inputs where they settle it (settleSameRepositoryHeads).
const AttributionGitHubReadRule = 22

const (
	attributionRuleUnidentified = 0
	attributionRuleUncredited   = -1
)

type attributionSource string

const (
	sourceTitleBody       attributionSource = "title_body"
	sourceExternalLink    attributionSource = "external_link"
	sourceTaskBinding     attributionSource = "task_binding"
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

const rankTaskBinding = -1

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
	pull              PullRequestKey
	ids               pullIdentity
}

// pullIdentity is GitHub's ids of a pull request as the read or envelope gave them, zero where it
// gave none. They outlive a rename of the repository, so a task binding follows the pull request
// by them to a name it was not bound under (attributionBindings).
//
// heldToHead marks a pull request whose credit is held to its head repository. headRepositoryID
// then holds GitHub's ID of that repository, or 0 when GitHub supplied none.
type pullIdentity struct {
	repositoryID, pullID int64
	heldToHead           bool
	headRepositoryID     int64
}

// heldID is the repository id attributionHeld holds the pull request by: its head repository's
// where it is held to its head repository, 0 (holding nothing) where the read named no id of the
// head, and its own repository's otherwise.
func (p pullIdentity) heldID() int64 {
	if p.heldToHead {
		return p.headRepositoryID
	}
	return p.repositoryID
}

// storedHeldID is what pull_request_heads.held_repository_id stores of p (PullRequestHead.
// HeldRepositoryID): the head repository's id where the pull request is held to its head
// repository, and 0, stored as null, otherwise, so the pass over stored rows reads the row's own
// pull_repository_id for it (attributionRowColumns).
func (p pullIdentity) storedHeldID() int64 {
	if p.heldToHead {
		return p.headRepositoryID
	}
	return 0
}

// HeldTo is in with TitleKeys, TitleOnlyKeys, CitedIssues and BodyTrailerKeys empty: a fork's
// pull request's inputs, whose title and body are no source (F2), as headIdentity's fork answer
// says.
func (in AttributionInputs) HeldTo() AttributionInputs {
	in.TitleKeys, in.TitleOnlyKeys, in.CitedIssues, in.BodyTrailerKeys = []string{}, []string{}, []string{}, []string{}
	return in
}

func commitTrailerKeys(messages []string) []string {
	belows := make([]string, len(messages))
	for i, message := range messages {
		_, belows[i], _ = strings.Cut(message, "\n")
	}
	return attributiontext.TrailerKeys(belows...)
}

type attributionFacts struct {
	Repo           string
	URL            string
	Title          string
	Body           string
	HeadRef        string
	CommitMessages []string
	body           *attributiontext.BodyInputs
	commits        *commitKeys
	pull           PullRequestKey
	row            PullRequestKey
	ids            pullIdentity
}

type commitKeys struct {
	keys, trailerKeys []string
}

// checkRepo is the repository whose merge window check shows the pull request of f, its head row's
// (attributionColumns.CheckRepo), and f's own where f names no row.
func (f *attributionFacts) checkRepo() string {
	return cmp.Or(f.row.Repo, f.Repo)
}

func (f *attributionFacts) bodyInputs() attributiontext.BodyInputs {
	if f.body != nil {
		return *f.body
	}
	return attributiontext.ReadBody(f.Repo, f.Body)
}

func (f *attributionFacts) bodyTrailerLines() []string {
	if f.body != nil {
		return f.body.Trailers
	}
	return attributiontext.TrailerLines(f.Body)
}

func attributionInputsFrom(facts attributionFacts) AttributionInputs {
	body := facts.bodyInputs()
	titleAndBody := distinct.New()
	titleAndBody.Add(attributiontext.Keys(facts.Title)...)
	titleAndBody.Add(body.Keys...)
	inputs := AttributionInputs{
		TitleOnlyKeys:     attributiontext.Keys(facts.Title),
		TitleKeys:         titleAndBody.List(),
		CitedIssues:       body.Cites,
		BranchKeys:        attributiontext.Keys(strings.ToUpper(facts.HeadRef)),
		CommitKeys:        attributiontext.Keys(facts.CommitMessages...),
		BodyTrailerKeys:   attributiontext.TrailerKeys(body.Trailers...),
		CommitTrailerKeys: commitTrailerKeys(facts.CommitMessages),
		pull:              facts.pull,
		ids:               facts.ids,
	}
	if facts.commits != nil {
		inputs.CommitKeys, inputs.CommitTrailerKeys = facts.commits.keys, facts.commits.trailerKeys
	}
	return inputs
}

func (i AttributionInputs) nameAnIssue() bool {
	return len(i.TitleKeys)+len(i.BranchKeys)+len(i.BodyTrailerKeys)+len(i.CitedIssues)+len(i.CommitKeys)+len(i.CommitTrailerKeys) > 0
}

func readInputsDigest(inputs AttributionInputs) string {
	encoded, _ := json.Marshal(struct {
		Version                                                 int
		TitleOnly, TitleAndBody, Cited, Branch, BodyTrailerKeys []string
	}{attributiontext.Version, inputs.TitleOnlyKeys, inputs.TitleKeys, inputs.CitedIssues, inputs.BranchKeys, inputs.BodyTrailerKeys})
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:])
}

type attributionColumns struct {
	URL, TitleKeys, CitedIssues, BranchKeys, CommitKeys, BodyTrailerKeys, CommitTrailerKeys string
	TitleOnlyKeys                                                                           string

	Repo, Number, From, CitedKeys, CitedNs, HeldKeys string
	// DeclaredKeys is the keys of HeldKeys and the keys held by any repository id their issue's
	// project recorded (attributionKeysHeld, attributionProjectHeld): the head branch and the title
	// read it, the mentions HeldKeys alone.
	DeclaredKeys string
	// PullID and RepositoryID are GitHub's ids of the pull request, 0 where none is known: a task
	// binding names its pull request by them (attributionBindings). HeldRepositoryID is the
	// repository id attributionHeld holds the pull request by (pullIdentity.heldID): its head
	// repository's for a pull request held to its head repository, else RepositoryID.
	PullID, RepositoryID, HeldRepositoryID string
	// CheckRepo is the repository whose merge window check shows the pull request, its head row's:
	// the privacy gate of the project hold reads it (attributionProjectHeld). It is Repo but for a
	// parent's pull request read through the fork its head is in, which is named under the fork and
	// held by the fork's id (HeldRepositoryID) while the parent's check shows its row.
	CheckRepo string
}

const attributionCandidateBound = 25

func attributionCandidates(c attributionColumns) string {
	return `select s.key, s.source, s.rank, s.n from (
	select u.key, u.source, u.rank, u.n, u.rank = min(u.rank) over () as first_source from (
		` + attributionBindings(c) + `
		union all
		select l.issue_key as key, '` + string(sourceExternalLink) + `' as source, ` + strconv.Itoa(rankExternalLink) + ` as rank, 0 as n
			from issue_external_links l where lower(l.url) = any(array[lower(` + c.URL + `)])
		union all
		select k.key, '` + string(sourceGitHubIssueLink) + `', ` + strconv.Itoa(rankCitedIssue) + `, k.n
			from unnest(` + c.CitedKeys + `, ` + c.CitedNs + `) k(key, n)
		union all
		select b.key, '` + string(sourceBranch) + `', ` + strconv.Itoa(rankBranch) + `, b.n
			from unnest(` + c.BranchKeys + `) with ordinality b(key, n) where b.key = any(case
				when (select count(distinct d.key) from unnest(` + c.BranchKeys + `) d(key) where d.key = any(` + c.DeclaredKeys + `)) = 1
				then ` + c.DeclaredKeys + ` else ` + c.HeldKeys + ` end)
		union all
		select t.key, '` + string(sourceTitleBody) + `', ` + strconv.Itoa(rankSingleTitle) + `, 1
			from (select coalesce(
				(select min(d.key) from unnest(` + c.TitleOnlyKeys + `) d(key) where d.key = any(` + c.DeclaredKeys + `) having count(*) = 1),
				(select min(h.key) from unnest(` + c.TitleOnlyKeys + `) h(key) where h.key = any(` + c.HeldKeys + `) having count(*) = 1)) as key) t
			where t.key is not null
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

// attributionBindings is the task binding's source. A binding names a pull request through GitHub's
// immutable ids alone (R34): the stored head its binding credited, under the binding's name, holds
// the pull request's id, and no other repository id where both are known. A name names nothing, so
// the same name with other ids, or a stored head holding none, is no match; a rename keeps both
// ids, so it keeps the binding. An id that reaches bindings of two issues names neither.
func attributionBindings(c attributionColumns) string {
	source := `'` + string(sourceTaskBinding) + `'`
	return `select min(d.issue_key) as key, ` + source + ` as source, ` + strconv.Itoa(rankTaskBinding) + ` as rank, 0 as n
		from (
			select distinct b.issue_key from workflow_task_pull_requests b
				join pull_request_heads o on lower(o.repo) = b.repo and o.number = b.number
			where ` + c.PullID + ` > 0 and o.pull_request_id = ` + c.PullID + `
				and o.attribution_source = ` + source + ` and o.issue_key = b.issue_key
				and not (` + c.RepositoryID + ` > 0 and coalesce(o.pull_repository_id, 0) > 0
					and o.pull_repository_id <> ` + c.RepositoryID + `)
		) d having count(*) = 1`
}

func attributionCitedHeld(c attributionColumns) string {
	return `cited_held as materialized (
		with recursive cited as (
			select distinct ` + c.Repo + ` as pr_repo, ` + c.Number + ` as pr_number, ` + c.HeldRepositoryID + ` as pr_repo_id, u.n, l.issue_key as key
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
		where ` + attributionHeld("c.pr_repo", "c.pr_repo_id") + `
		group by c.pr_repo, c.pr_number
	)`
}

// attributionKeysHeld is each pull request's named keys whose issue holds it: keys, by the repository
// the issue resolves to (attributionHeld), which every key source reads, and declared, by that or by
// any repository id the issue's project recorded (attributionProjectHeld), which the head branch and
// the title read (attributionColumns.DeclaredKeys).
func attributionKeysHeld(c attributionColumns) string {
	held := attributionHeld("n.pr_repo", "n.pr_repo_id")
	return `keys_held as materialized (
		with recursive named as (
			select distinct ` + c.Repo + ` as pr_repo, ` + c.CheckRepo + ` as pr_check_repo, ` + c.Number + ` as pr_number, ` + c.HeldRepositoryID + ` as pr_repo_id, u.key
			from ` + c.From + ` unnest(` + c.BranchKeys + ` || ` + c.TitleKeys + ` || ` + c.CommitKeys + `) u(key)
		), subjects as (select distinct key from named), ` + refs.IssueRepoTerms + `, holding as (
			select n.pr_repo, n.pr_number, n.key, ` + held + ` as held
			from named n
				join issues i on i.key = n.key
				` + refs.IssueRepoJoin + `
			where ` + held + ` or ` + attributionProjectHeld("n.pr_check_repo", "n.pr_repo_id") + `
		)
		select h.pr_repo, h.pr_number, pg_catalog.array_agg(h.key) filter (where h.held) as keys,
			pg_catalog.array_agg(h.key) as declared
		from holding h
		group by h.pr_repo, h.pr_number
	)`
}

// attributionHeld holds an issue's key for a pull request by GitHub's repository id alone: the
// pull's held id (pullIdentity.heldID: its own repository's, or for a parent's pull request held to
// the fork its head is in, the head repository's) must be the one the issue's project recorded
// from a GitHub answer naming the repository the issue resolves to (project_repository_ids,
// recordProjectRepositoryIDs). A rename keeps the id, so it keeps the hold; a repository that
// reuses the name has another. A missing id on either side holds nothing, and the primary key
// leaves the project one id for the name.
func attributionHeld(_, repoID string) string {
	return `coalesce(not ` + refs.IssueRepoTooDeep + ` and ` + repoID + ` > 0 and ` + repoID + ` = (
		select b.repository_id from project_repository_ids b
		where b.project = i.project_key and b.repo = lower(` + refs.IssueRepoResolved + `)), false)`
}

func issueUnidentified(repoID string) string {
	return `(` + issueNamesRepository + ` and (` + repoID + ` <= 0 or ` + issueRepositoryIDUnrecorded + `))`
}

// storedIssueUnidentified is issueUnidentified for the issue a pull request is credited to, which
// the pull request keeps while it holds (AttributionRuleVersion). Where a public merge window check
// of repo, the repository whose check shows the pull request, would hide that issue
// (attributionPublicCheckHides), it keeps the issue only where storedID, the repository id the
// stored head row holds the pull request by, holds it by the issue's own repository
// (attributionHeld): that hold credits a private project's issue whatever the check, so a verdict
// with the id known would credit it again. A credit only the project hold gave is not kept there,
// since that hold refuses the key where the check is public: keeping it would show the check an
// issue the same check shows nothing of for a key that names no issue, also once the project names
// the repository no more (INFRA-6481). Where the issue's project records the pull request's
// repository id (attributionProjectRecords), the id still unknown, that of the issue's own
// repository, holds the issue only for a trailer, a mention or a citation: narrowKeys, the keys of
// the title's and body's mentions, of both trailers and of the commits, and citedURLs, the GitHub
// issues the body cites. An issue none of them names is judged by the verdict as it is. A branch, a
// title or a link that names another held issue replaces the issue whatever this answers
// (declaresIssue).
func storedIssueUnidentified(repo, repoID, storedID, narrowKeys, citedURLs string) string {
	return `(` + issueUnidentified(repoID) + ` and not (` + attributionPublicCheckHides(repo) + ` and not ` + attributionHeld("", storedID) + `)
		and (not ` + attributionProjectRecords(repoID) + ` or i.key = any(` + narrowKeys + `)
			or exists (select from issue_external_links l where l.issue_key = i.key
				and lower(l.url) = any(array(select lower(u.url) from unnest(` + citedURLs + `) u(url))))))`
}

var issueNamesRepository = `coalesce(not ` + refs.IssueRepoTooDeep + ` and ` + refs.IssueRepoResolved + ` is not null, false)`

var issueRepositoryIDUnrecorded = `not exists (select from project_repository_ids b
		where b.project = i.project_key and b.repo = lower(` + refs.IssueRepoResolved + `) and b.repository_id > 0)`

var issuesAwaitingRepositoryID = `subjects as (
		select distinct issue_key as key from pull_request_heads
		where state in ('open', 'merged') and attribution_rule = ` + strconv.Itoa(attributionRuleUnidentified) + ` and issue_key is not null
	), ` + refs.IssueRepoTerms + `, awaiting as (
		select i.key from issues i join subjects s on s.key = i.key ` + refs.IssueRepoJoin + `
		where ` + issueNamesRepository + ` and ` + issueRepositoryIDUnrecorded + `
	)`

var headAwaitsRepositoryID = `(attribution_rule = ` + strconv.Itoa(attributionRuleUnidentified) + ` and issue_key is not null and issue_key in (select key from awaiting)
	or attribution_rule = ` + strconv.Itoa(attributionRuleUncredited) + ` and issue_key is null and coalesce(held_repository_id, pull_repository_id) is not null and not exists (
		select from project_repository_ids b
		where b.repository_id = coalesce(held_repository_id, pull_repository_id)
			and coalesce(b.recorded_at > facts_at - interval '1 minute', true)))`

// attributionNamed holds a repository by its name alone, for links that attribute nothing.
func attributionNamed(repo string) string {
	return `coalesce(not ` + refs.IssueRepoTooDeep +
		` and lower(` + refs.IssueRepoResolved + `) = lower(` + repo + `), false)`
}

// attributionProjectHeld holds an issue's key for a pull request of repo whose held id
// (attributionHeld) is any repository id the issue's project recorded, whatever repository the
// issue resolves to, while the project still names the repository it recorded the id for: as its
// default repository or as an issue's own, which is how it came to record the id
// (recordProjectRepositoryIDs). So the hold tells a pull request's author nothing of a project that
// does not name the repository, or names it no more: a key of such a project's issue answers as a
// key that names no issue, as under attributionHeld.
//
// It holds no key of a private project's issue for a pull request of a merge window repository
// that no read found private: GitHub shows that repository's merge window check to anyone, and the
// check prints the same words for an issue of a private project as for no issue (rule 16,
// mergewindow readsAsNoPublicIssue), so a key the hold credits there would tell the author that the
// key names an issue. A merge window repository no read has recorded as private counts as public,
// as the check counts it.
func attributionProjectHeld(repo, repoID string) string {
	return `(` + attributionProjectRecords(repoID) + ` and not ` + attributionPublicCheckHides(repo) + `)`
}

// attributionProjectRecords answers whether the issue's project recorded repoID, a pull request's
// held id, for a repository it still names (attributionProjectHeld without its privacy gate).
func attributionProjectRecords(repoID string) string {
	return `coalesce(not ` + refs.IssueRepoTooDeep + ` and ` + repoID + ` > 0 and exists (
		select from project_repository_ids b where b.project = i.project_key and b.repository_id = ` + repoID + `
			and (exists (select from projects p where p.key = b.project and lower(p.default_repo) = b.repo)
				or exists (select from issues j where j.project_key = b.project and lower(j.repo) = b.repo))), false)`
}

// attributionPublicCheckHides answers whether a public merge window check of repo would show the
// issue as no issue: the issue's project is private and repo is a merge window repository that no
// read found private (attributionProjectHeld).
func attributionPublicCheckHides(repo string) string {
	return `(not exists (select from projects p where p.key = i.project_key and p.visibility <> 'private')
		and exists (select from merge_window_repositories w where lower(w.repo) = lower(` + repo + `) and w.private is not true))`
}

// declaresIssue answers whether picked, the held candidate a verdict credits, is an issue's exact
// external link, the head branch's key or the title's one key. Such a verdict is reached with the
// GitHub ids that hold its issue, so it replaces a stored issue that an unknown id would keep
// (storedIssueUnidentified): a key the branch or the title names wins over one only the body or a
// commit names (INFRA-6481).
func declaresIssue(picked *attributionCandidate) bool {
	return picked != nil && (picked.rank == rankExternalLink || picked.rank == rankBranch || picked.rank == rankSingleTitle)
}

// declaredRanks are the sources whose key attributionProjectHeld holds: an issue's exact external
// link to the pull request, the head branch and the title's single key. The other sources hold a key
// by the repository its issue resolves to alone.
var declaredRanks = strconv.Itoa(rankExternalLink) + `, ` + strconv.Itoa(rankBranch) + `, ` + strconv.Itoa(rankSingleTitle)

// attributionCandidateHeld holds every candidate, a task binding's included, by the repository id
// its issue's project recorded for the repository the issue resolves to (attributionHeld): a binding
// names its pull request by GitHub's ids, and those ids credit the bound issue only where the pull's
// repository is the project's own. A candidate of declaredRanks, rank being its rank's column, is
// held by any repository id its issue's project recorded too (attributionProjectHeld).
func attributionCandidateHeld(repo, repoID, rank string) string {
	return `(` + attributionHeld(repo, repoID) + ` or ` + rank + ` in (` + declaredRanks + `) and ` + attributionProjectHeld(repo, repoID) + `)`
}

// RepositoryIDHeld answers whether issue's project recorded repositoryID, GitHub's id of a pull
// request's repository, for the repository the issue resolves to, as attributionHeld holds it,
// and where it did not, why (unheldIdentityReasons). A plan binds a pull request to a task only
// under that match.
func RepositoryIDHeld(ctx context.Context, q store.Queryer, issue string, repositoryID int64) (bool, string, error) {
	var held bool
	err := q.QueryRow(ctx, `with recursive subjects as (select $1::text as key), `+refs.IssueRepoTerms+`
		select `+attributionHeld("", "$2::bigint")+` from issues i `+refs.IssueRepoJoin+` where i.key = $1`,
		issue, repositoryID).Scan(&held)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return false, "", fmt.Errorf("read whether %s's project recorded GitHub repository id %d: %w", issue, repositoryID, err)
	}
	if held {
		return true, "", nil
	}
	reasons, err := unheldIdentityReasons(ctx, q, repositoryID, []string{issue})
	if err != nil {
		return false, "", fmt.Errorf("read why %s's project holds no GitHub repository id %d: %w", issue, repositoryID, err)
	}
	return false, cmp.Or(reasons[issue], "the issue "+issue+" is not stored"), nil
}

// IssueRepositoryID is GitHub's id that issue's project recorded for the repository the issue
// resolves to (project_repository_ids, recordProjectRepositoryIDs), the id attributionHeld holds
// the issue's pull requests by, and 0 where it recorded none or the issue resolves to none.
func IssueRepositoryID(ctx context.Context, q store.Queryer, issue string) (int64, error) {
	var id int64
	err := q.QueryRow(ctx, `with recursive subjects as (select $1::text as key), `+refs.IssueRepoTerms+`
		select coalesce((select b.repository_id from project_repository_ids b
			where not `+refs.IssueRepoTooDeep+` and b.project = i.project_key and b.repo = lower(`+refs.IssueRepoResolved+`)), 0)
		from issues i `+refs.IssueRepoJoin+` where i.key = $1`, issue).Scan(&id)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return 0, fmt.Errorf("read the GitHub repository id %s's project recorded: %w", issue, err)
	}
	return id, nil
}

var attributionOneColumns = attributionColumns{
	URL: "$1", TitleKeys: "$2::text[]", CitedIssues: "$3::text[]",
	BranchKeys: "$4::text[]", CommitKeys: "$5::text[]",
	BodyTrailerKeys: "$7::text[]", CommitTrailerKeys: "$8::text[]",
	TitleOnlyKeys: "$9::text[]",
	Repo:          attributionOneRepo, Number: "$11::integer",
	CitedKeys: "(select h.keys from cited_held h)", CitedNs: "(select h.ns from cited_held h)",
	HeldKeys:         "(select k.keys from keys_held k)::text[]",
	DeclaredKeys:     "(select k.declared from keys_held k)::text[]",
	PullID:           "$10::bigint",
	RepositoryID:     "$12::bigint",
	HeldRepositoryID: "$13::bigint",
	CheckRepo:        "$14::text",
}

const attributionOneRepo = "$6"

const attributionSubjects = `subjects as (
	select distinct key from candidates where key is not null
)`

const candidateAndStoredSubjects = `subjects as (
	select key from candidates where key is not null
	union
	select key from stored where key is not null
)`

var attributionCandidatesQuery = `with recursive ` + attributionCitedHeld(attributionOneColumns) + `, ` + attributionKeysHeld(attributionOneColumns) + `, candidates as (
	` + attributionCandidates(attributionOneColumns) + `
), ` + attributionSubjects + `, ` + refs.IssueRepoTerms + `
select c.key, c.source, c.rank, c.n, ` + attributionCandidateHeld(attributionOneColumns.CheckRepo, attributionOneColumns.HeldRepositoryID, "c.rank") + ` as held
from candidates c
	left join issues i on i.key = c.key
	` + refs.IssueRepoJoin + `
order by c.n, c.key collate "C"`

var attributionRowColumns = attributionColumns{
	URL: "src.url", TitleKeys: "src.attribution_title_keys", CitedIssues: "src.attribution_cited_issues",
	BranchKeys: "src.attribution_branch_keys", CommitKeys: "src.attribution_commit_keys",
	BodyTrailerKeys: "src.attribution_body_trailer_keys", CommitTrailerKeys: "src.attribution_commit_trailer_keys",
	TitleOnlyKeys: "src.attribution_title_only_keys",
	Repo:          "src.repo", Number: "src.number", From: "batch src cross join lateral",
	CitedKeys: "h.keys", CitedNs: "h.ns", HeldKeys: "k.keys", DeclaredKeys: "k.declared",
	PullID:       attributionStoredIdentity("h.pull_request_id"),
	RepositoryID: attributionStoredIdentity("h.pull_repository_id"),
	HeldRepositoryID: `coalesce((select ` + storedHeldRepositoryID("h", "src.attribution_head_repo") + `
		from pull_request_heads h where lower(h.repo) = lower(src.repo) and h.number = src.number
		order by ` + spellingOrder("h.repo", "src.repo") + ` limit 1), 0)`,
	CheckRepo: "src.repo",
}

func heldRepositoryIDSQL(head, attributionHead string) string {
	return `pull_request_held_repository_id(` + head + `.repo,
		nullif(pull_request_head_repository('', ` + head + `.head_repo, ` + head + `.read_via), ''),
		` + attributionHead + `, ` + head + `.held_repository_id, ` + head + `.head_repo_id, ` + head + `.pull_repository_id)`
}

func storedHeldRepositoryID(head, attributionHead string) string {
	return `coalesce(case when ` + head + `.head_repository_refused_id is null then ` + heldRepositoryIDSQL(head, attributionHead) + ` end, 0)`
}

// attributionStoredIdentity is the id a stored row's own head holds, of the expression column over
// its head row h: a pass over stored rows has no incoming pull request, so it names again only the
// binding credit a write gave the head by its ids.
func attributionStoredIdentity(column string) string {
	return `coalesce((select max(` + column + `) from pull_request_heads h
		where lower(h.repo) = lower(src.repo) and h.number = src.number), 0)`
}

func attributionRowTerms(subjects string) string {
	return attributionCitedHeld(attributionRowColumns) + `, ` + attributionKeysHeld(attributionRowColumns) + `, candidates as (
			select src.repo as pr_repo, src.number as pr_number, ` + attributionRowColumns.HeldRepositoryID + ` as pr_repo_id,
				f.key, f.source, f.rank, f.n
			from batch src
			left join cited_held h on h.pr_repo = src.repo and h.pr_number = src.number
			left join keys_held k on k.pr_repo = src.repo and k.pr_number = src.number
			left join lateral (` + attributionCandidates(attributionRowColumns) + `) f on true
		), ` + subjects + `, ` + refs.IssueRepoTerms
}

func attributionBatchInputsQuery() string {
	return `
		select pr.repo, pr.number, pr.attribution_head_repo, h.repo is not null,
			coalesce(nullif(h.head_repo, ''), nullif(h.read_via, ''), ''), coalesce(h.read_via, ''), coalesce(h.head_repo_id, 0),
			coalesce(h.issue_key, ''), coalesce(h.head_repository_refused_id, 0)
		from (
			select repo, number, attribution_head_repo, attribution_checked_at from delivery_pull_requests
			where attribution_title_keys is not null
			order by attribution_checked_at nulls first, repo, number
			limit $1
		) pr
		left join lateral (
			select h.repo, h.head_repo, h.read_via, ` + storedHeadIdentityID("h") + ` as head_repo_id,
				h.issue_key, h.head_repository_refused_id from pull_request_heads h
			where lower(h.repo) = lower(pr.repo) and h.number = pr.number
			order by ` + spellingOrder("h.repo", "pr.repo") + ` limit 1
		) h on true
		order by pr.attribution_checked_at nulls first, pr.repo, pr.number`
}

func attributionBatchQuery() string {
	return `
		with recursive given as (
			select * from unnest($1::text[], $2::int[], $3::boolean[]) as g(repo, number, fork)
		), batch as (
			select pr.repo, pr.number, pr.url, pr.issue_key, pr.updated_at,
				case when g.fork then '{}'::text[] else pr.attribution_title_keys end as attribution_title_keys,
				case when g.fork then '{}'::text[] else pr.attribution_cited_issues end as attribution_cited_issues,
				pr.attribution_branch_keys, pr.attribution_commit_keys,
				case when g.fork then '{}'::text[] else pr.attribution_body_trailer_keys end as attribution_body_trailer_keys,
				pr.attribution_commit_trailer_keys, pr.attribution_head_repo,
				case when g.fork then '{}'::text[] else pr.attribution_title_only_keys end as attribution_title_only_keys,
				` + attributionInputsUnread + ` as unread
			from given g join delivery_pull_requests pr on pr.repo = g.repo and pr.number = g.number
			where pr.attribution_title_keys is not null
		), stored as (
			select src.repo, src.number, case when h.repo is null then src.issue_key else h.issue_key end as key
			from batch src ` + followedHeadJoin("src") + `
		), ` + attributionRowTerms(candidateAndStoredSubjects) + `, unidentified as (
			select src.repo, src.number
			from batch src
				join stored s on s.repo = src.repo and s.number = src.number
				join issues i on i.key = s.key
				` + refs.IssueRepoJoin + `
			where ` + storedIssueUnidentified("src.repo", attributionRowColumns.HeldRepositoryID, attributionRowColumns.HeldRepositoryID, storedNarrowKeys, "src.attribution_cited_issues") + `
		), judged as (
			select c.pr_repo, c.pr_number, c.key, c.source, c.rank, c.n, ` + attributionCandidateHeld("c.pr_repo", "c.pr_repo_id", "c.rank") + ` as held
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
			h.repo, h.issue_key, h.state, h.head_ref, h.attribution_complete, ` + headRowIDs + `, r.repo, r.issue_key,
			` + attributionRowColumns.HeldRepositoryID + `, u.repo is not null
		from batch src
			left join unidentified u on u.repo = src.repo and u.number = src.number
			left join picked p on p.pr_repo = src.repo and p.pr_number = src.number
			left join passed f on f.pr_repo = src.repo and f.pr_number = src.number
			` + followedHeadJoin("src") + `
			` + ownerRowJoin("src") + `
		order by lower(src.repo), src.number, ` + spellingOrder("src.repo", "") + `
	`
}

// storedNarrowKeys is a stored pull request's keys that hold an issue by the repository it resolves
// to alone (storedIssueUnidentified): its title's and body's mentions, both trailers and its commits.
const storedNarrowKeys = `coalesce(src.attribution_title_keys || src.attribution_body_trailer_keys ||
	src.attribution_commit_trailer_keys || src.attribution_commit_keys, '{}')`

func spellingOrder(column, anchor string) string {
	if anchor == "" {
		return column + ` collate "C"`
	}
	return column + ` = ` + anchor + ` desc, ` + column + ` collate "C"`
}

func followedHeadJoin(alias string) string {
	return `left join lateral (
				select h.repo, h.issue_key, h.attribution_source, h.state, h.head_ref, h.attribution_complete, h.reopen_event_at,
					h.pull_request_id, h.pull_repository_id, h.held_repository_id
				from pull_request_heads h
				where lower(h.repo) = lower(` + alias + `.repo) and h.number = ` + alias + `.number
				order by ` + spellingOrder("h.repo", alias+".repo") + ` limit 1
			) h on true`
}

const headRowIDs = `(h.pull_request_id, h.pull_repository_id, h.held_repository_id)::text`

func anotherPullRequest(stored, named string) string {
	return `coalesce(` + stored + ` > 0 and ` + named + ` > 0 and ` + stored + ` <> ` + named + `, false)`
}

func ownerRowJoin(alias string) string {
	return deliveryRowJoin(alias, `and d.attribution_title_keys is not null`, spellingOrder("d.repo", "h.repo"))
}

func recordRowJoin(alias string) string {
	return deliveryRowJoin(alias, ``, `d.attribution_title_keys is null, `+spellingOrder("d.repo", "h.repo"))
}

func deliveryRowJoin(alias, only, order string) string {
	return `left join lateral (
				select d.repo, d.issue_key from delivery_pull_requests d
				where lower(d.repo) = lower(` + alias + `.repo) and d.number = ` + alias + `.number
					` + only + `
				order by ` + order + ` limit 1
			) r on true`
}

func resolvedCandidatesQuery() string {
	return `
		with recursive batch as (
			select pr.repo, pr.number, pr.url, pr.attribution_title_keys, pr.attribution_cited_issues,
				pr.attribution_branch_keys, pr.attribution_commit_keys, pr.attribution_body_trailer_keys,
				pr.attribution_commit_trailer_keys, pr.attribution_title_only_keys, pr.attribution_head_repo,
				pr.repo as held_name, null::text as kept_issue
			from unnest($1::text[], $2::int[]) as given(repo, number)
			join delivery_pull_requests pr on pr.repo = given.repo and pr.number = given.number
			where pr.attribution_title_keys is not null
		), ` + attributionRowTerms(attributionSubjects) + `
		select c.pr_repo, c.pr_number, c.key, i.project_key, coalesce(repo.owned, ''),
			coalesce(lower(repo.owned) = lower(c.pr_repo), false),
			` + refs.IssueRepoTooDeep + `,
			coalesce(c.rank in (` + declaredRanks + `), false) and ` + attributionProjectHeld("c.pr_repo", "c.pr_repo_id") + `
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
// (api.NewDeps). WithMergeWindow selects the repositories the window observes.
// WithPageWaits sets the clock used between page read attempts.
type Attributor struct {
	mergeWindow       []string
	mergeBotClaims    []string
	batchInputsQuery  string
	batchQuery        string
	resolvedQuery     string
	headQuery         string
	windowQuery       string
	windowClaimsQuery string
	waits             pageClock
}

// NewAttributor is an Attributor with its statements built, whose own reads wait on the real clock.
func NewAttributor() *Attributor {
	return &Attributor{
		batchInputsQuery:  attributionBatchInputsQuery(),
		batchQuery:        attributionBatchQuery(),
		resolvedQuery:     resolvedCandidatesQuery(),
		headQuery:         headAttributedQuery(),
		windowQuery:       windowPullRequestsQuery("case when h.issue_key is null then merge_bot_linked_issue(h.url) end", false),
		windowClaimsQuery: windowPullRequestsQuery("null::text", true),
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

type attributionCandidate struct {
	key    string
	source attributionSource
	rank   int
	n      int
	held   bool
}

// resolveAttributionCandidates judges the candidates of the pull request url names, read with
// inputs, named under repo, and shown by the merge window check of checkRepo, its head row's
// repository (attributionColumns.CheckRepo).
func (a *Attributor) resolveAttributionCandidates(ctx context.Context, db store.Queryer, repo, checkRepo, url string, inputs AttributionInputs) ([]attributionCandidate, error) {
	rows, err := db.Query(ctx, attributionCandidatesQuery,
		url, inputs.TitleKeys, inputs.CitedIssues, inputs.BranchKeys, inputs.CommitKeys, repo,
		inputs.BodyTrailerKeys, inputs.CommitTrailerKeys, inputs.TitleOnlyKeys, inputs.ids.pullID, inputs.pull.Number,
		inputs.ids.repositoryID, inputs.ids.heldID(), checkRepo)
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
	var unheld []string
	for _, candidate := range candidates {
		if !candidate.held {
			unheld = append(unheld, candidate.key)
		}
	}
	if len(unheld) > 0 {
		reasons, err := unheldIdentityReasons(ctx, db, inputs.ids.heldID(), unheld)
		if err != nil {
			return nil, fmt.Errorf("resolve the issue of %s: %w", url, err)
		}
		for key, reason := range reasons {
			slog.Default().Warn("attribution: the pull request's GitHub repository id holds no issue", "repo", repo, "issue", key, "reason", reason)
		}
	}
	return candidates, nil
}

// unheldIdentityReasons answers, for each of keys an issue holds, why attributionHeld holds it for
// no pull request whose GitHub repository id is repositoryID.
func unheldIdentityReasons(ctx context.Context, db store.Queryer, repositoryID int64, keys []string) (map[string]string, error) {
	resolved := `lower(` + refs.IssueRepoResolved + `)`
	rows, err := db.Query(ctx, `with recursive subjects as (select distinct unnest($1::text[]) as key), `+refs.IssueRepoTerms+`
		select i.key, case when `+refs.IssueRepoTooDeep+` then 'the issue''s repository chain runs too deep'
			when $2::bigint <= 0 then 'the pull request carries no GitHub repository id'
			when b.repository_id is null then 'project ' || i.project_key || ' recorded no GitHub repository id for ' || coalesce(`+resolved+`, 'no repository')
			else 'project ' || i.project_key || ' recorded GitHub repository id ' || b.repository_id || ' for ' || b.repo end
		from issues i `+refs.IssueRepoJoin+`
			left join project_repository_ids b on b.project = i.project_key and b.repo = `+resolved+`
		where i.key = any($1::text[])`, keys, repositoryID)
	if err != nil {
		return nil, err
	}
	reasons := map[string]string{}
	var key, reason string
	_, err = pgx.ForEachRow(rows, []any{&key, &reason}, func() error { reasons[key] = reason; return nil })
	return reasons, err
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
// request's, as attributionHeld compares them; whether the chain's walk ran out of depth,
// which every reader of a resolved repository refuses; and whether the candidate is an external
// link's, the head branch's or the title's single key that its project holds for the pull request
// whatever repository the issue resolves to (attributionProjectHeld), which holds it as OwnedHere
// does.
type ResolvedCandidate struct {
	Key, Project, Owned             string
	OwnedHere, TooDeep, ProjectHeld bool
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
// (attributionCitedHeld, attributionKeysHeld; a branch's and the title's single key by any repository
// id its project recorded too), so that pick is the caller's for the links and the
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
		if err := rows.Scan(&pull.Repo, &pull.Number, &key, &project, &candidate.Owned, &candidate.OwnedHere, &candidate.TooDeep, &candidate.ProjectHeld); err != nil {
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
