package delivery

import (
	"context"
	"errors"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// The merge order fixtures: project ORDR, whose issues resolve to orderRepo, a project GDGT of
// orderOtherRepo, and SECR, which Dispatch marks private.
const (
	orderRepo      = "acme/widgets"
	orderOtherRepo = "acme/gadgets"
)

// orderProjects is each fixture project's default repository and whether it is private.
var orderProjects = map[string]struct {
	repo    string
	private bool
}{
	"ORDR": {orderRepo, false},
	"GDGT": {orderOtherRepo, false},
	"SECR": {orderRepo, true},
}

// seedOrderProject writes fixture project, with its default repository and visibility.
func seedOrderProject(t *testing.T, ctx context.Context, pool *store.Pool, project string) {
	t.Helper()
	fixture, known := orderProjects[project]
	if !known {
		t.Fatalf("%s is no fixture project", project)
	}
	visibility := "public"
	if fixture.private {
		visibility = "private"
	}
	if _, err := pool.Exec(ctx, `
		insert into projects (key, name, default_assignee, default_repo, visibility) values ($1, $1, 'alice', $2, $3)
		on conflict (key) do nothing
	`, project, fixture.repo, visibility); err != nil {
		t.Fatalf("seed project %s: %v", project, err)
	}
}

// seedOrderIssue writes issue key, of the fixture project its key names, in status.
func seedOrderIssue(t *testing.T, ctx context.Context, pool *store.Pool, key, status string) {
	t.Helper()
	project, digits, _ := strings.Cut(key, "-")
	number, err := strconv.Atoi(digits)
	if err != nil {
		t.Fatalf("issue key %s is no <project>-<n>", key)
	}
	seedOrderProject(t, ctx, pool, project)
	if _, err := pool.Exec(ctx, `
		insert into issues (key, project_key, number, title, status, created_by, rank)
		values ($1, $2, $3, $1, $4, '{"kind":"system","id":"test"}'::jsonb, $1)
	`, key, project, number, status); err != nil {
		t.Fatalf("seed issue %s: %v", key, err)
	}
}

// storeOrderHead writes pull request number of repo in state, attributed to issue ("" for none).
func storeOrderHead(t *testing.T, ctx context.Context, pool *store.Pool, repo string, number int, issue, state string) {
	t.Helper()
	head := PullRequestHead{
		Repo: repo, Number: number, HeadSHA: strings.Repeat(strconv.Itoa(number%10), 40), HeadRef: "branch-" + strconv.Itoa(number),
		BaseRef: "main", State: state, AttributionComplete: true, Title: "the work",
		URL: "https://github.com/" + repo + "/pull/" + strconv.Itoa(number),
	}
	if issue != "" {
		head.IssueKey, head.AttributionSource = &issue, string(sourceBranch)
	}
	if err := UpsertPullRequestHead(ctx, pool, nil, head); err != nil {
		t.Fatalf("store pull request %d of %s in state %s: %v", number, repo, state, err)
	}
}

// linkOrderPullRequest writes issue's external link to pull request number of repo.
func linkOrderPullRequest(t *testing.T, ctx context.Context, pool *store.Pool, issue, repo string, number int) {
	t.Helper()
	if _, err := pool.Exec(ctx, `insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'github')`,
		issue, "https://github.com/"+repo+"/pull/"+strconv.Itoa(number)); err != nil {
		t.Fatalf("link %s to %s#%d: %v", issue, repo, number, err)
	}
}

// nameDaemon writes project's Legion setting: the project names a daemon, whose phases Dispatch
// then reads as the project's (api/legion_issue.go's readLegionIssue).
func nameDaemon(t *testing.T, ctx context.Context, pool *store.Pool, project string) {
	t.Helper()
	seedOrderProject(t, ctx, pool, project)
	if _, err := pool.Exec(ctx, `
		insert into legion_settings (project, state_url, created_by) values ($1, 'http://daemon.invalid/state', '{"kind":"system","id":"test"}'::jsonb)
		on conflict (project) do nothing
	`, project); err != nil {
		t.Fatalf("name the daemon of %s: %v", project, err)
	}
}

// observePhase records phase as the newest observation of issue's phase at at, as the Legion
// intake records a daemon's read ("" records the `null` of an issue gone from the daemon's state).
func observePhase(t *testing.T, ctx context.Context, pool *store.Pool, issue, phase string, at time.Time) {
	t.Helper()
	project, _, _ := strings.Cut(issue, "-")
	value := `null`
	if phase != "" {
		value = strconv.Quote(phase)
	}
	if _, err := pool.Exec(ctx, `
		insert into legion_observations (project, issue_key, field, value, observed_at) values ($1, $2, 'phase', $3::jsonb, $4)
	`, project, issue, value, at); err != nil {
		t.Fatalf("observe %s's phase %q: %v", issue, phase, err)
	}
}

// failingQueryer is a refs.Queryer over another that refuses each statement whose text holds
// marker, as a read that failed; with no marker it refuses every statement, and needs no other.
type failingQueryer struct {
	refs.Queryer
	marker string
	failed int
}

var errReadRefused = errors.New("the read was refused")

func (q *failingQueryer) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	if strings.Contains(sql, q.marker) {
		q.failed++
		return nil, errReadRefused
	}
	return q.Queryer.Query(ctx, sql, args...)
}

func (q *failingQueryer) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if strings.Contains(sql, q.marker) {
		q.failed++
		return failedRow{}
	}
	return q.Queryer.QueryRow(ctx, sql, args...)
}

type failedRow struct{}

func (failedRow) Scan(...any) error { return errReadRefused }

// TestLoadMergeOrderInputs reads the merge order and the completion of each predecessor
// ("A predecessor's merge completion" of dispatch://INFRA-7889/artifact/plan-md): a predecessor
// is complete when Dispatch's attribution holds a merged pull request of it, in its own repository
// or, through a deliberate link, in another one, and its merge work is over: its newest phase
// observation is verifying or done, or, where Dispatch reads no phase of it, its status is done.
// Every other predecessor is pending with its reason, and a read that fails answers an error and
// no partial result.
func TestLoadMergeOrderInputs(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	start := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	read := func(t *testing.T, keys ...string) (map[string]mergewindow.MergeOrder, map[string]mergewindow.MergeCompletion) {
		t.Helper()
		orders, completions, err := LoadMergeOrderInputs(ctx, pool, keys)
		if err != nil {
			t.Fatalf("read the merge order of %v: %v", keys, err)
		}
		return orders, completions
	}
	completionOf := func(t *testing.T, dependent, predecessor string) mergewindow.MergeCompletion {
		t.Helper()
		orders, completions := read(t, dependent)
		if order := orders[dependent]; !order.Known || !reflect.DeepEqual(order.After, []string{predecessor}) {
			t.Fatalf("%s's merge order = %+v, want known, after %s", dependent, order, predecessor)
		}
		completion, ok := completions[predecessor]
		if !ok {
			t.Fatalf("no completion of %s: %+v", predecessor, completions)
		}
		return completion
	}
	complete := mergewindow.MergeCompletion{Known: true, Complete: true}
	pending := func(reason string) mergewindow.MergeCompletion {
		return mergewindow.MergeCompletion{Known: true, Reason: reason}
	}
	requireCompletion := func(t *testing.T, dependent, predecessor string, want mergewindow.MergeCompletion) {
		t.Helper()
		if got := completionOf(t, dependent, predecessor); got != want {
			t.Fatalf("%s's completion = %+v, want %+v", predecessor, got, want)
		}
	}
	nameDaemon(t, ctx, pool, "ORDR")

	t.Run("merged_open", func(t *testing.T) {
		// Merged, and open for its production check: complete.
		seedOrderIssue(t, ctx, pool, "ORDR-1", "todo")
		seedOrderIssue(t, ctx, pool, "ORDR-2", "in_progress")
		linkMergeAfter(t, ctx, pool, "ORDR-1", "ORDR-2", start)
		storeOrderHead(t, ctx, pool, orderRepo, 102, "ORDR-2", "merged")
		observePhase(t, ctx, pool, "ORDR-2", "merging", start)
		requireCompletion(t, "ORDR-1", "ORDR-2", pending(mergewindow.CompletionStillMerging))
		observePhase(t, ctx, pool, "ORDR-2", "verifying", start.Add(time.Minute))
		requireCompletion(t, "ORDR-1", "ORDR-2", complete)
	})

	t.Run("still_merging", func(t *testing.T) {
		seedOrderIssue(t, ctx, pool, "ORDR-3", "todo")
		seedOrderIssue(t, ctx, pool, "ORDR-4", "in_progress")
		linkMergeAfter(t, ctx, pool, "ORDR-3", "ORDR-4", start)
		storeOrderHead(t, ctx, pool, orderRepo, 104, "ORDR-4", "open")
		observePhase(t, ctx, pool, "ORDR-4", "merging", start)
		requireCompletion(t, "ORDR-3", "ORDR-4", pending(mergewindow.CompletionStillMerging))
	})

	t.Run("awaiting_merge", func(t *testing.T) {
		// The phase a daemon below API contract 86 serves for merge work (legion.PhaseAwaitingMerge).
		seedOrderIssue(t, ctx, pool, "ORDR-5", "todo")
		seedOrderIssue(t, ctx, pool, "ORDR-6", "in_progress")
		linkMergeAfter(t, ctx, pool, "ORDR-5", "ORDR-6", start)
		storeOrderHead(t, ctx, pool, orderRepo, 106, "ORDR-6", "merged")
		observePhase(t, ctx, pool, "ORDR-6", "awaiting_merge", start)
		requireCompletion(t, "ORDR-5", "ORDR-6", pending(mergewindow.CompletionStillMerging))
	})

	t.Run("first_of_two_merged", func(t *testing.T) {
		// A first merged pull request while the issue is still merging its second is no completion.
		seedOrderIssue(t, ctx, pool, "ORDR-7", "todo")
		seedOrderIssue(t, ctx, pool, "ORDR-8", "in_progress")
		linkMergeAfter(t, ctx, pool, "ORDR-7", "ORDR-8", start)
		storeOrderHead(t, ctx, pool, orderRepo, 108, "ORDR-8", "merged")
		storeOrderHead(t, ctx, pool, orderRepo, 118, "ORDR-8", "open")
		observePhase(t, ctx, pool, "ORDR-8", "merging", start)
		requireCompletion(t, "ORDR-7", "ORDR-8", pending(mergewindow.CompletionStillMerging))
		storeOrderHead(t, ctx, pool, orderRepo, 118, "ORDR-8", "merged")
		requireCompletion(t, "ORDR-7", "ORDR-8", pending(mergewindow.CompletionStillMerging))
		observePhase(t, ctx, pool, "ORDR-8", "done", start.Add(time.Minute))
		requireCompletion(t, "ORDR-7", "ORDR-8", complete)
	})

	t.Run("not_merged", func(t *testing.T) {
		// No merged pull request at an earlier phase, or, with no phase read, at any status but done.
		seedOrderIssue(t, ctx, pool, "ORDR-9", "todo")
		seedOrderIssue(t, ctx, pool, "ORDR-10", "in_progress")
		linkMergeAfter(t, ctx, pool, "ORDR-9", "ORDR-10", start)
		storeOrderHead(t, ctx, pool, orderRepo, 110, "ORDR-10", "open")
		observePhase(t, ctx, pool, "ORDR-10", "implementing", start)
		requireCompletion(t, "ORDR-9", "ORDR-10", pending(mergewindow.CompletionNotMerged))
		seedOrderIssue(t, ctx, pool, "GDGT-1", "todo")
		seedOrderIssue(t, ctx, pool, "GDGT-2", "needs_review")
		linkMergeAfter(t, ctx, pool, "GDGT-1", "GDGT-2", start)
		requireCompletion(t, "GDGT-1", "GDGT-2", pending(mergewindow.CompletionNotMerged))
	})

	t.Run("closed_unmerged", func(t *testing.T) {
		// Done with no merged pull request: closed without a merge, or folded into another issue.
		seedOrderIssue(t, ctx, pool, "ORDR-11", "todo")
		seedOrderIssue(t, ctx, pool, "ORDR-12", "done")
		linkMergeAfter(t, ctx, pool, "ORDR-11", "ORDR-12", start)
		storeOrderHead(t, ctx, pool, orderRepo, 112, "ORDR-12", "closed")
		observePhase(t, ctx, pool, "ORDR-12", "done", start)
		requireCompletion(t, "ORDR-11", "ORDR-12", pending(mergewindow.CompletionClosedUnmerged))
		seedOrderIssue(t, ctx, pool, "GDGT-3", "todo")
		seedOrderIssue(t, ctx, pool, "GDGT-4", "done")
		linkMergeAfter(t, ctx, pool, "GDGT-3", "GDGT-4", start)
		requireCompletion(t, "GDGT-3", "GDGT-4", pending(mergewindow.CompletionClosedUnmerged))
	})

	t.Run("parked", func(t *testing.T) {
		for _, status := range []string{"backlog", "icebox"} {
			dependent, predecessor := "GDGT-5", "GDGT-6"
			if status == "icebox" {
				dependent, predecessor = "GDGT-7", "GDGT-8"
			}
			seedOrderIssue(t, ctx, pool, dependent, "todo")
			seedOrderIssue(t, ctx, pool, predecessor, status)
			linkMergeAfter(t, ctx, pool, dependent, predecessor, start)
			requireCompletion(t, dependent, predecessor, pending(mergewindow.CompletionParked))
		}
	})

	t.Run("moved_back", func(t *testing.T) {
		// Complete in verifying; moved back to implementing, its merge work is not over.
		seedOrderIssue(t, ctx, pool, "ORDR-13", "todo")
		seedOrderIssue(t, ctx, pool, "ORDR-14", "in_progress")
		linkMergeAfter(t, ctx, pool, "ORDR-13", "ORDR-14", start)
		storeOrderHead(t, ctx, pool, orderRepo, 114, "ORDR-14", "merged")
		observePhase(t, ctx, pool, "ORDR-14", "verifying", start)
		requireCompletion(t, "ORDR-13", "ORDR-14", complete)
		observePhase(t, ctx, pool, "ORDR-14", "implementing", start.Add(time.Minute))
		requireCompletion(t, "ORDR-13", "ORDR-14", pending(mergewindow.CompletionNotMerged))
	})

	t.Run("hand_run_done", func(t *testing.T) {
		// An issue no Legion daemon runs: merged and done is complete, merged and open is not.
		seedOrderIssue(t, ctx, pool, "GDGT-9", "todo")
		seedOrderIssue(t, ctx, pool, "GDGT-10", "testing")
		linkMergeAfter(t, ctx, pool, "GDGT-9", "GDGT-10", start)
		storeOrderHead(t, ctx, pool, orderOtherRepo, 210, "GDGT-10", "merged")
		requireCompletion(t, "GDGT-9", "GDGT-10", pending(mergewindow.CompletionStillMerging))
		if _, err := pool.Exec(ctx, `update issues set status = 'done' where key = 'GDGT-10'`); err != nil {
			t.Fatal(err)
		}
		requireCompletion(t, "GDGT-9", "GDGT-10", complete)
	})

	t.Run("left_the_workflow", func(t *testing.T) {
		// The daemon dropped the issue (its phase's newest row is null): its Dispatch status decides.
		seedOrderIssue(t, ctx, pool, "ORDR-15", "todo")
		seedOrderIssue(t, ctx, pool, "ORDR-16", "in_progress")
		linkMergeAfter(t, ctx, pool, "ORDR-15", "ORDR-16", start)
		storeOrderHead(t, ctx, pool, orderRepo, 116, "ORDR-16", "merged")
		observePhase(t, ctx, pool, "ORDR-16", "merging", start)
		observePhase(t, ctx, pool, "ORDR-16", "", start.Add(time.Minute))
		requireCompletion(t, "ORDR-15", "ORDR-16", pending(mergewindow.CompletionStillMerging))
		if _, err := pool.Exec(ctx, `update issues set status = 'done' where key = 'ORDR-16'`); err != nil {
			t.Fatal(err)
		}
		requireCompletion(t, "ORDR-15", "ORDR-16", complete)
	})

	t.Run("no_phase_observation", func(t *testing.T) {
		// Merged with no phase read and not done: its merge work is not known to be over, so it
		// is pending, never complete. A phase row a daemon left after its project stopped naming
		// it is no phase Dispatch reads (api's readLegionIssue).
		seedOrderIssue(t, ctx, pool, "GDGT-11", "todo")
		seedOrderIssue(t, ctx, pool, "GDGT-12", "in_progress")
		linkMergeAfter(t, ctx, pool, "GDGT-11", "GDGT-12", start)
		storeOrderHead(t, ctx, pool, orderOtherRepo, 212, "GDGT-12", "merged")
		requireCompletion(t, "GDGT-11", "GDGT-12", pending(mergewindow.CompletionStillMerging))
		observePhase(t, ctx, pool, "GDGT-12", "verifying", start)
		requireCompletion(t, "GDGT-11", "GDGT-12", pending(mergewindow.CompletionStillMerging))
	})

	t.Run("read_error", func(t *testing.T) {
		// A failed completion read answers an error and no partial result, never a relation
		// without its completions.
		seedOrderIssue(t, ctx, pool, "ORDR-17", "todo")
		seedOrderIssue(t, ctx, pool, "ORDR-18", "in_progress")
		linkMergeAfter(t, ctx, pool, "ORDR-17", "ORDR-18", start)
		q := &failingQueryer{Queryer: pool, marker: "legion_current"}
		orders, completions, err := LoadMergeOrderInputs(ctx, q, []string{"ORDR-17"})
		if q.failed == 0 {
			t.Fatal("no statement read legion_current, so no completion read was refused")
		}
		if !errors.Is(err, errReadRefused) || orders != nil || completions != nil {
			t.Fatalf("a refused completion read answered %+v, %+v, %v; want no result and the refusal", orders, completions, err)
		}
	})

	t.Run("relation_read_error", func(t *testing.T) {
		seedOrderIssue(t, ctx, pool, "ORDR-19", "todo")
		seedOrderIssue(t, ctx, pool, "ORDR-20", "in_progress")
		linkMergeAfter(t, ctx, pool, "ORDR-19", "ORDR-20", start)
		q := &failingQueryer{Queryer: pool, marker: "merge_after"}
		orders, completions, err := LoadMergeOrderInputs(ctx, q, []string{"ORDR-19"})
		if q.failed == 0 {
			t.Fatal("no statement named merge_after, so no relation read was refused")
		}
		if !errors.Is(err, errReadRefused) || orders != nil || completions != nil {
			t.Fatalf("a refused relation read answered %+v, %+v, %v; want no result and the refusal", orders, completions, err)
		}
	})

	t.Run("cross_repository_merge_in", func(t *testing.T) {
		// A merged pull request the issue links in a repository it does not resolve to is its
		// merge there (Attributor.MergeIn); a link into its own repository adds nothing, since the
		// attribution alone decides which of that repository's pull requests are the issue's, and a
		// linked pull request that has not merged is no merge.
		seedOrderIssue(t, ctx, pool, "ORDR-21", "todo")
		seedOrderIssue(t, ctx, pool, "ORDR-22", "in_progress")
		seedOrderIssue(t, ctx, pool, "ORDR-23", "in_progress")
		seedOrderIssue(t, ctx, pool, "ORDR-24", "in_progress")
		seedOrderIssue(t, ctx, pool, "ORDR-99", "done")
		for _, predecessor := range []string{"ORDR-22", "ORDR-23", "ORDR-24"} {
			linkMergeAfter(t, ctx, pool, "ORDR-21", predecessor, start)
			observePhase(t, ctx, pool, predecessor, "verifying", start)
		}
		storeOrderHead(t, ctx, pool, orderOtherRepo, 5, "", "merged")
		linkOrderPullRequest(t, ctx, pool, "ORDR-22", orderOtherRepo, 5)
		storeOrderHead(t, ctx, pool, orderRepo, 6, "ORDR-99", "merged")
		linkOrderPullRequest(t, ctx, pool, "ORDR-23", orderRepo, 6)
		storeOrderHead(t, ctx, pool, orderOtherRepo, 7, "", "open")
		linkOrderPullRequest(t, ctx, pool, "ORDR-24", orderOtherRepo, 7)
		_, completions := read(t, "ORDR-21")
		want := map[string]mergewindow.MergeCompletion{
			"ORDR-22": complete,
			"ORDR-23": pending(mergewindow.CompletionNotMerged),
			"ORDR-24": pending(mergewindow.CompletionNotMerged),
		}
		if !reflect.DeepEqual(completions, want) {
			t.Fatalf("completions = %+v, want %+v", completions, want)
		}
	})

	t.Run("chain_to_its_end", func(t *testing.T) {
		// ORDR-25 waits for ORDR-26, which waits for ORDR-27, which waits for ORDR-28: a read from
		// either end, or from the middle, reaches every issue of the chain, each predecessor with
		// its completion, and a dependent reached backwards with its own order.
		chain := []string{"ORDR-25", "ORDR-26", "ORDR-27", "ORDR-28"}
		for _, key := range chain {
			seedOrderIssue(t, ctx, pool, key, "todo")
		}
		for i := range len(chain) - 1 {
			linkMergeAfter(t, ctx, pool, chain[i], chain[i+1], start)
		}
		wantOrders := map[string]mergewindow.MergeOrder{
			"ORDR-25": {Known: true, After: []string{"ORDR-26"}, Project: "ORDR"},
			"ORDR-26": {Known: true, After: []string{"ORDR-27"}, Project: "ORDR"},
			"ORDR-27": {Known: true, After: []string{"ORDR-28"}, Project: "ORDR"},
			"ORDR-28": {Known: true, Project: "ORDR"},
		}
		wantCompletions := map[string]mergewindow.MergeCompletion{
			"ORDR-26": pending(mergewindow.CompletionNotMerged),
			"ORDR-27": pending(mergewindow.CompletionNotMerged),
			"ORDR-28": pending(mergewindow.CompletionNotMerged),
		}
		for _, from := range []string{"ORDR-25", "ORDR-27", "ORDR-28"} {
			orders, completions := read(t, from)
			if !reflect.DeepEqual(orders, wantOrders) {
				t.Fatalf("from %s, orders = %+v, want %+v", from, orders, wantOrders)
			}
			if !reflect.DeepEqual(completions, wantCompletions) {
				t.Fatalf("from %s, completions = %+v, want %+v", from, completions, wantCompletions)
			}
		}
	})

	t.Run("private_project", func(t *testing.T) {
		// Each issue the relation reaches carries its project and whether Dispatch marks that
		// project private, so a check run, whose text is public, can leave a private key out.
		seedOrderIssue(t, ctx, pool, "ORDR-29", "todo")
		seedOrderIssue(t, ctx, pool, "ORDR-30", "todo")
		seedOrderIssue(t, ctx, pool, "SECR-1", "todo")
		linkMergeAfter(t, ctx, pool, "ORDR-29", "SECR-1", start)
		linkMergeAfter(t, ctx, pool, "ORDR-29", "ORDR-30", start)
		orders, _ := read(t, "ORDR-29")
		want := map[string]mergewindow.MergeOrder{
			"ORDR-29": {Known: true, After: []string{"ORDR-30", "SECR-1"}, Project: "ORDR"},
			"ORDR-30": {Known: true, Project: "ORDR"},
			"SECR-1":  {Known: true, Project: "SECR", Private: true},
		}
		if !reflect.DeepEqual(orders, want) {
			t.Fatalf("orders = %+v, want %+v", orders, want)
		}
	})
}
