package delivery

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// AttributedHead is one pull request Dispatch holds for an issue, as the results read names it
// among the heads a `before_merge` check compares its results with: the repository of its head's
// commit, the pull request's number, whether it is open, the commit its head is, and the two times
// Dispatch may have learned that head by. Repo is the repository of the head's commit, the one to
// read the head's check runs from and the one a result's commit is placed in: the row's own, as
// NewestHead.Repo is, which for a pull request an issue links may be another than the issue's, and
// for a parent's pull request the fork it was learned through (read_via), whose commit its head
// is. PullRepo is the row's own repository where it is not Repo, a parent's pull request's, and ""
// otherwise: the repository the pull request is in, which a reader names beside the number, and
// the key a read of the row takes (MergeTime). CheckedAt is when Dispatch last read the pull
// request from GitHub and EventAt is the pull request's own update time as its newest webhook
// event carried it; each is nil where no writer has carried it. The reader shows the later of the
// two and names which it is (model.BasisLearnedReadAt, model.BasisLearnedUpdatedAt). LinkedRepo is
// the repository of a pull request the issue links in a repository it does not resolve to
// (linkedPullRequestTerms), as those terms read it, and "" for a pull request attributed to it:
// the reader names that repository beside the number, which alone would read as a pull request
// of the issue's own repository.
//
// MergedAt is when a merged pull request merged, as GitHub gave it (pull_request_heads.merged_at),
// and nil where Dispatch holds no time of its merge; AttributionRule is the rule that last judged
// the row (AttributionRuleVersion). The results read orders an issue's merged pull requests by the
// two (MergeTime): the newest is the one that merged last. CIReadWholeSHA is the commit the row's
// whole-read request names (pull_request_heads.ci_read_whole_sha, RequestCIWholeReads), "" where it
// names none: a request names the head only where it equals HeadSHA. CIReadWholeAsks is how many
// such requests the row has had, which a clear of the request names (ClearCIWholeRead).
type AttributedHead struct {
	Repo            string
	Number          int
	HeadSHA         string
	HeadRef         string
	BaseRef         string
	MergeCommitSHA  string
	InRepo          bool
	Open            bool
	CheckedAt       *time.Time
	EventAt         *time.Time
	LinkedRepo      string
	PullRepo        string
	MergedAt        *time.Time
	AttributionRule int
	MergeRank       int
	CIReadWholeSHA  string
	CIReadWholeAsks int64
}

// ApplicabilityBranch is the branch a check can name in the pull request's repository.
func (head AttributedHead) ApplicabilityBranch() string {
	if !head.InRepo {
		return ""
	}
	return head.HeadRef
}

// MergeTime is one merged pull request row as a read that orders merged pull requests by when
// each merged takes it: the row's repository and number, when it merged (nil where the row holds
// no time of its merge), and the rule that last judged the row (AttributionRuleVersion), which
// says whether a read of GitHub may still give it a time. An AttributedHead gives one (MergeTime).
type MergeTime struct {
	Repo            string
	Number          int
	MergedAt        *time.Time
	AttributionRule int
}

// RowRepo is the repository head's row is keyed under: PullRepo where it is set, a parent's pull
// request's, and else Repo.
func (head AttributedHead) RowRepo() string {
	return cmp.Or(head.PullRepo, head.Repo)
}

// MergeTime is head's row as a read orders merged pull requests by when each merged, keyed by the
// row's own repository (RowRepo), since a refresh of the merge time reads the row by its key.
func (head AttributedHead) MergeTime() MergeTime {
	return MergeTime{Repo: head.RowRepo(), Number: head.Number, MergedAt: head.MergedAt, AttributionRule: head.AttributionRule}
}

const headCIReadWholeColumns = `ci_read_whole_sha, ci_read_whole_asks`

// storedHeadsRelation and answeredHeadsRelation end with pull_repository_id and pull_request_id,
// GitHub's ids of the pull request's repository and of the pull request as a write of the row leaves
// them (MergedPullRequest.RepositoryID, and headForRefresh, whose stamp carries both).
const storedHeadsRelation = `pull_request_heads (repo, number, ` + headLaidColumns + `, ` + headCIReadWholeColumns + `, pull_repository_id, pull_request_id) as not materialized (
		select repo, number, ` + headLaidColumns + `, ` + headCIReadWholeColumns + `, pull_repository_id, pull_request_id from public.pull_request_heads)`

const storedHeadsWith = "with recursive " + storedHeadsRelation + "\n"

// CIRecordRepo is, for a pull_request_heads row h, the repository whose CI record and CI checks map
// the results read at its head: the repository Dispatch read the pull request through
// (read_via), else its own. The merge bot's landing guard reads the same expression
// (mergebotstore.Store.CIRecordRevisions).
const CIRecordRepo = `coalesce(h.read_via, h.repo)`

var headsAttributedQuery = `
	select repo, number, head_sha, head_ref, base_ref, merge_commit_sha, is_open, checked_at, event_at, linked_repo, pull_repo, merged_at, attribution_rule,
		row_number() over (partition by is_open order by ` + NewestMergeFirst + `, pull_repo) as merge_rank,
		pull_request_head_in_repo(coalesce(nullif(pull_repo, ''), repo), number) as in_repo, coalesce(ci_read_whole_sha, ''), ci_read_whole_asks from (
		select distinct on (lower(repo), number, head_sha, checked_at, event_at, pull_repo)
			repo, number, head_sha, head_ref, base_ref, merge_commit_sha, is_open, checked_at, event_at, linked_repo, pull_repo, merged_at, attribution_rule, ci_read_whole_sha, ci_read_whole_asks
		from (
			select ` + CIRecordRepo + ` as repo, h.number, h.head_sha, h.head_ref, h.base_ref, h.merge_commit_sha, h.state = 'open' as is_open,
				h.checked_at, h.event_at, '' as linked_repo,
				case when h.read_via is null then '' else h.repo end as pull_repo, h.merged_at, h.attribution_rule, h.ci_read_whole_sha, h.ci_read_whole_asks
			from pull_request_heads h
			where h.issue_key = $1 and h.state in ('open', 'merged') and ` + HeadWinsItsSpellings + `
			union all
			select h.repo, h.number, h.head_sha, h.head_ref, h.base_ref, h.merge_commit_sha, h.state = 'open', h.checked_at, h.event_at, l.repo, '',
				h.merged_at, h.attribution_rule, h.ci_read_whole_sha, h.ci_read_whole_asks
			from linked_pulls l
			` + linkedHeadJoin + `
			where h.state in ('open', 'merged') and ` + HeadWinsItsSpellings + `
				and h.read_via is null
		) arms
		order by lower(repo), number, head_sha, checked_at, event_at, pull_repo, linked_repo desc
	) heads
	order by greatest(checked_at, event_at) desc nulls last, number desc, repo, pull_repo`

// HeadWinsItsSpellings is true of the row h that wins among the rows of its pull request under
// every case spelling of its repository: the one whose repository sorts first, the order the CI
// reconcile and check_states_owe_pull_request read one pull request's rows in, so every reader of
// a pull request stored under two spellings reads the same row. It reads pull_request_heads as h
// and its other rows as other.
const HeadWinsItsSpellings = `not exists (
				select 1 from pull_request_heads other
				where lower(other.repo) = lower(h.repo) and other.number = h.number and other.repo < h.repo)`

var (
	headsAttributedWriterRead   = "with recursive " + linkedPullRequestTerms() + ",\n\t" + storedHeadsRelation + "\n" + headsAttributedQuery
	headsAttributedAnsweredRead = "with recursive " + linkedPullRequestTerms() + ",\n\t" + answeredHeadsRelation(2, "") + "\n" + headsAttributedQuery
)

// HeadsAttributedTo is every open or merged pull request that is issueKey's — attributed to it,
// or linked from it in a repository it does not resolve to (linkedPullRequestTerms) — newest
// learned first: the whole list HeadAttributedTo answers one commit of, which the results read
// names as what a `before_merge` check's results are compared with (R3). The two reads keep one
// rule, so a commit HeadAttributedTo answers yes for is a commit this list holds.
//
// The order is by the later of the two times either way, with a row carrying neither last; ties
// use the pull request's number, then its repository. A reader taking the first head takes the
// one Dispatch learned last.
//
// The attributed rows are read through pull_request_heads_issue_head's leading column, as
// MergeOfIssue's are: the rows one issue's key holds are the handful of pull requests
// attributed to that issue. The linked rows are read through pull_request_heads_one_row, one row for
// each linked pull request.
//
// answers is what the caller's own request learned from GitHub and stored nowhere (HeadAnswers): a
// writer's read passes none and reads the stored rows, and a read-only caller's read passes its
// own and reads the stored rows with them laid on.
// A proposed basis instead previews the edit against stored heads only.
//
// sharedCommits restricts the read to the first pull request, by repository and number, that held
// both commits as heads. Current and former heads share one statement because a push can move a
// commit between them. This stored-only evidence takes no request answers or proposed basis.
func (a *Attributor) HeadsAttributedTo(ctx context.Context, q store.Queryer, issueKey string, answers HeadAnswers, proposed *ProposedHeadBasis, sharedCommits *[2]string) ([]AttributedHead, error) {
	q = headsOwner{q}
	var rows pgx.Rows
	var err error
	switch {
	case sharedCommits != nil && (proposed != nil || !answers.empty()):
		return nil, fmt.Errorf("read the pull request heads of %s: shared commits are read from stored rows alone, with no answers and no proposed basis", issueKey)
	case sharedCommits != nil:
		rows, err = q.Query(ctx, sharedPullRequestHeadRepoQuery, issueKey, sharedCommits[0], sharedCommits[1])
	case proposed != nil:
		var urls []string
		if proposed.Links != nil {
			urls = *proposed.Links
		}
		rows, err = q.Query(ctx, headsAttributedAfterRead, issueKey, proposed.Repo, proposed.Links != nil, urls)
	case answers.empty():
		rows, err = q.Query(ctx, headsAttributedWriterRead, issueKey)
	default:
		rows, err = q.Query(ctx, headsAttributedAnsweredRead, append([]any{issueKey}, answers.args()...)...)
	}
	return scanAttributedHeads(rows, err, issueKey)
}

var sharedPullRequestHeadRepoQuery = "with attributed as (" + headsAttributedWriterRead + `)
	select h.* from attributed h
	where (h.head_sha = $2 or exists (
		select from pull_request_former_heads f
		where lower(f.repo) = lower(coalesce(nullif(h.pull_repo, ''), h.repo))
		  and f.number = h.number and f.head_sha = $2
	)) and (h.head_sha = $3 or exists (
		select from pull_request_former_heads f
		where lower(f.repo) = lower(coalesce(nullif(h.pull_repo, ''), h.repo))
		  and f.number = h.number and f.head_sha = $3
	))
	order by repo, number
	limit 1`

var headsAttributedAfterRead = "with recursive " + linkedPullsTerm("\n\t"+storedIssueLinkURLs+` and not $3::boolean
	union all
	select unnest($4::text[]) where $3::boolean`, "", "link.repo is distinct from lower($2::text)") +
	",\n\t" + storedHeadsRelation + "\n" + headsAttributedQuery

// ProposedHeadBasis previews a repository or link edit against stored pull request heads.
// A nil Links field keeps the issue's stored links.
type ProposedHeadBasis struct {
	Repo  *string
	Links *[]string
}

func scanAttributedHeads(rows pgx.Rows, err error, issueKey string) ([]AttributedHead, error) {
	if err != nil {
		return nil, fmt.Errorf("read the pull request heads of %s: %w", issueKey, err)
	}
	defer rows.Close()
	var heads []AttributedHead
	for rows.Next() {
		var head AttributedHead
		if err := rows.Scan(&head.Repo, &head.Number, &head.HeadSHA, &head.HeadRef, &head.BaseRef, &head.MergeCommitSHA, &head.Open, &head.CheckedAt, &head.EventAt,
			&head.LinkedRepo, &head.PullRepo, &head.MergedAt, &head.AttributionRule, &head.MergeRank, &head.InRepo, &head.CIReadWholeSHA, &head.CIReadWholeAsks); err != nil {
			return nil, fmt.Errorf("read the pull request heads of %s: %w", issueKey, err)
		}
		heads = append(heads, head)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the pull request heads of %s: %w", issueKey, err)
	}
	return heads, nil
}

// NewestHead is the one pull request head the results read derives a check CI proves at: the
// repository of its head commit (the row's own, or for a parent's pull request the fork it was
// learned through, read_via), the pull request's number and its head commit.
type NewestHead struct {
	Repo    string
	Number  int
	HeadSHA string
}

// NewestPullRequestHead is the head of the open pull request of the highest number attributed
// to issueKey, or, where none is open, the final head of its merged pull request that merged
// last, and false where Dispatch holds neither. GitHub's numbers rise, so the highest is the
// newest open one; merged pull requests are ordered by NewestMergeFirst. A read that must not
// take the newest of rows it cannot order asks first whether each holds a time (checkkit's
// Server.fillMergeTimes). Both are heads
// HeadsAttributedTo lists, so a result at the commit answered here stands at one of the heads a
// `before_merge` check compares its results with. A closed-unmerged pull request is no head. The
// repository is the one to read the head's check runs from: the row's own, or
// a parent's pull request's read_via, as HeadsAttributedTo's Repo is.
//
// The read uses pull_request_heads_issue_head's leading column, as HeadsAttributedTo's does, and
// takes the caller's request's answers as HeadsAttributedTo takes them.
func NewestPullRequestHead(ctx context.Context, q store.Queryer, issueKey string, answers HeadAnswers) (NewestHead, bool, error) {
	q = headsOwner{q}
	var row pgx.Row
	if answers.empty() {
		row = q.QueryRow(ctx, newestPullRequestHeadWriterRead, issueKey)
	} else {
		row = q.QueryRow(ctx, newestPullRequestHeadAnsweredRead, append([]any{issueKey}, answers.args()...)...)
	}
	var head NewestHead
	err := row.Scan(&head.Repo, &head.Number, &head.HeadSHA)
	if errors.Is(err, pgx.ErrNoRows) {
		return NewestHead{}, false, nil
	}
	if err != nil {
		return NewestHead{}, false, fmt.Errorf("read the newest pull request head of %s: %w", issueKey, err)
	}
	return head, true, nil
}

const newestPullRequestHeadQuery = `
	select coalesce(read_via, repo), number, head_sha from pull_request_heads
	where issue_key = $1 and state in ('open', 'merged')
	order by state = 'open' desc, ` + NewestMergeFirst + `
	limit 1`

const newestPullRequestHeadWriterRead = storedHeadsWith + newestPullRequestHeadQuery

var newestPullRequestHeadAnsweredRead = "with recursive " + answeredHeadsRelation(2, "") + "\n" + newestPullRequestHeadQuery

// HeadStoredAt reports whether sha is the head of an open or merged pull request stored for
// repoFull, whatever issue it is attributed to (stored): whether Dispatch holds a pull request at
// that commit, a row the pull request's own events keep current and the reconcile reads whenever
// a write leaves it unread. It is a weaker question than HeadAttributedTo's and it is asked for
// another purpose — the results read asks it before it reads GitHub for a commit, since a read
// from there repairs nothing about a commit such a row already heads
// (checkkit's ComparisonReader.readThroughHead).
//
// Beside it, it reports whether such a row is unattributed for issueKey (unattributed): a row
// whose attribution an incomplete write left (attribution_complete false, UpsertPullRequestHead),
// crediting another issue or none. Such a row may be issueKey's pull request, since the
// source its write could not read may name issueKey, so the results read reads the commit through
// past it, and where it still stands after that read, answers the discovery failed. A row
// attributed to issueKey is a basis of issueKey's checks whatever its completeness, so it is no
// such row.
//
// Both answers are one statement over the rows the read sees, the request's answers laid on, so
// a read-only caller reads the completeness its own answers lay as a writer's read reads the
// completeness its store wrote.
//
// A closed-unmerged row is counted for nothing, as HeadAttributedTo counts it for nothing: it
// is no basis a result stands at, the reconcile keeps no such row in its passes
// (StalePullRequestHeads takes the open and the merged), and a pull request closed at a
// commit does not stop another being opened from the same head. Counting one would leave every
// result at that commit standing at no basis for good.
//
// repoFull is the repository, compared without case, as every other comparison of a repository
// here is: a row written from a `pull_request` envelope carries GitHub's own spelling of the
// repository (`Acme/Widgets`), while the results read is passed the lowercased spelling an issue's
// own repository and a project's default repository are stored under (refs.ExternalRepo), so an
// exact comparison would answer "no row" for a repository whose owner writes their name with
// capitals. The read is one index lookup on pull_request_heads_repo_head (migration
// 20261105112616), which is built on `(lower(repo), head_sha)` for that reason:
// pull_request_heads_issue_head is partial on `issue_key is not null` and keyed on the issue, so it
// serves no lookup by repository and head commit.
//
// answers is the caller's request's, as HeadsAttributedTo takes them: a head an earlier
// read-through of a read-only caller's request learned holds that read off GitHub, as the row a
// writer's read-through stored holds the writer's off. Of them it lays only the answers of the
// pull requests that can change its answer (headsStoredAtAnswers), so a learn that reads many
// commits through lays each commit's few pull requests and not every head learned before it. Each
// call still unnests, sorts and aggregates every answer of the request to pick those
// (answered_heads and answer_places in answeredHeadsRelation), so a caller that asks about many
// commits asks once for all of them (HeadsStoredAt).
func HeadStoredAt(ctx context.Context, q store.Queryer, repoFull, sha, issueKey string, answers HeadAnswers) (stored, unattributed bool, err error) {
	heads, err := HeadsStoredAt(ctx, q, []CommitOfIssue{{Repo: repoFull, SHA: sha, IssueKey: issueKey}}, answers)
	if err != nil {
		return false, false, fmt.Errorf("read the stored pull request heads of %s at %s: %w", repoFull, sha, err)
	}
	return heads[0].Stored, heads[0].Unattributed, nil
}

// CommitOfIssue is a commit of a repository, read for an issue.
type CommitOfIssue struct{ Repo, SHA, IssueKey string }

// StoredHead is what HeadStoredAt answers about one commit.
type StoredHead struct{ Stored, Unattributed bool }

// HeadsStoredAt answers HeadStoredAt for each of commits, in their order, by one statement.
func HeadsStoredAt(ctx context.Context, q store.Queryer, commits []CommitOfIssue, answers HeadAnswers) ([]StoredHead, error) {
	if len(commits) == 0 {
		return nil, nil
	}
	repos, shas, issues := make([]string, len(commits)), make([]string, len(commits)), make([]string, len(commits))
	for index, commit := range commits {
		repos[index], shas[index], issues[index] = commit.Repo, commit.SHA, commit.IssueKey
	}
	statement, args := headsStoredAtWriterRead, []any{repos, shas, issues}
	if !answers.empty() {
		statement, args = headsStoredAtAnsweredRead, append(args, answers.args()...)
	}
	rows, err := headsOwner{q}.Query(ctx, statement, args...)
	if err != nil {
		return nil, fmt.Errorf("read the stored pull request heads at %d commits: %w", len(commits), err)
	}
	heads, err := pgx.CollectRows(rows, pgx.RowToStructByPos[StoredHead])
	if err == nil && len(heads) != len(commits) {
		err = fmt.Errorf("the read answered %d of them", len(heads))
	}
	if err != nil {
		return nil, fmt.Errorf("read the stored pull request heads at %d commits: %w", len(commits), err)
	}
	return heads, nil
}

const headsStoredAtQuery = `
	select count(h.repo) > 0,
		coalesce(bool_or(not h.attribution_complete and h.issue_key is distinct from asked.issue_key), false)
	from unnest($1::text[], $2::text[], $3::text[]) with ordinality as asked (repo, sha, issue_key, place)
	left join pull_request_heads h on lower(h.repo) = lower(asked.repo) and h.head_sha = asked.sha and h.state in ('open', 'merged')
	group by asked.place
	order by asked.place`

const headsStoredAtWriterRead = storedHeadsWith + headsStoredAtQuery

var headsStoredAtAnsweredRead = "with recursive " + answeredHeadsRelation(4, headsStoredAtAnswers) + "\n" + headsStoredAtQuery

const headsStoredAtAnswers = `(lower(answer.repo), answer.head_sha) in (select lower(asked.repo), asked.sha from unnest($1::text[], $2::text[]) as asked (repo, sha))
	or (lower(answer.repo), answer.number) in (` + headsStoredAtCommits + `)`

const headsStoredAtCommits = `select lower(h.repo), h.number from unnest($1::text[], $2::text[]) as asked (repo, sha)
	join public.pull_request_heads h on lower(h.repo) = lower(asked.repo) and h.head_sha = asked.sha`
