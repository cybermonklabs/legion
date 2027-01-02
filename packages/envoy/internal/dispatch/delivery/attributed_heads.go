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
// and its other rows as other, which it finds as linkedHeadJoin does.
const HeadWinsItsSpellings = `not exists (
				select 1 from (select stored.repo from pull_request_heads stored where stored.number = h.number offset 0) other
				where lower(other.repo) = lower(h.repo) and other.repo < h.repo)`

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
// shared restricts the read to the first pull request, by repository and number, that held both
// commits as heads. Current and former heads share one statement because a push can move a commit
// between them. This stored-only evidence takes no request answers or proposed basis.
func (a *Attributor) HeadsAttributedTo(ctx context.Context, q store.Queryer, issueKey string, answers HeadAnswers, proposed *ProposedHeadBasis, shared *SharedCommits) ([]AttributedHead, error) {
	var rows pgx.Rows
	var err error
	switch {
	case shared != nil && (proposed != nil || !answers.empty()):
		return nil, fmt.Errorf("read the pull request heads of %s: shared commits are read from stored rows alone, with no answers and no proposed basis", issueKey)
	case shared != nil && shared.Targets != nil:
		rows, err = q.Query(ctx, sharedPullRequestItemQuery, issueKey, shared.From, shared.To)
	case shared != nil:
		rows, err = q.Query(ctx, sharedPullRequestHeadRepoQuery, issueKey, shared.From, shared.To)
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
	var targets *[]string
	if shared != nil {
		targets = shared.Targets
	}
	return scanAttributedHeads(rows, err, issueKey, targets)
}

// SharedCommits names two commits that one pull request held as heads. Where Targets is not nil,
// the read skips each pull request that q's viewer may not read, and stores there the project keys
// that a copy of the one it finds requires. That check knows a pull request under one name of its
// repository alone, so until it knows the names that a rename leaves, no production caller may set
// Targets.
type SharedCommits struct {
	From, To string
	Targets  *[]string
}

var sharedPullRequestHeadsBegin = "with attributed as (" + headsAttributedWriterRead + `)`

const sharedPullRequestHeadsMatch = `
	where (h.head_sha = $2 or exists (
		select from pull_request_former_heads f
		where lower(f.repo) = lower(coalesce(nullif(h.pull_repo, ''), h.repo))
		  and f.number = h.number and f.head_sha = $2
	)) and (h.head_sha = $3 or exists (
		select from pull_request_former_heads f
		where lower(f.repo) = lower(coalesce(nullif(h.pull_repo, ''), h.repo))
		  and f.number = h.number and f.head_sha = $3
	))`

const sharedPullRequestHeadsOrder = `
	order by repo, number
	limit 1`

var sharedPullRequestHeadRepoQuery = sharedPullRequestHeadsBegin + `
	select h.* from attributed h` + sharedPullRequestHeadsMatch + sharedPullRequestHeadsOrder

var sharedPullRequestItemQuery = sharedPullRequestHeadsBegin + `
	select h.*, a.target_project_keys from attributed h
	cross join lateral public.pull_request_item_admission(coalesce(nullif(h.pull_repo, ''), h.repo), h.number) a` +
	sharedPullRequestHeadsMatch + `
	and a.admitted` + sharedPullRequestHeadsOrder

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

func scanAttributedHeads(rows pgx.Rows, err error, issueKey string, targets *[]string) ([]AttributedHead, error) {
	if err != nil {
		return nil, fmt.Errorf("read the pull request heads of %s: %w", issueKey, err)
	}
	defer rows.Close()
	var heads []AttributedHead
	for rows.Next() {
		var head AttributedHead
		into := []any{&head.Repo, &head.Number, &head.HeadSHA, &head.HeadRef, &head.BaseRef, &head.MergeCommitSHA, &head.Open, &head.CheckedAt, &head.EventAt,
			&head.LinkedRepo, &head.PullRepo, &head.MergedAt, &head.AttributionRule, &head.MergeRank, &head.InRepo, &head.CIReadWholeSHA, &head.CIReadWholeAsks}
		if targets != nil {
			into = append(into, targets)
		}
		if err := rows.Scan(into...); err != nil {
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
// learned through, read_via), the pull request's number and its head commit. PullRepo is as an
// AttributedHead's, and "" too where the read that gives the head asks nothing of the row.
type NewestHead struct {
	Repo     string
	PullRepo string
	Number   int
	HeadSHA  string
}

// RowRepo is the repository head's row is keyed under, as an AttributedHead's.
func (head NewestHead) RowRepo() string { return cmp.Or(head.PullRepo, head.Repo) }

// Newest is head as the results read derives a check at it.
func (head AttributedHead) Newest() NewestHead {
	return NewestHead{Repo: head.Repo, PullRepo: head.PullRepo, Number: head.Number, HeadSHA: head.HeadSHA}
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
	head, _, found, err := NewestPullRequestItemHead(ctx, q, issueKey, answers)
	return head, found, err
}

// NewestPullRequestItemHead retains the canonical pull request identity separately from the
// repository used to read its checks, so a parent's read_via cannot select a fork's claims.
func NewestPullRequestItemHead(ctx context.Context, q store.Queryer, issueKey string, answers HeadAnswers) (NewestHead, PullRequestKey, bool, error) {
	var row pgx.Row
	if answers.empty() {
		row = q.QueryRow(ctx, newestPullRequestHeadWriterRead, issueKey)
	} else {
		row = q.QueryRow(ctx, newestPullRequestHeadAnsweredRead, append([]any{issueKey}, answers.args()...)...)
	}
	var head NewestHead
	var key PullRequestKey
	err := row.Scan(&head.Repo, &head.Number, &head.HeadSHA, &key.Repo)
	if errors.Is(err, pgx.ErrNoRows) {
		return NewestHead{}, PullRequestKey{}, false, nil
	}
	if err != nil {
		return NewestHead{}, PullRequestKey{}, false, fmt.Errorf("read the newest pull request head of %s: %w", issueKey, err)
	}
	key.Number = head.Number
	if key.Repo != head.Repo {
		head.PullRepo = key.Repo
	}
	return head, key, true, nil
}

const newestPullRequestHeadQuery = `
	select coalesce(read_via, repo), number, head_sha, repo from pull_request_heads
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
// capitals. The read finds the rows of the commit through pull_request_heads_commit and compares
// the repository after it: a policy keeps lower(repo) out of a request's search, and a commit is
// the head of few pull requests.
//
// answers is the caller's request's, as HeadsAttributedTo takes them: a head an earlier
// read-through of a read-only caller's request learned holds that read off GitHub, as the row a
// writer's read-through stored holds the writer's off. Of them it lays only the answers of the
// pull requests that can change its answer (headStoredAtAnswers), so a learn that reads many
// commits through lays each commit's few pull requests and not every head learned before it. Each
// call still unnests, sorts and aggregates every answer of the request to pick those
// (answered_heads and answer_places in answeredHeadsRelation), so one learn of N commits costs N
// times the request's answers.
func HeadStoredAt(ctx context.Context, q store.Queryer, repoFull, sha, issueKey string, answers HeadAnswers) (stored, unattributed bool, err error) {
	var row pgx.Row
	if answers.empty() {
		row = q.QueryRow(ctx, headStoredAtWriterRead, repoFull, sha, issueKey)
	} else {
		row = q.QueryRow(ctx, headStoredAtAnsweredRead, append([]any{repoFull, sha, issueKey}, answers.args()...)...)
	}
	if err = row.Scan(&stored, &unattributed); err != nil {
		return false, false, fmt.Errorf("read the stored pull request heads of %s at %s: %w", repoFull, sha, err)
	}
	return stored, unattributed, nil
}

const headStoredAtQuery = `
	select count(*) > 0,
		coalesce(bool_or(not attribution_complete and issue_key is distinct from $3::text), false)
	from (select repo, state, attribution_complete, issue_key from pull_request_heads where head_sha = $2 offset 0) head
	where lower(repo) = lower($1) and state in ('open', 'merged')`

const headStoredAtWriterRead = storedHeadsWith + headStoredAtQuery

var headStoredAtAnsweredRead = "with recursive " + answeredHeadsRelation(4, headStoredAtAnswers) + "\n" + headStoredAtQuery

const headStoredAtAnswers = `lower(answer.repo) = lower($1) and answer.head_sha = $2
	or (lower(answer.repo), answer.number) in (` + headsStoredAtCommit + `)`

const headsStoredAtCommit = `select lower(repo), number from (
	select repo, number from public.pull_request_heads where head_sha = $2 offset 0) head where lower(repo) = lower($1)`
