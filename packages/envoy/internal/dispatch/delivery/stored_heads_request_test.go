//go:build testhooks

package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubsend"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	hiddenHeadProject  = "PRIV"
	hiddenHeadIssue    = "PRIV-1"
	openHeadRepo       = "acme/open-tools"
	storedOwnPull      = 7
	storedHiddenPull   = 8
	mergedOwnPull      = 9
	mergedHiddenPull   = 10
	namedOwnPull       = 21
	namedHiddenPull    = 22
	importedPull       = 23
	openRepoOwnPull    = 5
	openRepoHiddenPull = 6
)

var (
	storedOwnHead      = strings.Repeat("a1", 20)
	formerOwnHead      = strings.Repeat("a0", 20)
	storedHiddenHead   = strings.Repeat("b1", 20)
	movedHiddenHead    = strings.Repeat("b2", 20)
	mergedOwnHead      = strings.Repeat("c1", 20)
	mergedHiddenHead   = strings.Repeat("c2", 20)
	ownMerge           = strings.Repeat("d1", 20)
	hiddenMerge        = strings.Repeat("d2", 20)
	namedHead          = strings.Repeat("e1", 20)
	importedHead       = strings.Repeat("e2", 20)
	openRepoOwnHead    = strings.Repeat("f1", 20)
	openRepoHiddenHead = strings.Repeat("f2", 20)
	openRepoMerge      = strings.Repeat("f3", 20)

	storedHeadsTables = []string{
		"branch_commits", "commit_holds", "commit_pull_reads", "merge_bot_pull_request_claims", "pull_request_former_heads", "pull_request_heads", "pull_request_link_reads",
	}
	refusedTables = []string{
		"applied_deliveries", "branch_commits", "check_states_owed", "commit_holds", "commit_pull_reads", "merge_window_repositories", "project_repository_ids",
		"pull_request_link_reads", "repository_default_branches", "workflow_task_pull_requests",
	}
)

type storedHeadsRig struct {
	pool       *store.Pool
	own        string
	at         time.Time
	mux        *http.ServeMux
	client     *githubapp.Client
	broker     *events.Broker
	branches   *Branches
	attributor *Attributor
}

func (rig *storedHeadsRig) head(number int, sha, issue string) PullRequestHead {
	head := attributedHeadRow(number, &issue, sourceTitleBody)
	head.HeadSHA, head.EventAt = sha, &rig.at
	return head
}

func newStoredHeadsRig(t *testing.T, at time.Time) *storedHeadsRig {
	t.Helper()
	pool, ctx := deliveryTestPool(t)
	storetest.CloseTables(t, &store.Store{Pool: pool}, storedHeadsTables...)
	if _, err := pool.Exec(ctx, "revoke all on "+strings.Join(refusedTables, ", ")+" from "+store.RequestRole+", "+store.OpenRole); err != nil {
		t.Fatal(err)
	}
	rig := &storedHeadsRig{pool: pool, own: seedHeadIssue(t, ctx, pool, 6), at: at, broker: events.NewBroker(), branches: &Branches{}, attributor: NewAttributor()}
	seedProjectRepository(t, ctx, pool, hiddenHeadProject, "Private", deliveryRepo)
	for _, statement := range []string{
		`update projects set visibility = 'private' where key = '` + hiddenHeadProject + `'`,
		`insert into issues (key, project_key, number, title, status, created_by, rank)
			values ('` + hiddenHeadIssue + `', '` + hiddenHeadProject + `', 1, 'Hidden', 'todo', '{"kind":"user","id":"alice"}', 'a')`,
		`insert into repo_projects (repo, project, is_default, created_by)
			values ('` + deliveryRepo + `', '` + hiddenHeadProject + `', false, '{"kind":"user","id":"alice"}'),
				('` + openHeadRepo + `', '` + deliveryProject + `', false, '{"kind":"user","id":"alice"}')`,
		`insert into applied_deliveries (delivery_id, effect) values ('a-heard-event', 'pull_request_event')`,
	} {
		if _, err := pool.Exec(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	mergedOwn, mergedHidden := rig.head(mergedOwnPull, mergedOwnHead, rig.own), rig.head(mergedHiddenPull, mergedHiddenHead, hiddenHeadIssue)
	mergedOwn.State, mergedOwn.MergeCommitSHA, mergedOwn.MergedAt = "merged", ownMerge, &at
	mergedHidden.State, mergedHidden.MergeCommitSHA, mergedHidden.MergedAt = "merged", hiddenMerge, &at
	inOpenRepo := func(number int, sha, issue string) PullRequestHead {
		head := rig.head(number, sha, issue)
		head.Repo, head.URL = openHeadRepo, fmt.Sprintf("https://github.com/%s/pull/%d", openHeadRepo, number)
		head.PullRepositoryID, head.PullRequestID = testRepositoryID(openHeadRepo), testPullRequestID(openHeadRepo, number)
		return head
	}
	mergedInOpenRepo := inOpenRepo(openRepoHiddenPull, openRepoHiddenHead, hiddenHeadIssue)
	mergedInOpenRepo.State, mergedInOpenRepo.MergeCommitSHA, mergedInOpenRepo.MergedAt = "merged", openRepoMerge, &at
	for _, head := range []PullRequestHead{
		rig.head(storedOwnPull, storedOwnHead, rig.own), rig.head(storedHiddenPull, storedHiddenHead, hiddenHeadIssue), mergedOwn, mergedHidden,
		inOpenRepo(openRepoOwnPull, openRepoOwnHead, rig.own), mergedInOpenRepo,
	} {
		if err := UpsertPullRequestHead(ctx, pool, rig.broker, head); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := pool.Exec(ctx, `insert into pull_request_former_heads (repo, number, head_sha) values ($1, $2, $3)`, deliveryRepo, storedOwnPull, formerOwnHead); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into commit_holds (repo, commit_sha, merge_sha, holds, checked_at) values ($1, $2, $3, true, now())`, deliveryRepo, hiddenMerge, ownMerge); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'github')`, rig.own, mergedInOpenRepo.URL); err != nil {
		t.Fatal(err)
	}

	pull := func(number int, sha, issue string) map[string]any {
		repository := map[string]any{"full_name": deliveryRepo}
		return map[string]any{
			"number": number, "title": issue + ": the work", "body": "", "html_url": fmt.Sprintf("https://github.com/%s/pull/%d", deliveryRepo, number),
			"user": map[string]any{"login": "octocat"}, "state": "open", "merged": false, "updated_at": "2026-12-01T00:00:00Z",
			"head": map[string]any{"ref": "topic", "sha": sha, "repo": repository},
			"base": map[string]any{"ref": "main", "repo": repository},
		}
	}
	commit := map[string]any{"sha": movedHiddenHead, "commit": map[string]any{"message": "feat: the work", "author": map[string]any{"date": "2026-12-01T00:00:00Z"}}}
	fake := newFakeGitHub(t)
	for path, answer := range map[string]any{
		"":                                 map[string]any{"id": testRepositoryID(deliveryRepo), "full_name": deliveryRepo, "default_branch": "main"},
		"/commits/" + namedHead + "/pulls": []any{pull(namedOwnPull, namedHead, rig.own), pull(namedHiddenPull, namedHead, hiddenHeadIssue)},
		fmt.Sprintf("/pulls/%d", storedHiddenPull): pull(storedHiddenPull, movedHiddenHead, hiddenHeadIssue),
		fmt.Sprintf("/pulls/%d", importedPull):     pull(importedPull, importedHead, rig.own),
		"/pulls/{number}/commits":                  []any{commit},
		"/compare/{basehead}":                      map[string]any{"status": "behind", "total_commits": 1, "commits": []any{commit}},
	} {
		fake.handle("GET /repos/"+deliveryRepo+path, func(w http.ResponseWriter, _ *http.Request) { mustEncode(t, w, answer) })
	}
	rig.mux, rig.client = fake.mux, fake.newTestClient()
	return rig
}

type storedHeadsStep struct {
	name        string
	asksGitHub  bool
	namesHidden bool
	run         func(ctx context.Context, rig *storedHeadsRig, pool *store.Pool) (any, error)
}

func withHeads(pulls CommitPulls, err error) (any, error) { return []any{pulls, pulls.heads}, err }

func storedHeadsSteps() []storedHeadsStep {
	var none HeadAnswers
	walk := store.RepositoryWalk{Source: deliveryRepo, Expected: testRepositoryID(deliveryRepo)}
	both := []MergedPullRequest{
		{Repo: deliveryRepo, Number: mergedOwnPull, MergeCommitSHA: ownMerge}, {Repo: deliveryRepo, Number: mergedHiddenPull, MergeCommitSHA: hiddenMerge},
	}
	inTransaction := func(ctx context.Context, pool *store.Pool, run func(pgx.Tx) (any, error)) (answer any, err error) {
		err = pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) (err error) {
			answer, err = run(tx)
			return err
		})
		return answer, err
	}
	compared := func(answer BranchAnswer, _ StoredBranchObservation) any { return answer.String() }
	return []storedHeadsStep{
		{name: "the heads of an issue", run: func(ctx context.Context, rig *storedHeadsRig, pool *store.Pool) (any, error) {
			return rig.attributor.HeadsAttributedTo(ctx, pool, rig.own, none, nil, nil)
		}},
		{name: "the heads of an issue in a transaction", run: func(ctx context.Context, rig *storedHeadsRig, pool *store.Pool) (any, error) {
			return inTransaction(ctx, pool, func(tx pgx.Tx) (any, error) {
				return rig.attributor.HeadsAttributedTo(ctx, tx, rig.own, none, nil, nil)
			})
		}},
		{name: "the repository of two heads", run: func(ctx context.Context, rig *storedHeadsRig, pool *store.Pool) (any, error) {
			return rig.attributor.SharedPullRequestHeadRepo(ctx, pool, rig.own, formerOwnHead, storedOwnHead)
		}},
		{name: "whether a commit heads an issue's pull request", run: func(ctx context.Context, rig *storedHeadsRig, pool *store.Pool) (any, error) {
			return rig.attributor.HeadAttributedTo(ctx, pool, rig.own, storedOwnHead)
		}},
		{name: "the newest head of an issue", run: func(ctx context.Context, rig *storedHeadsRig, pool *store.Pool) (any, error) {
			newest, found, err := NewestPullRequestHead(ctx, pool, rig.own, none)
			return []any{newest, found}, err
		}},
		{name: "whether the head of a hidden issue's pull request is stored", run: func(ctx context.Context, rig *storedHeadsRig, pool *store.Pool) (any, error) {
			stored, unattributed, err := HeadStoredAt(ctx, pool, deliveryRepo, storedHiddenHead, rig.own, none)
			return []bool{stored, unattributed}, err
		}},
		{name: "whether the head of a hidden issue's pull request is stored, in a repository that the caller sees", run: func(ctx context.Context, rig *storedHeadsRig, pool *store.Pool) (any, error) {
			stored, unattributed, err := HeadStoredAt(ctx, pool, openHeadRepo, openRepoHiddenHead, rig.own, none)
			return []bool{stored, unattributed}, err
		}},
		{name: "the merge of an issue", run: func(ctx context.Context, rig *storedHeadsRig, pool *store.Pool) (any, error) {
			return rig.attributor.MergeOfIssue(ctx, pool, rig.own, walk, none)
		}},
		{name: "the merge that an issue links in another repository", run: func(ctx context.Context, rig *storedHeadsRig, pool *store.Pool) (any, error) {
			linked := store.RepositoryWalk{Source: openHeadRepo, Expected: testRepositoryID(openHeadRepo)}
			return rig.attributor.MergeIn(ctx, pool, rig.own, openHeadRepo, linked, none)
		}},
		{name: "the landing on a branch", run: func(ctx context.Context, _ *storedHeadsRig, pool *store.Pool) (any, error) {
			return LandingOf(ctx, pool, walk, "legion/work", none)
		}},
		{name: "a merged pull request by its number", run: func(ctx context.Context, _ *storedHeadsRig, pool *store.Pool) (any, error) {
			merged, found, err := MergedPullRequestOf(ctx, pool, deliveryRepo, mergedHiddenPull, walk, none)
			return []any{merged, found}, err
		}},
		{name: "the merges that no other contains", run: func(ctx context.Context, _ *storedHeadsRig, pool *store.Pool) (any, error) {
			return WithoutContainedMerges(ctx, pool, deliveryRepo, both)
		}},
		{name: "the heads that a merge bot's claim names", run: func(ctx context.Context, rig *storedHeadsRig, pool *store.Pool) (any, error) {
			return MergeBotClaimedHeads(ctx, pool, deliveryRepo, rig.own, storedOwnPull, []int{storedOwnPull})
		}},
		{name: "the id of an issue's repository", run: func(ctx context.Context, rig *storedHeadsRig, pool *store.Pool) (any, error) {
			return IssueRepositoryID(ctx, pool, rig.own)
		}},
		{name: "that an issue's project holds the id of its repository", run: func(ctx context.Context, rig *storedHeadsRig, pool *store.Pool) (any, error) {
			return inTransaction(ctx, pool, func(tx pgx.Tx) (any, error) {
				held, reason, err := RepositoryIDHeld(ctx, tx, rig.own, testRepositoryID(deliveryRepo))
				if err == nil && !held {
					err = errors.New(reason)
				}
				return held, err
			})
		}},
		{name: "why an issue's project doesn't hold the id of another repository", run: func(ctx context.Context, rig *storedHeadsRig, pool *store.Pool) (any, error) {
			return inTransaction(ctx, pool, func(tx pgx.Tx) (any, error) {
				_, reason, err := RepositoryIDHeld(ctx, tx, rig.own, testRepositoryID(openHeadRepo))
				return reason, err
			})
		}},
		{name: "whether GitHub's events arrive", run: func(ctx context.Context, _ *storedHeadsRig, pool *store.Pool) (any, error) {
			return PullRequestEventsArrive(ctx, pool)
		}},
		{name: "the pull requests of a commit", asksGitHub: true, namesHidden: true, run: func(ctx context.Context, rig *storedHeadsRig, pool *store.Pool) (any, error) {
			return withHeads(rig.attributor.ReadCommitPulls(ctx, pool, rig.client, nil, deliveryRepo, namedHead, rig.at))
		}},
		{name: "a hidden issue's pull request", asksGitHub: true, namesHidden: true, run: func(ctx context.Context, rig *storedHeadsRig, pool *store.Pool) (any, error) {
			return withHeads(rig.attributor.ReadPullRequestHead(ctx, pool, rig.client, nil, deliveryRepo, storedHiddenPull, rig.at, none))
		}},
		{name: "a task's own pull request", asksGitHub: true, run: func(ctx context.Context, rig *storedHeadsRig, pool *store.Pool) (any, error) {
			head, err := rig.attributor.ReadOriginalTaskPull(ctx, pool, rig.client, deliveryRepo, importedPull, rig.at)
			if err != nil {
				return nil, err
			}
			return inTransaction(ctx, pool, func(tx pgx.Tx) (any, error) {
				own, err := TaskPullAttributedTo(ctx, tx, head.PullRequestHead, rig.own)
				return []any{head.PullRequestHead, head.CreditedToAnother(rig.own), own}, err
			})
		}},
		{name: "store what GitHub names for a commit", asksGitHub: true, run: func(ctx context.Context, rig *storedHeadsRig, pool *store.Pool) (any, error) {
			written, atHead, err := rig.attributor.ReadThroughCommitPulls(ctx, pool, rig.client, rig.broker, deliveryRepo, namedHead, rig.at)
			return []any{written, atHead}, err
		}},
		{name: "refresh a hidden issue's pull request", asksGitHub: true, run: func(ctx context.Context, rig *storedHeadsRig, pool *store.Pool) (any, error) {
			return nil, rig.attributor.RefreshPullRequestHead(ctx, pool, rig.client, rig.broker, nil, deliveryRepo, storedHiddenPull, rig.at)
		}},
		{name: "ask whether a commit holds a merge", asksGitHub: true, run: func(ctx context.Context, rig *storedHeadsRig, pool *store.Pool) (any, error) {
			holds, err := rig.branches.CommitHolds(ctx, pool, rig.client, nil, deliveryRepo, namedHead, ownMerge, rig.at, false)
			return holds.String(), err
		}},
		{name: "read that a commit holds a merge", run: func(ctx context.Context, rig *storedHeadsRig, pool *store.Pool) (any, error) {
			holds, err := rig.branches.CommitHolds(ctx, pool, nil, nil, deliveryRepo, namedHead, ownMerge, rig.at, true)
			return holds.String(), err
		}},
		{name: "ask whether a commit is on the default branch", asksGitHub: true, run: func(ctx context.Context, rig *storedHeadsRig, pool *store.Pool) (any, error) {
			write := &BranchWrite{Pool: pool, Broker: rig.broker}
			return compared(rig.branches.ObserveCommitOnBranch(ctx, write, pool, rig.client, none, nil, deliveryRepo, DefaultBranch, ownMerge, rig.at, nil)), nil
		}},
		{name: "compare a commit with the default branch ahead of its use", asksGitHub: true, run: func(ctx context.Context, rig *storedHeadsRig, pool *store.Pool) (any, error) {
			fetched := rig.branches.PrefetchDefaultBranchCommit(ctx, pool, rig.client, none, nil, deliveryRepo, "main", namedHead, rig.at)
			if fetched == nil {
				return nil, fmt.Errorf("nothing was compared")
			}
			return []any{fetched.onBranch, fetched.err}, nil
		}},
		{name: "read that a commit is on the default branch", run: func(ctx context.Context, rig *storedHeadsRig, pool *store.Pool) (any, error) {
			answer, observed := rig.branches.ObserveCommitOnBranch(ctx, nil, pool, nil, none, nil, deliveryRepo, "main", ownMerge, rig.at, nil)
			current, err := observed.StillCurrent(ctx, pool, deliveryRepo, ownMerge, rig.at)
			return []any{answer.String(), observed.ReusedMembership(), current}, err
		}},
		{name: "move a hidden issue's pull request to another issue", run: func(ctx context.Context, rig *storedHeadsRig, pool *store.Pool) (any, error) {
			later := rig.at.Add(time.Minute)
			head := rig.head(namedHiddenPull, movedHiddenHead, rig.own)
			head.EventAt = &later
			return nil, UpsertPullRequestHead(ctx, pool, rig.broker, head)
		}},
		{name: "stamp a pull request as read", run: func(ctx context.Context, rig *storedHeadsRig, pool *store.Pool) (any, error) {
			marks, err := unreadMarksMade(ctx, pool)
			if err != nil {
				return nil, err
			}
			return marks, MarkPullRequestHeadChecked(ctx, pool, deliveryRepo, storedOwnPull, marks, rig.at)
		}},
		{name: "record that GitHub answered for two commits", run: func(ctx context.Context, rig *storedHeadsRig, pool *store.Pool) (any, error) {
			if err := RecordCommitPullAnswered(ctx, pool, deliveryRepo, storedOwnHead, rig.at.Add(-time.Hour), rig.at.Add(-2*time.Hour), false); err != nil {
				return nil, err
			}
			return nil, RecordCommitPullAnswered(ctx, pool, deliveryRepo, namedHead, rig.at.Add(time.Hour), rig.at, false)
		}},
		{name: "forget the answers that ended", run: func(ctx context.Context, rig *storedHeadsRig, pool *store.Pool) (any, error) {
			return nil, SweepCommitPullReads(ctx, pool, rig.at)
		}},
		{name: "which commits GitHub answered for", run: func(ctx context.Context, rig *storedHeadsRig, pool *store.Pool) (any, error) {
			answered, err := AnsweredCommitPulls(ctx, pool, []string{storedOwnHead, namedHead}, rig.at)
			return fmt.Sprint(answered), err
		}},
		{name: "ask for the whole CI of a head", run: func(ctx context.Context, _ *storedHeadsRig, pool *store.Pool) (any, error) {
			return nil, RequestCIWholeReads(ctx, pool, []CIWholeRead{{Repo: deliveryRepo, Number: storedOwnPull, SHA: storedOwnHead}})
		}},
		{name: "ask for the whole CI of a head in a transaction", run: func(ctx context.Context, _ *storedHeadsRig, pool *store.Pool) (any, error) {
			return inTransaction(ctx, pool, func(tx pgx.Tx) (any, error) {
				return nil, RequestCIWholeReads(ctx, tx, []CIWholeRead{{Repo: deliveryRepo, Number: storedOwnPull, SHA: storedOwnHead}})
			})
		}},
		{name: "store an imported pull request", namesHidden: true, run: func(ctx context.Context, rig *storedHeadsRig, pool *store.Pool) (any, error) {
			return inTransaction(ctx, pool, func(tx pgx.Tx) (any, error) {
				head := rig.head(storedHiddenPull, importedHead, rig.own)
				head.PullRequestID = testPullRequestID(deliveryRepo, importedPull)
				later := rig.at.Add(2 * time.Minute)
				head.EventAt = &later
				if err := LockPullRequestHeadWrites(ctx, tx, []report.ResultPullRequest{{
					Repository: head.Repo, Number: head.Number, RepositoryID: head.PullRepositoryID, PullID: head.PullRequestID,
				}}); err != nil {
					return nil, err
				}
				moved, err := RecordObservedTaskPullHead(ctx, tx, rig.broker, head)
				var told []string
				for _, event := range moved {
					told = append(told, event.Type+" of "+*event.IssueKey)
				}
				return told, err
			})
		}},
	}
}

var storedTimes = regexp.MustCompile(`\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(\.\d+)?(Z|[+-]\d\d:\d\d)`)

func storedHeadsRows(t *testing.T, rig *storedHeadsRig) string {
	t.Helper()
	var all []string
	for _, table := range []string{
		"pull_request_heads", "pull_request_former_heads", "commit_pull_reads", "branch_commits", "commit_holds", "merge_bot_pull_request_claims",
		"repository_default_branches", "events", "(select share, sum(used) as used from github_send_allowances group by share)",
	} {
		var rows string
		if err := rig.pool.QueryRow(t.Context(), `select coalesce(string_agg(row, E'\n' order by row), '')
			from (select (to_jsonb(stored) - array['writer_person', 'writer_project', 'writer_recorded'])::text as row from `+table+` stored) held`).Scan(&rows); err != nil {
			t.Fatalf("read %s: %v", table, err)
		}
		all = append(all, table+"\n"+rows)
	}
	return storedTimes.ReplaceAllString(strings.Join(all, "\n"), "a time")
}

func runStoredHeadsSteps(t *testing.T, ctx context.Context, rig *storedHeadsRig, pool *store.Pool) (answers []string, rows string) {
	t.Helper()
	knowCommitPullInstallation(t, rig.client, deliveryRepo)
	for _, step := range storedHeadsSteps() {
		answer, err := step.run(ctx, rig, pool)
		if err != nil {
			t.Errorf("%s: %v", step.name, err)
		}
		written, err := json.Marshal(answer)
		if err != nil {
			t.Fatal(err)
		}
		if answer != nil && (string(written) == "null" || string(written) == "[]") {
			t.Errorf("%s answers %s, so the test proves nothing about it", step.name, written)
		}
		if names := strings.Contains(string(written), hiddenHeadIssue); names != step.namesHidden {
			t.Errorf("%s names the hidden issue: %v, want %v, in %s", step.name, names, step.namesHidden, written)
		}
		answers = append(answers, string(written))
	}
	return answers, storedHeadsRows(t, rig)
}

// TestStoredHeadsAnswerAndStoreTheSameOnTheRequestPool runs each function that reads or writes the stored pull request heads
// and commit pulls for three viewers in each state of row security, and wants the answers and the rows that the system pool
// gives. One repository is a hidden project's and holds pull requests of the viewer's own issue and of a hidden one. The other
// is a project's that the viewer sees. Requests have no right on refusedTables. Only the functions marked with namesHidden may
// name the hidden issue, and their callers put that name into no answer. The comparison leaves out the three columns of an
// event that say whose request wrote it, which no reader of an issue's event depends on.
func TestStoredHeadsAnswerAndStoreTheSameOnTheRequestPool(t *testing.T) {
	t.Parallel()
	at := time.Now().UTC().Truncate(time.Second)
	system := newStoredHeadsRig(t, at)
	wantAnswers, wantRows := runStoredHeadsSteps(t, t.Context(), system, system.pool)
	if !strings.Contains(wantRows, hiddenHeadIssue) {
		t.Fatal("no stored row names the hidden issue, so the test proves nothing about it")
	}
	const limited = "dave@example.com"
	for _, state := range []struct {
		name, role string
		limits     bool
		open       func(testing.TB, *store.Store) *store.Store
	}{
		{"row security is off and nobody is limited", store.OpenRole, false, storetest.RequestAsReleased},
		{"row security is off and a member is limited", store.RequestRole, true, storetest.RequestAsReleased},
		{"row security is on", store.RequestRole, true, storetest.Request},
	} {
		for _, viewer := range []struct {
			name    string
			viewer  store.Viewer
			limited bool
		}{
			{"a member of the hidden project", store.Viewer{Person: "alice@example.com", Sees: []string{deliveryProject, hiddenHeadProject}, Open: true}, false},
			{"a full member who isn't on the list", store.Viewer{Person: "erin@example.com", Sees: []string{deliveryProject}, Open: true}, false},
			{"a limited member", store.Viewer{Person: limited, Sees: []string{deliveryProject}}, true},
		} {
			if viewer.limited && !state.limits {
				continue
			}
			t.Run(state.name+", "+viewer.name, func(t *testing.T) {
				t.Parallel()
				rig := newStoredHeadsRig(t, at)
				if state.limits {
					if _, err := rig.pool.Exec(t.Context(), `insert into people (email, member_kind) values ($1, 'restricted')`, limited); err != nil {
						t.Fatal(err)
					}
				}
				requests := state.open(t, &store.Store{Pool: rig.pool}).Pool
				ctx := store.WithViewer(t.Context(), viewer.viewer)
				var role string
				var sees bool
				if err := requests.QueryRow(ctx, `select current_user, exists (select 1 from issues where key = $1)`, hiddenHeadIssue).Scan(&role, &sees); err != nil {
					t.Fatal(err)
				}
				if want := state.role == store.OpenRole || slices.Contains(viewer.viewer.Sees, hiddenHeadProject); role != state.role || sees != want {
					t.Fatalf("the request runs as %s and sees the hidden issue: %v, want %s and %v", role, sees, state.role, want)
				}
				answers, rows := runStoredHeadsSteps(t, ctx, rig, requests)
				for index, step := range storedHeadsSteps() {
					if answers[index] != wantAnswers[index] {
						t.Errorf("%s answers on the request pool\n%s\nwant\n%s", step.name, answers[index], wantAnswers[index])
					}
				}
				if rows != wantRows {
					t.Errorf("the request pool stored\n%s\nwant\n%s", rows, wantRows)
				}
			})
		}
	}
}

func smallRequestPool(t *testing.T, pool *store.Pool, size int) (*store.Pool, context.Context) {
	t.Helper()
	database := &store.Store{Pool: pool}
	storetest.AskAsStepTwo(t, database)
	storetest.TurnRowSecurityOn(t, database)
	requests, err := store.OpenRequestPool(t.Context(), pool, size)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(requests.Close)
	return requests, store.WithViewer(t.Context(), store.Viewer{Person: "erin@example.com", Sees: []string{deliveryProject}, Open: true})
}

// TestNoStoredHeadReadHoldsAConnectionWhileItAsksGitHub gives the request pool one connection. Each request that reaches GitHub
// waits there until another request has read the stored heads on that connection.
func TestNoStoredHeadReadHoldsAConnectionWhileItAsksGitHub(t *testing.T) {
	t.Parallel()
	rig := newStoredHeadsRig(t, time.Now().UTC().Truncate(time.Second))
	type progress struct {
		release chan struct{}
		err     error
	}
	reached := make(chan progress)
	var held atomic.Bool
	rig.client = newAppClient(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		if held.Load() {
			release := make(chan struct{})
			select {
			case reached <- progress{release: release}:
			case <-t.Context().Done():
				return
			}
			select {
			case <-release:
			case <-t.Context().Done():
				return
			}
		}
		rig.mux.ServeHTTP(w, r)
	}})
	knowCommitPullInstallation(t, rig.client, deliveryRepo)
	requests, ctx := smallRequestPool(t, rig.pool, 1)
	held.Store(true)
	for _, step := range storedHeadsSteps() {
		if !step.asksGitHub {
			continue
		}
		go func() {
			_, err := step.run(ctx, rig, requests)
			select {
			case reached <- progress{err: err}:
			case <-t.Context().Done():
			}
		}()
		for asked := 0; ; asked++ {
			now := testwait.Receive(t, step.name+" to ask GitHub or to end", reached)
			if now.release == nil {
				if now.err != nil {
					t.Errorf("%s: %v", step.name, now.err)
				}
				if asked == 0 {
					t.Errorf("%s asked GitHub nothing, so the test proves nothing about it", step.name)
				}
				break
			}
			answered := make(chan error, 1)
			go func() {
				_, _, err := HeadStoredAt(ctx, requests, deliveryRepo, storedOwnHead, "", HeadAnswers{})
				answered <- err
			}()
			if err := testwait.Receive(t, "another request's read while GitHub has not answered: "+step.name, answered); err != nil {
				t.Fatal(err)
			}
			close(now.release)
		}
	}
}

// TestStoredHeadWritesSideBySideShareASmallRequestPool starts eight writes at once, as a results read does, on a request pool
// of one connection and on one of three. Each stores a pull request of its own and one that all eight name.
func TestStoredHeadWritesSideBySideShareASmallRequestPool(t *testing.T) {
	t.Parallel()
	const writes = 8
	for _, size := range []int{1, 3} {
		t.Run(fmt.Sprintf("%d connections", size), func(t *testing.T) {
			t.Parallel()
			rig := newStoredHeadsRig(t, time.Now().UTC().Truncate(time.Second))
			requests, ctx := smallRequestPool(t, rig.pool, size)
			start, ended := make(chan struct{}), make(chan error, writes)
			var commits []string
			for index := range writes {
				number, sha, issue := 100+index, fmt.Sprintf("%040x", 0x100+index), []string{rig.own, hiddenHeadIssue}[index%2]
				commits = append(commits, sha)
				go func() {
					<-start
					_, err := StoreCommitPulls(ctx, requests, rig.broker, CommitPulls{heads: []PullRequestHead{rig.head(number, sha, issue), rig.head(namedOwnPull, namedHead, rig.own)}}, StoredCommitPulls{})
					if err == nil {
						err = RecordCommitPullAnswered(ctx, requests, deliveryRepo, sha, rig.at.Add(time.Hour), rig.at, false)
					}
					if err == nil {
						err = recordBranchComparison(ctx, requests, deliveryRepo, "main", sha, true, rig.at)
					}
					ended <- err
				}()
			}
			close(start)
			for range writes {
				if err := testwait.Receive(t, "a write beside seven others", ended); err != nil {
					t.Error(err)
				}
			}
			var heads, reads, branches int
			if err := rig.pool.QueryRow(t.Context(), `select (select count(*) from pull_request_heads where head_sha = any($1) or number = $2),
				(select count(*) from commit_pull_reads where sha = any($1)), (select count(*) from branch_commits where sha = any($1))`, commits, namedOwnPull).Scan(&heads, &reads, &branches); err != nil {
				t.Fatal(err)
			}
			if heads != writes+1 || reads != writes || branches != writes {
				t.Errorf("%d heads, %d answered commits and %d branch answers are stored, want %d, %d and %d", heads, reads, branches, writes+1, writes, writes)
			}
		})
	}
}

// TestACommitPullPermitWaitsOnNoConnectionOfTheRequestPool gives the request pool one connection. While another transaction holds
// the budget of the installation, each use of a permit waits for it, and the request pool still answers a request.
func TestACommitPullPermitWaitsOnNoConnectionOfTheRequestPool(t *testing.T) {
	t.Parallel()
	const installation = 7
	pool, _ := deliveryTestPool(t)
	requests, ctx := smallRequestPool(t, pool, 1)
	started, err := startCommitPulls(ctx, requests, installation)
	if err != nil {
		t.Fatal(err)
	}
	for _, use := range []struct {
		name string
		run  func() error
	}{
		{"the take before a read", func() error {
			_, err := startCommitPulls(ctx, requests, installation)
			return err
		}},
		{"the count of a later request", func() error { return countCommitPullRead(ctx, requests, installation, time.Time{}) }},
		{"the return of an unused permit", func() error { return returnCommitPullPermit(ctx, requests, installation, started.paidIn) }},
	} {
		holder, err := pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
		if err := githubsend.Lock(t.Context(), holder, CommitPullShare(installation).Key); err != nil {
			t.Fatal(err)
		}
		used := make(chan error, 1)
		go func() { used <- use.run() }()
		pid := int(storetest.ConnOf(holder).PgConn().PID())
		testwait.Until(t, use.name+" to wait for the budget", func() (waits, done bool) {
			if err := pool.QueryRow(t.Context(), `select exists (
				select 1 from pg_locks l where l.locktype = 'advisory' and not l.granted
					and $1::integer = any(pg_blocking_pids(l.pid)))`, pid).Scan(&waits); err != nil {
				t.Fatal(err)
			}
			return waits, waits
		})
		answered := make(chan error, 1)
		go func() {
			_, err := requests.Exec(ctx, `select 1`)
			answered <- err
		}()
		if err := testwait.Receive(t, "a request beside "+use.name, answered); err != nil {
			t.Fatal(err)
		}
		if err := holder.Rollback(t.Context()); err != nil {
			t.Fatalf("the holder of the budget ended before a request beside %s was answered: %v", use.name, err)
		}
		if err := testwait.Receive(t, use.name+" after the budget is free", used); err != nil {
			t.Error(err)
		}
	}
	if taken := commitPullPermitsByInstallation(t, t.Context(), pool)[installation]; taken != 2 {
		t.Errorf("the installation holds %d permits, want the two that were taken and not returned", taken)
	}
}
