package delivery

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/events"
)

// recoveredLines is each recovered_by_search record of logs, by what it names: the repository
// and the pull request or run, then what it recovered.
func recoveredLines(logs []map[string]any) map[string]map[string]any {
	lines := map[string]map[string]any{}
	for _, record := range logs {
		if record["msg"] != recoveredBySearchMessage {
			continue
		}
		name := fmt.Sprintf("%v#%v", record["repo"], record["number"])
		if record["number"] == nil {
			name = fmt.Sprintf("%v run %v", record["repo"], record["run_id"])
		}
		lines[name] = record
	}
	return lines
}

// TestTheMergedPullRequestSearchLogsWhatNoDeliveryBrought: the search finds two merged pull
// requests of the population. #501's delivery reached Dispatch, which stored it; #502's did not.
// The pass logs recovered_by_search for #502 alone, naming the delivery to look for (the
// pull_request closed event of acme/widgets#502 at its merge) and how long after the merge the
// pass found it, and stores both as before. A pass that logs nothing, or logs #501 too, fails.
func TestTheMergedPullRequestSearchLogsWhatNoDeliveryBrought(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	merged := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	if err := UpsertPullRequest(ctx, pool, DeliveryPullRequest{
		Repo: "acme/widgets", Number: 501, Title: "feat: delivered", URL: "https://github.com/acme/widgets/pull/501",
		Author: "octocat", CreatedAt: new(merged.Add(-time.Hour)), MergedAt: new(merged),
	}); err != nil {
		t.Fatalf("store #501 as its delivery did: %v", err)
	}
	fake := newFakeGitHub(t)
	nodes := []map[string]any{}
	for _, number := range []int{501, 502} {
		node := searchNodeJSON(number, "feat: merged", "octocat", merged.Add(-time.Hour).Format(time.RFC3339), merged.Format(time.RFC3339))
		node["labels"] = map[string]any{"nodes": []any{map[string]any{"name": "non-task"}}}
		nodes = append(nodes, node)
		fake.handle(fmt.Sprintf("GET /repos/acme/widgets/pulls/%d", number), func(w http.ResponseWriter, _ *http.Request) {
			mustEncode(t, w, map[string]any{
				"number": number, "title": "feat: merged", "html_url": fmt.Sprintf("https://github.com/acme/widgets/pull/%d", number),
				"user": map[string]any{"login": "octocat"}, "labels": []any{map[string]any{"name": "non-task"}},
				"created_at": merged.Add(-time.Hour).Format(time.RFC3339), "merged_at": merged.Format(time.RFC3339),
				"merge_commit_sha": "deadbeef", "additions": 1, "deletions": 1, "body": "",
			})
		})
		fake.handle(fmt.Sprintf("GET /repos/acme/widgets/pulls/%d/commits", number), func(w http.ResponseWriter, _ *http.Request) {
			mustEncode(t, w, []any{map[string]any{"commit": map[string]any{"message": "feat: merged"}}})
		})
	}
	answerGitHub(t, fake, map[string]http.HandlerFunc{
		"POST /graphql": func(w http.ResponseWriter, _ *http.Request) {
			mustEncode(t, w, searchResponseJSON(len(nodes), nodes, false, ""))
		},
	})
	logs, logger := captureTestLogs(t)
	reconcile := NewReconcile(pool, fake.newTestClient(), events.NewBroker(), NewAttributor())
	reconcile.log = logger
	reconcile.runOnce(ctx)

	lines := recoveredLines(logs())
	if len(lines) != 1 || lines["acme/widgets#502"] == nil {
		t.Fatalf("recovered_by_search lines = %v; want one, of acme/widgets#502", lines)
	}
	line := lines["acme/widgets#502"]
	for field, want := range map[string]string{
		"source": "merged-PR search", "recovered": "pull_request", "delivery": "pull_request closed",
		"event_at": merged.Format(time.RFC3339),
	} {
		if got := fmt.Sprint(line[field]); got != want {
			t.Errorf("recovered_by_search %s = %q; want %q (line %v)", field, got, want, line)
		}
	}
	if age, ok := line["age_seconds"].(float64); !ok || age <= 0 {
		t.Errorf("recovered_by_search age_seconds = %v; want the seconds from the merge to the pass", line["age_seconds"])
	}
	for _, number := range []int{501, 502} {
		if _, err := ScanPullRequest(pool.QueryRow(ctx, `select `+PullRequestColumns+` from delivery_pull_requests where repo = 'acme/widgets' and number = $1`, number)); err != nil {
			t.Errorf("acme/widgets#%d after the pass: %v; want it stored", number, err)
		}
	}
}

// deployRunListed is one run of the deploy workflow's listing in the row below.
type deployRunListed struct {
	id, attempt int
	ended       bool
}

// TestTheDeployRunListingLogsWhatNoDeliveryBrought: the deploy workflow's listing names five
// runs, each concluded, with every job finished. The pass logs recovered_by_search once for each
// run whose stored row lacked what the listing gave, with the first thing it lacked: run 960 is not
// stored at all (run); 964 is stored at attempt 1 and listed at attempt 2 (attempt); 961 is stored
// running (conclusion); 963 is stored concluded with only a running job (jobs). Run 962 is stored
// as the listing gives it, and logs nothing; nor does a PR-checks run that is not stored, since
// only the deploy-run listing is read for this. A pass that logs nothing, logs 962, or names
// another lack, fails.
func TestTheDeployRunListingLogsWhatNoDeliveryBrought(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	created := time.Date(2026, 12, 15, 9, 0, 0, 0, time.UTC)
	ended := func(id int) time.Time { return created.Add(time.Duration(id-950) * time.Minute) }
	stored := func(id, attempt int, concluded bool) DeliveryRun {
		run := changeTestRun(int64(id), DeliveryRunKindDeploy, created.Add(-time.Minute), created)
		run.CreatedAt, run.HeadBranch, run.Event, run.RunAttempt = new(created), new("main"), new("push"), new(attempt)
		if concluded {
			run.CompletedAt, run.Conclusion = new(ended(id)), new(DeliveryRunConclusionSuccess)
		}
		return run
	}
	finished := func(id int) []DeliveryRunJob {
		return []DeliveryRunJob{{Repo: "acme/widgets", RunID: int64(id), Name: "build", StartedAt: new(created), CompletedAt: new(ended(id)), Conclusion: new(DeliveryJobConclusionSuccess)}}
	}
	for _, seed := range []struct {
		run     DeliveryRun
		jobs    []DeliveryRunJob
		listing JobsListing
	}{
		{stored(961, 1, false), nil, ListedWhileRunning()},
		{stored(962, 1, true), finished(962), ListedAfterEnd(new(1))},
		{stored(963, 1, true), []DeliveryRunJob{{Repo: "acme/widgets", RunID: 963, Name: "build", StartedAt: new(created)}}, ListedWhileRunning()},
		{stored(964, 1, true), finished(964), ListedAfterEnd(new(1))},
	} {
		if err := UpsertRun(ctx, pool, seed.run); err != nil {
			t.Fatalf("store run %d: %v", seed.run.RunID, err)
		}
		if seed.jobs != nil {
			if err := UpsertRunJobs(ctx, pool, "acme/widgets", seed.run.RunID, seed.run.RunAttempt, seed.jobs, seed.listing); err != nil {
				t.Fatalf("store run %d's jobs: %v", seed.run.RunID, err)
			}
		}
	}
	listing := func(runs ...deployRunListed) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			items := []map[string]any{}
			for _, run := range runs {
				items = append(items, map[string]any{
					"id": run.id, "run_attempt": run.attempt, "head_sha": fmt.Sprintf("sha%d", run.id), "pull_requests": []any{},
					"html_url": fmt.Sprintf("https://github.com/acme/widgets/actions/runs/%d", run.id), "event": "push",
					"status": "completed", "conclusion": "success", "head_branch": "main",
					"created_at": created.Format(time.RFC3339), "run_started_at": created.Format(time.RFC3339),
					"updated_at": ended(run.id).Format(time.RFC3339), "head_commit": map[string]any{"timestamp": created.Add(-time.Minute).Format(time.RFC3339)},
				})
			}
			mustEncode(t, w, map[string]any{"total_count": len(items), "workflow_runs": items})
		}
	}
	fake := newFakeGitHub(t)
	handlers := map[string]http.HandlerFunc{
		deployRunsRoute:   listing(deployRunListed{960, 1, true}, deployRunListed{961, 1, true}, deployRunListed{962, 1, true}, deployRunListed{963, 1, true}, deployRunListed{964, 2, true}),
		prChecksRunsRoute: listing(deployRunListed{970, 1, true}),
	}
	for _, id := range []int{960, 961, 962, 963, 964, 970} {
		handlers[fmt.Sprintf("GET /repos/acme/widgets/actions/runs/%d/jobs", id)] = func(w http.ResponseWriter, _ *http.Request) {
			mustEncode(t, w, map[string]any{"total_count": 1, "jobs": []map[string]any{{
				"name": "build", "status": "completed", "conclusion": "success",
				"started_at": created.Format(time.RFC3339), "completed_at": ended(id).Format(time.RFC3339),
			}}})
		}
	}
	answerGitHub(t, fake, handlers)
	logs, logger := captureTestLogs(t)
	reconcile := NewReconcile(pool, fake.newTestClient(), events.NewBroker(), NewAttributor())
	reconcile.log = logger
	reconcile.runOnce(ctx)

	lines := recoveredLines(logs())
	want := map[int]string{960: "run", 961: "conclusion", 963: "jobs", 964: "attempt"}
	names := make([]string, 0, len(lines))
	for name := range lines {
		names = append(names, name)
	}
	slices.Sort(names)
	if len(lines) != len(want) {
		t.Fatalf("recovered_by_search lines name %s; want runs 960, 961, 963 and 964 alone", strings.Join(names, ", "))
	}
	for id, recovered := range want {
		line := lines[fmt.Sprintf("acme/widgets run %d", id)]
		if line == nil {
			t.Fatalf("no recovered_by_search line of run %d among %s", id, strings.Join(names, ", "))
		}
		attempt := 1
		if id == 964 {
			attempt = 2
		}
		for field, value := range map[string]string{
			"source": "deploy-run listing", "recovered": recovered, "delivery": "workflow_run completed",
			"run_attempt": fmt.Sprint(attempt), "event_at": ended(id).Format(time.RFC3339),
		} {
			if got := fmt.Sprint(line[field]); got != value {
				t.Errorf("run %d's recovered_by_search %s = %q; want %q (line %v)", id, field, got, value, line)
			}
		}
		if age, ok := line["age_seconds"].(float64); !ok || age <= 0 {
			t.Errorf("run %d's recovered_by_search age_seconds = %v; want the seconds from its end to the pass", id, line["age_seconds"])
		}
	}
}
