package delivery

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// MergedPullRequest is one merged pull request as pull_request_heads stores it: what a reader
// needs to name the merge it made and to order it among others. HeadSHA is its final head, the
// commit the merge commit merged. MergeCommitSHA is "" where no write has carried it yet, and
// MergedAt nil where no write has carried the time. A reader that orders two or more such rows
// refreshes one that an older rule judged, and answers no order while a time is missing
// (checkkit's Server.fillMergeTimes). AttributionRule is the rule that last judged the row: the
// reconcile offers a row an older rule judged once more, and also, whatever its rule, one that a
// write left unread (UpsertPullRequestHead, StalePullRequestHeads). RepositoryID is GitHub's id
// of the pull request's own repository as the row carries it (pull_repository_id), with a
// read-only request's answers laid on as a write of them would lay them (answeredHeadsRelation),
// and 0 where none does: a rename keeps the id, so a reader tells by it whether a merge stored
// under another name is in the issue's own repository (checkkit's mergedIn). OtherName is
// whether the row, or a pull request it merged through, is stored under another name than the
// source of the walk that read it (store.RepositoryWalk), which a results read asks to learn
// whether a walk that crosses names took a row under another name.
type MergedPullRequest struct {
	Repo            string
	Number          int
	BaseRef         string
	HeadSHA         string
	MergeCommitSHA  string
	MergedAt        *time.Time
	AttributionRule int
	RepositoryID    int64
	MergedThrough   bool
	OtherName       bool
	joiner          struct {
		repo            string
		number          int
		head            string
		commit          string
		mergedAt        *time.Time
		attributionRule int
		repositoryID    int64
	}
}

// MergeTime is pull's row as a read orders merged pull requests by when each merged
// (checkkit's Server.fillMergeTimes), as AttributedHead.MergeTime is a head's.
func (pull MergedPullRequest) MergeTime() MergeTime {
	return MergeTime{Repo: pull.Repo, Number: pull.Number, MergedAt: pull.MergedAt, AttributionRule: pull.AttributionRule}
}

// LandedMerge is the merge that landed pull's work on its base: pull's own, or that of the last pull
// request it merged through (store.PullRequestMergeTargetJoinFrom), which carries that pull
// request's own repository id, and which the walk took by store.WalkTakes. It is false where pull
// merged through a pull request whose merge no row carries.
func (pull MergedPullRequest) LandedMerge() (MergedPullRequest, bool) {
	if !pull.MergedThrough {
		return pull, true
	}
	if pull.joiner.commit == "" {
		return MergedPullRequest{}, false
	}
	return MergedPullRequest{
		Repo: pull.joiner.repo, Number: pull.joiner.number, BaseRef: pull.BaseRef, HeadSHA: pull.joiner.head,
		MergeCommitSHA: pull.joiner.commit, MergedAt: pull.joiner.mergedAt, AttributionRule: pull.joiner.attributionRule,
		RepositoryID: pull.joiner.repositoryID, OtherName: pull.OtherName,
	}, true
}

const mergedColumns = `h.repo, h.number, h.base_ref, h.head_sha, h.merge_commit_sha, h.merged_at, h.attribution_rule,
	j.number is not null, coalesce(j.repo, ''), coalesce(j.number, 0), coalesce(j.head_sha, ''), coalesce(j.delivered_merge, ''),
	j.merged_at as joiner_merged_at, coalesce(j.attribution_rule, 0), coalesce(h.pull_repository_id, 0), coalesce(j.pull_repository_id, 0),
	coalesce(j.renamed, false)`

// walkSQL is a walk at the parameters source, expected and crossed as the SQL expressions
// store.PullRequestMergeTargetJoinFrom and store.WalkTakes take: a walk with no source starts at the
// row itself, under the row's name and expecting the row's id.
func walkSQL(source, expected, crossed int) (string, string, string) {
	return fmt.Sprintf("coalesce(nullif($%d::text, ''), h.repo)", source), fmt.Sprintf("nullif($%d::bigint, 0)", expected),
		fmt.Sprintf("$%d::boolean", crossed)
}

// walkSeed joins each row h to the last pull request it merged through as the walk at the parameters
// source, expected and crossed takes them (walkSQL).
func walkSeed(source, expected, crossed int) string {
	return store.PullRequestMergeTargetJoinFrom(walkSQL(source, expected, crossed))
}

// walkTakesRow is whether the walk at the parameters source, expected and crossed takes the row h
// itself (walkSQL, store.WalkTakes).
func walkTakesRow(source, expected, crossed int) string {
	s, e, c := walkSQL(source, expected, crossed)
	return store.WalkTakes("h", s, e, c)
}

// walkArgs is walk as the parameters of walkSQL.
func walkArgs(walk store.RepositoryWalk) []any {
	return []any{walk.Source, walk.Expected, walk.Crossed}
}

// NewestMergeFirst orders merged rows by merge time, latest first, with missing times last.
// A higher pull request number breaks a time tie, then the repository breaks a number tie,
// so the result does not depend on the planner's row order. It is not event_at, the newest
// event's updated_at, which an edit of a pull request that merged earlier moves past a later merge.
const NewestMergeFirst = `merged_at desc nulls last, number desc, repo`

// readMerged reads the merged rows of a query whose walk is walk (walkSeed), each with whether it or
// a pull request it merged through is stored under another name than walk's source.
func readMerged(ctx context.Context, q store.Queryer, answers HeadAnswers, walk store.RepositoryWalk, what, writerSQL, answeredSQL string, args ...any) ([]MergedPullRequest, error) {
	q = headsOwner{q}
	var rows pgx.Rows
	var err error
	if answers.empty() {
		rows, err = q.Query(ctx, writerSQL, args...)
	} else {
		rows, err = q.Query(ctx, answeredSQL, append(args, answers.args()...)...)
	}
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", what, err)
	}
	defer rows.Close()
	var merged []MergedPullRequest
	for rows.Next() {
		var pull MergedPullRequest
		var renamed bool
		if err := rows.Scan(&pull.Repo, &pull.Number, &pull.BaseRef, &pull.HeadSHA, &pull.MergeCommitSHA,
			&pull.MergedAt, &pull.AttributionRule, &pull.MergedThrough, &pull.joiner.repo, &pull.joiner.number,
			&pull.joiner.head, &pull.joiner.commit, &pull.joiner.mergedAt, &pull.joiner.attributionRule, &pull.RepositoryID,
			&pull.joiner.repositoryID, &renamed); err != nil {
			return nil, fmt.Errorf("read %s: %w", what, err)
		}
		pull.OtherName = renamed || (walk.Source != "" && !strings.EqualFold(pull.Repo, walk.Source))
		merged = append(merged, pull)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read %s: %w", what, err)
	}
	return merged, nil
}

// MergeOfIssue is every merged pull request attributed to issueKey, newest merge first
// (NewestMergeFirst): the merges of the issue's work in the repository it resolves to, each on
// the branch it merged into, with the pull requests each merged through as walk takes them (a walk
// with no source starts at each row). The rows are read through pull_request_heads_issue_head's
// leading column.
func (a *Attributor) MergeOfIssue(ctx context.Context, q store.Queryer, issueKey string, walk store.RepositoryWalk, answers HeadAnswers) ([]MergedPullRequest, error) {
	return readMerged(ctx, q, answers, walk, "the merged pull requests of "+issueKey, mergeOfIssueWriterRead, mergeOfIssueAnsweredRead,
		append([]any{issueKey}, walkArgs(walk)...)...)
}

var mergeOfIssueQuery = `
	select ` + mergedColumns + ` from pull_request_heads h
	` + walkSeed(2, 3, 4) + `
	where h.issue_key = $1 and h.state = 'merged' and h.read_via is null
	order by ` + NewestMergeFirst

var mergeOfIssueWriterRead = storedHeadsWith + mergeOfIssueQuery

var mergeOfIssueAnsweredRead = "with recursive " + answeredHeadsRelation(5, "") + "\n" + mergeOfIssueQuery

// MergeIn is MergeOfIssue for repoFull, a repository issueKey does not resolve to: every merged
// pull request the issue's external links name there (linkedPullRequestTerms), newest merge
// first. A repository the issue resolves to answers none. A pull request two links name is listed
// once.
func (a *Attributor) MergeIn(ctx context.Context, q store.Queryer, issueKey, repoFull string, walk store.RepositoryWalk, answers HeadAnswers) ([]MergedPullRequest, error) {
	return readMerged(ctx, q, answers, walk, fmt.Sprintf("the merged pull requests %s links in %s", issueKey, repoFull),
		mergeInWriterRead, mergeInAnsweredRead, append([]any{issueKey, repoFull}, walkArgs(walk)...)...)
}

var (
	mergeInWriterRead   = "with recursive " + linkedPullRequestTerms() + ",\n\t" + storedHeadsRelation + "\n" + mergeInQuery
	mergeInAnsweredRead = "with recursive " + linkedPullRequestTerms() + ",\n\t" + answeredHeadsRelation(6, "") + "\n" + mergeInQuery
)

// LandingOf is every merged pull request whose head was branch, newest merge first, that walk takes
// (store.WalkTakes): the pull requests that landed branch on the base each merged into. A reader that
// follows an issue's merge on an integration branch to the default branch asks it of that branch, and
// takes the newest one whose final head holds the merge it follows. A walk
// that does not cross names takes a landing under its source's name, and one that crosses names takes
// only a landing that carries the GitHub id it expects, under any name: a rename keeps a repository's
// id. The names are compared without case, as HeadStoredAt compares them, since a row an envelope
// wrote carries GitHub's spelling; the branch is compared as it is, since a git branch name is
// case-sensitive. The rows are read through pull_request_heads_merged_head_ref and
// pull_request_heads_merged_repository_head_ref.
func LandingOf(ctx context.Context, q store.Queryer, walk store.RepositoryWalk, branch string, answers HeadAnswers) ([]MergedPullRequest, error) {
	return readMerged(ctx, q, answers, walk, fmt.Sprintf("the merged pull requests of %s from %s", walk.Source, branch),
		landingWriterRead, landingAnsweredRead, walk.Source, branch, walk.Expected, walk.Crossed)
}

var landingQuery = `
	select ` + mergedColumns + ` from pull_request_heads h
	` + walkSeed(1, 3, 4) + `
	where ` + store.WalkFinds("h", "$1::text", "$3::bigint") + ` and h.head_ref = $2 and h.state = 'merged'
		and ` + store.WalkTakes("h", "$1::text", "$3::bigint", "$4::boolean") + `
	order by ` + NewestMergeFirst

var landingWriterRead = storedHeadsWith + landingQuery

var landingAnsweredRead = "with recursive " + answeredHeadsRelation(5, "") + "\n" + landingQuery

// MergedPullRequestOf is pull request number of repo as pull_request_heads stores it where it
// merged and walk takes its row (store.WalkTakes), with the pull requests it merged through as walk
// takes them, and false where no such row is stored: the read a results read makes of a row it has
// just refreshed (Attributor.RefreshPullRequestHead, which answers only whether the refresh failed,
// and nothing where GitHub answered 404 and the row was stamped), to learn the merge commit and the
// time of merge the refresh stored. A refresh can store a pull request of a
// repository that later took the name, with another id or none, at the same name and number; a walk
// that does not take that row reads no merge. A walk with no source takes the row as it is stored.
// repo is compared without case, as LandingOf compares it.
func MergedPullRequestOf(ctx context.Context, q store.Queryer, repo string, number int, walk store.RepositoryWalk, answers HeadAnswers) (MergedPullRequest, bool, error) {
	merged, err := readMerged(ctx, q, answers, walk, fmt.Sprintf("the merged pull request %s#%d", repo, number),
		mergedPullRequestWriterRead, mergedPullRequestAnsweredRead, append([]any{repo, number}, walkArgs(walk)...)...)
	if err != nil || len(merged) == 0 {
		return MergedPullRequest{}, false, err
	}
	return merged[0], true, nil
}

var mergedPullRequestOfQuery = `
	select ` + mergedColumns + ` from pull_request_heads h
	` + walkSeed(3, 4, 5) + `
	where lower(h.repo) = lower($1) and h.number = $2 and h.state = 'merged' and ` + walkTakesRow(3, 4, 5)

var mergedPullRequestWriterRead = storedHeadsWith + mergedPullRequestOfQuery

var mergedPullRequestAnsweredRead = "with recursive " + answeredHeadsRelation(6, "") + "\n" + mergedPullRequestOfQuery

// WithoutContainedMerges is pulls without each whose merge commit another one's holds: as commit_holds
// says, or as learned says, which answers from what the request itself was told, since a request that
// may only read stores none of that. Both are asked about all of pulls, because a merge that goes
// still rules out those it holds.
func WithoutContainedMerges(ctx context.Context, q store.Queryer, repo string, pulls []MergedPullRequest, learned func(commit, merge string) bool) ([]MergedPullRequest, error) {
	if len(pulls) < 2 {
		return pulls, nil
	}
	commits := make([]string, 0, len(pulls))
	for _, pull := range pulls {
		if pull.MergeCommitSHA != "" {
			commits = append(commits, pull.MergeCommitSHA)
		}
	}
	if len(commits) < 2 {
		return pulls, nil
	}
	var contained []string
	if err := (headsOwner{q}).QueryRow(ctx, `
		select array(
			select distinct merge_sha from commit_holds
			where repo = lower($1) and holds and commit_sha <> merge_sha
				and commit_sha = any($2) and merge_sha = any($2)
		)`, repo, commits).Scan(&contained); err != nil {
		return nil, err
	}
	for _, merge := range commits {
		if slices.ContainsFunc(commits, func(commit string) bool { return commit != merge && learned(commit, merge) }) {
			contained = append(contained, merge)
		}
	}
	return slices.DeleteFunc(pulls, func(pull MergedPullRequest) bool {
		return slices.Contains(contained, pull.MergeCommitSHA)
	}), nil
}

// headForRefresh is the row of repo's pull request number as the request reads it, which a
// read-only refresh lays on as the writer's refresh stamps the row (refreshStamp). It carries the
// row's GitHub ids, so the stamp keeps them as the writer's stamp does, which writes neither.
func headForRefresh(ctx context.Context, q store.Queryer, repo string, number int, answers HeadAnswers) (PullRequestHead, bool, error) {
	q = headsOwner{q}
	var row pgx.Row
	if answers.empty() {
		row = q.QueryRow(ctx, headForRefreshWriterRead, repo, number)
	} else {
		row = q.QueryRow(ctx, headForRefreshAnsweredRead, append([]any{repo, number}, answers.args()...)...)
	}
	var head PullRequestHead
	err := row.Scan(&head.Repo, &head.Number, &head.HeadSHA, &head.HeadRef,
		&head.BaseRef, &head.State, &head.IssueKey, &head.EventAt, &head.MergeCommitSHA, &head.MergedAt,
		&head.AttributionComplete, &head.PullRepositoryID, &head.PullRequestID)
	if errors.Is(err, pgx.ErrNoRows) {
		return PullRequestHead{}, false, nil
	}
	if err != nil {
		return PullRequestHead{}, false, fmt.Errorf("read the current pull request head a refresh would stamp: %w", err)
	}
	return head, true, nil
}

const headForRefreshQuery = `
	select repo, number, head_sha, head_ref, base_ref, state, issue_key, event_at,
		merge_commit_sha, merged_at, attribution_complete, coalesce(pull_repository_id, 0), coalesce(pull_request_id, 0)
	from pull_request_heads where repo = $1 and number = $2`

const headForRefreshWriterRead = storedHeadsWith + headForRefreshQuery

var headForRefreshAnsweredRead = "with recursive " + answeredHeadsRelation(3, "") + "\n" + headForRefreshQuery

// HoldAnswer is what Dispatch can say about one commit's history holding one merge commit.
// HoldUnknown is that it cannot say now: the read failed, or the App cannot read the repository.
// It is kept apart from DoesNotHold, as BranchAnswer keeps BranchUnknown apart, because a read
// that failed is no verdict about the work.
type HoldAnswer int

const (
	// HoldUnknown is no answer: nothing stored answers, and GitHub could not be read.
	HoldUnknown HoldAnswer = iota
	// Holds is that the commit is the merge commit or a later commit whose history holds it.
	Holds
	// DoesNotHold is that the commit's history does not hold the merge commit.
	DoesNotHold
)

// String names the answer for a log line and a test's failure message.
func (a HoldAnswer) String() string {
	switch a {
	case Holds:
		return "holds"
	case DoesNotHold:
		return "does not hold"
	default:
		return "unknown"
	}
}

// CommitHolds answers whether commit's history holds merge, in repoFull, the repository of the
// commit. A stored answer answers first. Else the merge window's Git store answers where it holds
// both commits (StoreReads.Holds), with no GitHub request and no token. Else GitHub's compare of commit
// with merge (githubapp.Client.CommitOnBranch with commit as its base side: `behind` and `identical`
// say the commit holds the merge) is asked. Either answer is stored in commit_holds and kept for
// good, a no as a yes is, since two commits never change. GitHub's 422 `not_available`, a diff it
// cannot build, and its 404 `No common ancestor between`, two unrelated histories, are each such a
// no, which CommitOnBranch answers as it answers `ahead`. A read that fails is stored nowhere and
// answers HoldUnknown with that read's error, so the next read asks again: a 403 or any other 404
// (the App cannot read the repository, or the repository does not hold one of the commits) as a
// rate limit, a 5xx or a timeout does, and a client with no reader as githubapp.ErrNoAppKey. A
// failed read of commit_holds asks as a missing answer does; where the client then has no reader,
// the store read's error answers instead of githubapp.ErrNoAppKey, since that read decided the
// answer. The repository is lowercased in the key, as branch_commits keys its own
// (readBranchCommit), since one repository reaches here under GitHub's spelling and under the
// lowercased one an issue's repository is stored under. Nil reads are no store.
func (c *Branches) CommitHolds(
	ctx context.Context, pool *store.Pool, client *githubapp.Client, reads *StoreReads, repoFull, commit, merge string, now time.Time, readOnly bool,
) (HoldAnswer, error) {
	return ReadStoredHold(ctx, pool, reads, repoFull, commit, merge).Answer(ctx, pool, client, now, readOnly)
}

// HoldRead is a read of CommitHolds in its three parts, for a caller that asks GitHub about several
// pairs at once: what Dispatch holds itself (ReadStoredHold), GitHub's answer where that is none
// (AskGitHub), and the answer, which asks GitHub where nobody did and alone writes (Answer).
type HoldRead struct {
	repo, commit, merge  string
	holds, known, stored bool
	storeErr, err        error
}

// ReadStoredHold reads whether commit's history holds merge from commit_holds, and else from the
// merge window's Git store. It asks GitHub nothing and writes nothing.
func ReadStoredHold(ctx context.Context, pool *store.Pool, reads *StoreReads, repoFull, commit, merge string) *HoldRead {
	read := &HoldRead{repo: repoFull, commit: commit, merge: merge}
	err := headsOwner{pool}.QueryRow(ctx, `
		select holds from commit_holds where repo = lower($1) and commit_sha = $2 and merge_sha = $3
	`, repoFull, commit, merge).Scan(&read.holds)
	if err == nil {
		read.known, read.stored = true, true
		return read
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		read.storeErr = err
		slog.Warn("dispatch: read whether a commit holds a merge", append([]any{"repo", repoFull, "commit", commit, "merge", merge}, apirefusal.LogFields(err)...)...)
	}
	read.holds, read.known = reads.Holds(ctx, repoFull, merge, commit)
	return read
}

// Known reports whether the read needs nothing from GitHub.
func (r *HoldRead) Known() bool {
	return r.known
}

// AskGitHub asks GitHub where the read has no answer, and nothing where GitHub was asked before.
func (r *HoldRead) AskGitHub(ctx context.Context, client *githubapp.Client) {
	if r.known || r.err != nil {
		return
	}
	owner, repo, token, err := repositoryRead(ctx, client, r.repo)
	if err == nil {
		r.holds, err = client.CommitOnBranch(ctx, token, owner, repo, r.commit, r.merge)
	}
	r.known, r.err = err == nil, err
}

// Answer is the read's answer, from GitHub where the read has none yet (AskGitHub). It stores one that
// commit_holds does not have yet, unless readOnly.
func (r *HoldRead) Answer(ctx context.Context, pool *store.Pool, client *githubapp.Client, now time.Time, readOnly bool) (HoldAnswer, error) {
	r.AskGitHub(ctx, client)
	if r.err != nil {
		if !cannotSeeRepository(r.err) {
			slog.Warn("dispatch: ask whether a commit holds a merge", append([]any{"repo", r.repo, "commit", r.commit, "merge", r.merge}, apirefusal.LogFields(r.err)...)...)
		}
		if r.storeErr != nil && errors.Is(r.err, githubapp.ErrNoAppKey) {
			return HoldUnknown, r.storeErr
		}
		return HoldUnknown, r.err
	}
	if !r.stored && !readOnly {
		storeCommitHolds(ctx, pool, r.repo, r.commit, r.merge, r.holds, now)
	}
	return holdAnswerOf(r.holds), nil
}

func pairFailure(err error) bool {
	return errors.Is(err, githubapp.ErrCompareNotFound)
}

func storeCommitHolds(ctx context.Context, pool *store.Pool, repoFull, commit, merge string, holds bool, now time.Time) {
	if err := execDiscoveryWrite(ctx, pool, `
		insert into commit_holds (repo, commit_sha, merge_sha, holds, checked_at)
		values (lower($1), $2, $3, $4, $5)
		on conflict (repo, commit_sha, merge_sha) do nothing
	`, repoFull, commit, merge, holds, now); err != nil {
		slog.Warn("dispatch: record whether a commit holds a merge", append([]any{"repo", repoFull, "commit", commit, "merge", merge, "holds", holds}, apirefusal.LogFields(err)...)...)
	}
}

const storeReadBound = 5 * time.Second

type storeReadBudget struct {
	waited atomic.Int64
	ended  atomic.Bool
}

type storeReadBudgetKey struct{}

// WithStoreReadBudget gives the request ctx serves one budget for waiting on the merge window's Git
// store, which every StoreReads made under it shares (NewStoreReads): the inclusions of a close and
// the check reads of its every attempt, or each issue's reads of a write that closes several. A ctx
// that carries a budget keeps it.
func WithStoreReadBudget(ctx context.Context) context.Context {
	if _, held := ctx.Value(storeReadBudgetKey{}).(*storeReadBudget); held {
		return ctx
	}
	return context.WithValue(ctx, storeReadBudgetKey{}, &storeReadBudget{})
}

// StoreReads asks the merge window's Git store (conflicts.Client.Ancestry) whether one commit's
// history holds another. The store answers with no GitHub request and no token where it holds both
// commits. Its asks draw on one budget: the request's (WithStoreReadBudget), or their own where they
// are made outside one. The budget is storeReadBound of waiting for the worker, summed over every
// ask; an ask that fails, runs out of the budget or finds the worker busy ends it. Each later pair
// then goes to GitHub at once, so a slow, hung or busy worker delays a request by storeReadBound at
// most. A nil StoreReads, or one with no worker, is no store.
type StoreReads struct {
	worker *conflicts.Client
	budget *storeReadBudget
}

// NewStoreReads returns store reads through worker under the budget ctx carries, or under a budget
// of their own where ctx carries none. A nil worker is no store.
func NewStoreReads(ctx context.Context, worker *conflicts.Client) *StoreReads {
	budget, held := ctx.Value(storeReadBudgetKey{}).(*storeReadBudget)
	if !held {
		budget = &storeReadBudget{}
	}
	return &StoreReads{worker: worker, budget: budget}
}

// Holds answers whether commit's history holds ancestor in repoFull from the merge window's Git
// store alone. known is false where it cannot answer: no worker, no store of the repository, a
// commit the store lacks, a worker that fails, refuses, is busy or answers late, or a budget an
// earlier ask ended or spent. The caller then asks GitHub as it does with no store; a commit the
// store lacks waits for the merge window's own fetch, which this read never starts. The worker keeps
// its stores under the lowercased names the merge window is given, so the repository is sent
// lowercased.
func (s *StoreReads) Holds(ctx context.Context, repoFull, ancestor, commit string) (holds, known bool) {
	if s == nil || s.worker == nil || s.budget.ended.Load() {
		return false, false
	}
	left := storeReadBound - time.Duration(s.budget.waited.Load())
	if left <= 0 {
		s.budget.ended.Store(true)
		return false, false
	}
	asked, cancel := context.WithTimeout(ctx, left)
	defer cancel()
	started := time.Now()
	status, err := s.worker.Ancestry(asked, conflicts.AncestryRequest{Repo: strings.ToLower(repoFull), Ancestor: ancestor, Commit: commit})
	s.budget.waited.Add(int64(time.Since(started)))
	if err != nil {
		s.budget.ended.Store(true)
		slog.DebugContext(ctx, "dispatch: the merge window store did not answer a commit's ancestry",
			append([]any{"repo", repoFull, "ancestor", ancestor, "commit", commit}, apirefusal.LogFields(err)...)...)
		return false, false
	}
	switch status {
	case conflicts.AncestryHolds:
		return true, true
	case conflicts.AncestryDoesNotHold:
		return false, true
	case conflicts.AncestryBusy:
		s.budget.ended.Store(true)
	}
	return false, false
}

func holdAnswerOf(holds bool) HoldAnswer {
	if holds {
		return Holds
	}
	return DoesNotHold
}
