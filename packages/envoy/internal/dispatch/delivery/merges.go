package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// MergedPullRequest is one merged pull request as pull_request_heads stores it: what a reader
// needs to name the merge it made and to order it among others. HeadSHA is its final head, the
// commit the merge commit merged. MergeCommitSHA is "" where no write has carried it yet, and
// MergedAt nil where no write has carried the time, which a reader that orders two or more such
// rows refreshes first (api's fillMergeTimes). AttributionRule is the rule that last judged the
// row: the reconcile offers a row an older rule judged once more, and also, whatever its rule, one
// that a write left unread (UpsertPullRequestHead, ListStalePullRequestHeads).
type MergedPullRequest struct {
	Repo            string
	Number          int
	BaseRef         string
	HeadSHA         string
	MergeCommitSHA  string
	MergedAt        *time.Time
	AttributionRule int
	MergedThrough   bool
	joiner          struct {
		repo            string
		number          int
		head            string
		commit          string
		mergedAt        *time.Time
		attributionRule int
	}
}

// MergeTime is pull's row as a read orders merged pull requests by when each merged
// (api's fillMergeTimes), as AttributedHead.MergeTime is a head's.
func (pull MergedPullRequest) MergeTime() MergeTime {
	return MergeTime{Repo: pull.Repo, Number: pull.Number, MergedAt: pull.MergedAt, AttributionRule: pull.AttributionRule}
}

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
	}, true
}

const mergedColumns = `h.repo, h.number, h.base_ref, h.head_sha, h.merge_commit_sha, h.merged_at, h.attribution_rule,
	j.number is not null, coalesce(j.repo, ''), coalesce(j.number, 0), coalesce(j.head_sha, ''), coalesce(j.delivered_merge, ''),
	j.merged_at as joiner_merged_at, coalesce(j.attribution_rule, 0)`

const mergedNames = `"Repo", "Number", "BaseRef", "HeadSHA", "MergeCommitSHA", "MergedAt", "AttributionRule",
	"MergedThrough", "JoinerRepo", "JoinerNumber", "JoinerHead", "JoinerCommit", "JoinerMergedAt", "JoinerAttributionRule"`

// UnmarshalJSON reads a merged row as CloseFactsStatement folds it under mergedNames, with the joiner
// LandedMerge answers.
func (pull *MergedPullRequest) UnmarshalJSON(data []byte) error {
	var row struct {
		Repo, BaseRef, HeadSHA, MergeCommitSHA string
		Number, AttributionRule                int
		MergedAt                               *time.Time
		MergedThrough                          bool
		JoinerRepo, JoinerHead, JoinerCommit   string
		JoinerNumber, JoinerAttributionRule    int
		JoinerMergedAt                         *time.Time
	}
	if err := json.Unmarshal(data, &row); err != nil {
		return err
	}
	*pull = MergedPullRequest{Repo: row.Repo, Number: row.Number, BaseRef: row.BaseRef, HeadSHA: row.HeadSHA,
		MergeCommitSHA: row.MergeCommitSHA, MergedAt: row.MergedAt, AttributionRule: row.AttributionRule, MergedThrough: row.MergedThrough}
	pull.joiner.repo, pull.joiner.number, pull.joiner.head = row.JoinerRepo, row.JoinerNumber, row.JoinerHead
	pull.joiner.commit, pull.joiner.mergedAt, pull.joiner.attributionRule = row.JoinerCommit, row.JoinerMergedAt, row.JoinerAttributionRule
	return nil
}

// NewestMergeFirst orders merged rows by merge time, latest first, with missing times last.
// A higher pull request number breaks a time tie, then the repository breaks a number tie,
// so the result does not depend on the planner's row order. It is not event_at, the newest
// event's updated_at, which an edit of a pull request that merged earlier moves past a later merge.
const NewestMergeFirst = `merged_at desc nulls last, number desc, repo`

func readMerged(ctx context.Context, q store.Queryer, answers HeadAnswers, what, writerSQL, answeredSQL string, args ...any) ([]MergedPullRequest, error) {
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
		if err := rows.Scan(&pull.Repo, &pull.Number, &pull.BaseRef, &pull.HeadSHA, &pull.MergeCommitSHA,
			&pull.MergedAt, &pull.AttributionRule, &pull.MergedThrough, &pull.joiner.repo, &pull.joiner.number,
			&pull.joiner.head, &pull.joiner.commit, &pull.joiner.mergedAt, &pull.joiner.attributionRule); err != nil {
			return nil, fmt.Errorf("read %s: %w", what, err)
		}
		merged = append(merged, pull)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read %s: %w", what, err)
	}
	return merged, nil
}

// MergeOfIssue is every merged pull request attributed to issueKey, newest merge first
// (NewestMergeFirst): the merges of the issue's work in the repository it resolves to, each on
// the branch it merged into. The rows are read through pull_request_heads_issue_head's leading
// column.
func (a *Attributor) MergeOfIssue(ctx context.Context, q store.Queryer, issueKey string, answers HeadAnswers) ([]MergedPullRequest, error) {
	return readMerged(ctx, q, answers, "the merged pull requests of "+issueKey, mergeOfIssueWriterRead, mergeOfIssueAnsweredRead, issueKey)
}

const mergeOfIssueQuery = `
	select ` + mergedColumns + ` from pull_request_heads h
	` + store.PullRequestMergeTargetJoin + `
	where h.issue_key = $1 and h.state = 'merged' and h.read_via is null
	order by ` + NewestMergeFirst

const mergeOfIssueWriterRead = storedHeadsWith + mergeOfIssueQuery

var mergeOfIssueAnsweredRead = "with recursive " + answeredHeadsRelation(2, "") + "\n" + mergeOfIssueQuery

// MergeIn is MergeOfIssue for repoFull, a repository issueKey does not resolve to: every merged
// pull request the issue's external links name there (linkedPullRequestTerms), newest merge
// first. A repository the issue resolves to answers none. A pull request two links name is listed
// once.
func (a *Attributor) MergeIn(ctx context.Context, q store.Queryer, issueKey, repoFull string, answers HeadAnswers) ([]MergedPullRequest, error) {
	return readMerged(ctx, q, answers, fmt.Sprintf("the merged pull requests %s links in %s", issueKey, repoFull),
		mergeInWriterRead, mergeInAnsweredRead, issueKey, repoFull)
}

var (
	mergeInWriterRead   = "with recursive " + linkedPullRequestTerms() + ",\n\t" + storedHeadsRelation + "\n" + mergeInQuery
	mergeInAnsweredRead = "with recursive " + linkedPullRequestTerms() + ",\n\t" + answeredHeadsRelation(3, "") + "\n" + mergeInQuery
)

// LandingOf is every merged pull request of repo whose head was branch, newest merge first: the
// pull requests that landed branch on the base each merged into. A reader that follows an
// issue's merge on an integration branch to the default branch asks it of that branch, and takes
// the newest one whose final head holds the merge it follows (api/results_merge.go). repo is
// compared without case, as HeadStoredAt compares it, since a row an envelope wrote carries
// GitHub's spelling; the branch is compared as it is, since a git branch name is case-sensitive.
func LandingOf(ctx context.Context, q store.Queryer, repo, branch string, answers HeadAnswers) ([]MergedPullRequest, error) {
	return readMerged(ctx, q, answers, fmt.Sprintf("the merged pull requests of %s from %s", repo, branch),
		landingWriterRead, landingAnsweredRead, repo, branch)
}

const landingQuery = `
	select ` + mergedColumns + ` from pull_request_heads h
	` + store.PullRequestMergeTargetJoin + `
	where lower(h.repo) = lower($1) and h.head_ref = $2 and h.state = 'merged'
	order by ` + NewestMergeFirst

const landingWriterRead = storedHeadsWith + landingQuery

var landingAnsweredRead = "with recursive " + answeredHeadsRelation(3, "") + "\n" + landingQuery

// MergedPullRequestOf is pull request number of repo as pull_request_heads stores it where it
// merged, and false where no merged row of it is stored: the read a results read makes of a row
// it has just refreshed (Attributor.RefreshPullRequestHead, which answers only whether the
// refresh failed, and nothing where GitHub answered 404 and the row was stamped), to learn the
// merge commit and the time of merge the refresh stored (api/results_merge.go). repo is compared
// without case, as LandingOf compares it.
func MergedPullRequestOf(ctx context.Context, q store.Queryer, repo string, number int, answers HeadAnswers) (MergedPullRequest, bool, error) {
	merged, err := readMerged(ctx, q, answers, fmt.Sprintf("the merged pull request %s#%d", repo, number),
		mergedPullRequestWriterRead, mergedPullRequestAnsweredRead, repo, number)
	if err != nil || len(merged) == 0 {
		return MergedPullRequest{}, false, err
	}
	return merged[0], true, nil
}

const mergedPullRequestOfQuery = `
	select ` + mergedColumns + ` from pull_request_heads h
	` + store.PullRequestMergeTargetJoin + `
	where lower(h.repo) = lower($1) and h.number = $2 and h.state = 'merged'`

const mergedPullRequestWriterRead = storedHeadsWith + mergedPullRequestOfQuery

var mergedPullRequestAnsweredRead = "with recursive " + answeredHeadsRelation(3, "") + "\n" + mergedPullRequestOfQuery

// WithoutContainedMerges drops each of pulls whose merge commit storage says the merge commit of
// another of pulls holds, deciding from the stored rows as WithoutContainedMergesIn does with an
// index that covers every merge commit.
func WithoutContainedMerges(ctx context.Context, q store.Queryer, repo string, pulls []MergedPullRequest) ([]MergedPullRequest, error) {
	commits := containmentCommits(pulls)
	if len(commits) < 2 {
		return pulls, nil
	}
	rows, err := q.Query(ctx, `select stored.commit_sha, stored.merge_sha from commit_holds stored where `+
		containmentEdgesSQL("stored", "lower($1)", "$2::text[]"), repo, commits)
	if err != nil {
		return nil, err
	}
	edges, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) ([2]string, error) {
		var edge [2]string
		err := row.Scan(&edge[0], &edge[1])
		return edge, err
	})
	if err != nil {
		return nil, err
	}
	return filterContainedMerges(pulls, CloseContainmentFact{Merges: commits, Edges: edges}.Index().contained(commits)), nil
}

// WithoutContainedMergesIn drops each of pulls whose merge commit the merge commit of another of
// pulls holds. Where one of indexes covers every merge commit of pulls, its stored edges alone
// decide. Otherwise each pair of two merge commits is answered by the first index covering both, or
// else by holds: whether commit holds merge, and false for read where it read no answer of that
// pair. It returns no pulls and each pair neither answers where there is one.
func WithoutContainedMergesIn(pulls []MergedPullRequest, indexes []ContainmentIndex,
	holds func(commit, merge string) (held, read bool),
) ([]MergedPullRequest, [][2]string) {
	commits := containmentCommits(pulls)
	if len(commits) < 2 {
		return pulls, nil
	}
	for _, index := range indexes {
		if index.covers(commits) {
			return filterContainedMerges(pulls, index.contained(commits)), nil
		}
	}
	var contained map[string]bool
	var unread [][2]string
	for _, commit := range commits {
		for _, merge := range commits {
			if commit == merge {
				continue
			}
			held, read := answerIn(indexes, commit, merge)
			if !read {
				held, read = holds(commit, merge)
			}
			switch {
			case !read:
				unread = append(unread, [2]string{commit, merge})
			case held:
				if contained == nil {
					contained = map[string]bool{}
				}
				contained[merge] = true
			}
		}
	}
	if len(unread) > 0 {
		return nil, unread
	}
	return filterContainedMerges(pulls, contained), nil
}

func answerIn(indexes []ContainmentIndex, commit, merge string) (held, read bool) {
	for _, index := range indexes {
		if held, read = index.answer(commit, merge); read {
			return held, read
		}
	}
	return false, false
}

func filterContainedMerges(pulls []MergedPullRequest, contained map[string]bool) []MergedPullRequest {
	if len(contained) == 0 {
		return pulls
	}
	return slices.DeleteFunc(pulls, func(pull MergedPullRequest) bool {
		return contained[pull.MergeCommitSHA]
	})
}

func containmentCommits(pulls []MergedPullRequest) []string {
	if len(pulls) < 2 {
		return nil
	}
	commits := make([]string, 0, len(pulls))
	for _, pull := range pulls {
		if pull.MergeCommitSHA != "" {
			commits = append(commits, pull.MergeCommitSHA)
		}
	}
	return commits
}

func headForRefresh(ctx context.Context, q store.Queryer, repo string, number int, answers HeadAnswers) (PullRequestHead, bool, error) {
	var row pgx.Row
	if answers.empty() {
		row = q.QueryRow(ctx, headForRefreshWriterRead, repo, number)
	} else {
		row = q.QueryRow(ctx, headForRefreshAnsweredRead, append([]any{repo, number}, answers.args()...)...)
	}
	var head PullRequestHead
	err := row.Scan(&head.Repo, &head.Number, &head.HeadSHA, &head.HeadRef,
		&head.BaseRef, &head.State, &head.IssueKey, &head.EventAt, &head.MergeCommitSHA, &head.MergedAt,
		&head.AttributionComplete)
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
		merge_commit_sha, merged_at, attribution_complete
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
// commit. A stored answer answers first; else GitHub's compare of commit with merge
// (githubapp.Client.CommitOnBranch with commit as its base side: `behind` and `identical` say the
// commit holds the merge) is asked, and its answer stored in commit_holds and kept for good, a no
// as a yes is, since two commits never change. GitHub's 422 `not_available`, a diff it cannot
// build, and its 404 `No common ancestor between`, two unrelated histories, are each such a no, which
// CommitOnBranch answers as it answers `ahead`. A read that fails is stored nowhere and answers
// HoldUnknown with that read's error, so the next read asks GitHub again: a 403 or any other 404 (the
// App cannot read the repository, or the repository does not hold one of the commits) as a rate
// limit, a 5xx or a timeout does, and a client with no reader as githubapp.ErrNoAppKey. A failed read
// of commit_holds asks GitHub as a missing answer does; where the client then has no reader, the
// store read's error answers instead of githubapp.ErrNoAppKey, since that read decided the answer.
// The repository is lowercased in the key, as branch_commits keys its own (readBranchCommit), since
// one repository reaches here under GitHub's spelling and under the lowercased one an issue's
// repository is stored under. It also returns whether it stored the answer and the answer the
// original database lookup held, or HoldUnknown when it held none.
func (c *Branches) CommitHolds(
	ctx context.Context, pool *store.Pool, client *githubapp.Client, repoFull, commit, merge string, now time.Time, readOnly bool,
) (answer HoldAnswer, stored bool, before HoldAnswer, err error) {
	before, storeErr := StoredCommitHold(ctx, pool, repoFull, commit, merge)
	if storeErr != nil {
		slog.Warn("dispatch: read whether a commit holds a merge", append([]any{"repo", repoFull, "commit", commit, "merge", merge}, apirefusal.LogFields(storeErr)...)...)
	} else if before != HoldUnknown {
		return before, false, before, nil
	}
	var holds bool
	owner, repo, token, err := repositoryRead(ctx, client, repoFull)
	if err == nil {
		holds, err = client.CommitOnBranch(ctx, token, owner, repo, commit, merge)
	}
	if err != nil {
		if !cannotSeeRepository(err) {
			slog.Warn("dispatch: ask whether a commit holds a merge", append([]any{"repo", repoFull, "commit", commit, "merge", merge}, apirefusal.LogFields(err)...)...)
		}
		if storeErr != nil && errors.Is(err, githubapp.ErrNoAppKey) {
			return HoldUnknown, false, before, storeErr
		}
		return HoldUnknown, false, before, err
	}
	if readOnly {
		return holdAnswerOf(holds), false, before, nil
	}
	return holdAnswerOf(holds), storeCommitHolds(ctx, pool, repoFull, commit, merge, holds, now), before, nil
}

// StoredCommitHold reads storage's answer of whether commit's history holds merge in repoFull,
// with no GitHub request: HoldUnknown where storage holds none.
func StoredCommitHold(ctx context.Context, q store.Queryer, repoFull, commit, merge string) (HoldAnswer, error) {
	var holds bool
	err := q.QueryRow(ctx, `
		select holds from commit_holds where repo = lower($1) and commit_sha = $2 and merge_sha = $3
	`, repoFull, commit, merge).Scan(&holds)
	switch {
	case err == nil:
		return holdAnswerOf(holds), nil
	case errors.Is(err, pgx.ErrNoRows):
		return HoldUnknown, nil
	default:
		return HoldUnknown, err
	}
}

// StoreCommitHoldAnswer stores an already-read ancestry answer without making a GitHub request.
// HoldUnknown stores nothing. A conflicting immutable answer already in storage is kept.
func StoreCommitHoldAnswer(ctx context.Context, pool *store.Pool, repo, commit, merge string, answer HoldAnswer, now time.Time) bool {
	if answer == HoldUnknown {
		return false
	}
	return storeCommitHolds(ctx, pool, repo, commit, merge, answer == Holds, now)
}

func pairFailure(err error) bool {
	return errors.Is(err, githubapp.ErrCompareNotFound)
}

// storeCommitHolds stores whether commit holds merge in repoFull, once. A first answer owes a
// close-inputs mark to each refused close that reads the commit or the merge (store.OweCloseInputs).
func storeCommitHolds(ctx context.Context, pool *store.Pool, repoFull, commit, merge string, holds bool, now time.Time) bool {
	if err := duty.WriteFenced(store.AsideFromRequest(ctx), pool, pgx.TxOptions{}, func(tx pgx.Tx) error {
		written, err := tx.Exec(ctx, `
			insert into commit_holds (repo, commit_sha, merge_sha, holds, checked_at)
			values (lower($1), $2, $3, $4, $5)
			on conflict (repo, commit_sha, merge_sha) do nothing
		`, repoFull, commit, merge, holds, now)
		if err != nil || written.RowsAffected() == 0 {
			return err
		}
		repo := strings.ToLower(repoFull)
		return store.RunWrite(ctx, tx, store.OweCloseInputs(ctx, store.CloseInputs{Input: model.CloseInputCommitHold,
			Repos: []string{repo, repo}, Commits: []string{commit, merge}}))
	}); err != nil {
		slog.Warn("dispatch: record whether a commit holds a merge", append([]any{"repo", repoFull, "commit", commit, "merge", merge, "holds", holds}, apirefusal.LogFields(err)...)...)
		return false
	}
	return true
}

func holdAnswerOf(holds bool) HoldAnswer {
	if holds {
		return Holds
	}
	return DoesNotHold
}
