package delivery

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash/crc32"
	"io/fs"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/githubtest"
)

func expiringTokens(t *testing.T, fake *fakeGitHub) (refuse func(http.ResponseWriter, *http.Request) bool, expired *atomic.Int64, outlive func()) {
	t.Helper()
	const lifetime = 250 * time.Millisecond
	tokens := clocktest.New(time.Now())
	fake.clock = tokens
	fake.tokenLifetime = lifetime
	expired = &atomic.Int64{}
	refuse = func(w http.ResponseWriter, r *http.Request) bool {
		if !fake.tokenExpired(r) {
			return false
		}
		expired.Add(1)
		w.WriteHeader(http.StatusUnauthorized)
		mustEncode(t, w, map[string]any{"message": "Bad credentials"})
		return true
	}
	return refuse, expired, func() { tokens.Advance(2 * lifetime) }
}

func TestListWorkflowRunsAsksForATokenPerPage(t *testing.T) {
	t.Parallel()
	fake := newFakeGitHub(t)
	refuse, expired, outlive := expiringTokens(t, fake)
	fake.handle("GET /repos/acme/widgets/actions/workflows/deploy.yml/runs", func(w http.ResponseWriter, r *http.Request) {
		if refuse(w, r) {
			return
		}
		switch r.URL.Query().Get("page") {
		case "1":
			outlive()
			githubtest.LinkNextPage(w, r, 2)
			mustEncode(t, w, map[string]any{"total_count": 15, "workflow_runs": repeatRunItems(10, 1)})
		default:
			mustEncode(t, w, map[string]any{"total_count": 15, "workflow_runs": repeatRunItems(5, 11)})
		}
	})
	runs, err := collectWorkflowRuns(t.Context(), clock.Real(), fake.newTestClient(), "acme", "widgets", "deploy.yml",
		time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC), time.Date(2024, 1, 2, 0, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatalf("ListWorkflowRuns across a token's expiry: %v", err)
	}
	if len(runs) != 15 || expired.Load() != 0 {
		t.Fatalf("listed %d runs, want 15; %d requests carried an expired token, want none", len(runs), expired.Load())
	}
}

func TestAPageItsCallerRefusesMintsNoToken(t *testing.T) {
	t.Parallel()
	fake := newFakeGitHub(t)
	refuse, _, outlive := expiringTokens(t, fake)
	fake.handle("GET /repos/acme/widgets/actions/workflows/deploy.yml/runs", func(w http.ResponseWriter, r *http.Request) {
		if refuse(w, r) {
			return
		}
		outlive()
		githubtest.LinkNextPage(w, r, 2)
		mustEncode(t, w, map[string]any{"total_count": 15, "workflow_runs": repeatRunItems(10, 1)})
	})
	bound := errors.New("the pass is at its bound")
	pages := 0
	err := ListWorkflowRuns(t.Context(), clock.Real(), fake.newTestClient(), "acme", "widgets", "deploy.yml",
		time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC), time.Date(2024, 1, 2, 0, 0, 0, 0, time.UTC), githubResultCap, githubapp.WorkflowRunsPageSize,
		func() error {
			pages++
			if pages > 1 {
				return bound
			}
			return nil
		}, func(time.Time, []FetchedRun) error { return nil })
	if !errors.Is(err, bound) || pages != 2 {
		t.Fatalf("ListWorkflowRuns = %v after %d calls of beforePage, want the refusal of page 2", err, pages)
	}
	if mints := fake.tokenMints.Load(); mints != 1 {
		t.Fatalf("minted %d installation tokens, want 1: the page the caller refused minted one", mints)
	}
}

func TestListWorkflowRunJobsAsksForATokenPerPage(t *testing.T) {
	t.Parallel()
	fake := newFakeGitHub(t)
	refuse, expired, outlive := expiringTokens(t, fake)
	fake.handle("GET /repos/acme/widgets/actions/runs/7/jobs", func(w http.ResponseWriter, r *http.Request) {
		if refuse(w, r) {
			return
		}
		switch r.URL.Query().Get("page") {
		case "1":
			outlive()
			githubtest.LinkNextPage(w, r, 2)
			mustEncode(t, w, map[string]any{"total_count": runJobsPageSize + 5, "jobs": repeatJobItems(runJobsPageSize)})
		default:
			mustEncode(t, w, map[string]any{"total_count": runJobsPageSize + 5, "jobs": repeatJobItems(5)})
		}
	})
	jobs, _, err := ListWorkflowRunJobs(t.Context(), clock.Real(), fake.newTestClient(), "acme", "widgets", 7)
	if err != nil {
		t.Fatalf("ListWorkflowRunJobs across a token's expiry: %v", err)
	}
	if len(jobs) != runJobsPageSize+5 || expired.Load() != 0 {
		t.Fatalf("listed %d jobs, want %d; %d requests carried an expired token, want none", len(jobs), runJobsPageSize+5, expired.Load())
	}
}

func TestListWorkflowRunsMapsRunShapes(t *testing.T) {
	t.Parallel()
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/widgets/actions/workflows/.github%2Fworkflows%2Fdeploy.yml/runs", func(w http.ResponseWriter, r *http.Request) {
		mustEncode(t, w, map[string]any{
			"total_count": 3,
			"workflow_runs": []map[string]any{
				{
					"id": 1, "head_sha": "sha1", "html_url": "https://github.com/acme/widgets/actions/runs/1",
					"status": "completed", "conclusion": "success", "head_branch": "main", "event": "push",
					"run_started_at": "2024-01-01T00:00:00Z", "created_at": "2024-01-01T00:00:00Z",
					"updated_at":    "2024-01-01T00:10:00Z",
					"head_commit":   map[string]any{"timestamp": "2023-12-31T23:55:00Z"},
					"pull_requests": []map[string]any{{"number": 7}},
				},
				{
					"id": 2, "head_sha": "sha2", "html_url": "https://github.com/acme/widgets/actions/runs/2",
					"status": "completed", "conclusion": "failure", "head_branch": "", "event": "",
					"run_started_at": "2024-01-01T01:00:00Z", "created_at": "2024-01-01T01:00:00Z",
					"updated_at":    "2024-01-01T01:05:00Z",
					"head_commit":   map[string]any{"timestamp": "2024-01-01T00:59:00Z"},
					"pull_requests": []map[string]any{},
				},
				{
					"id": 3, "head_sha": "sha3", "html_url": "https://github.com/acme/widgets/actions/runs/3",
					"status": "completed", "conclusion": "neutral",
					"run_started_at": "2024-01-01T02:00:00Z", "created_at": "2024-01-01T02:00:00Z",
					"updated_at":    "2024-01-01T02:05:00Z",
					"head_commit":   map[string]any{"timestamp": "2024-01-01T01:59:00Z"},
					"pull_requests": []map[string]any{{"number": 8}, {"number": 9}},
				},
			},
		})
	})
	client := fake.newTestClient()

	runs, err := collectWorkflowRuns(t.Context(), clock.Real(), client, "acme", "widgets", ".github/workflows/deploy.yml",
		time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC), time.Date(2024, 1, 2, 0, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatalf("ListWorkflowRuns: %v", err)
	}
	if len(runs) != 3 {
		t.Fatalf("len(runs) = %d, want 3", len(runs))
	}

	one := runs[0]
	if one.RunID != 1 || one.HeadSHA != "sha1" || one.URL != "https://github.com/acme/widgets/actions/runs/1" {
		t.Fatalf("run 1 = %+v", one)
	}
	if !one.HeadCommitAt.Equal(*ptrTime("2023-12-31T23:55:00Z")) {
		t.Fatalf("run 1 HeadCommitAt = %v", one.HeadCommitAt)
	}
	if !one.StartedAt.Equal(*ptrTime("2024-01-01T00:00:00Z")) {
		t.Fatalf("run 1 StartedAt = %v", one.StartedAt)
	}
	if one.CompletedAt == nil || !one.CompletedAt.Equal(*ptrTime("2024-01-01T00:10:00Z")) {
		t.Fatalf("run 1 CompletedAt = %v", one.CompletedAt)
	}
	if one.Conclusion == nil || *one.Conclusion != "success" {
		t.Fatalf("run 1 Conclusion = %v, want success", one.Conclusion)
	}
	if one.PRNumber == nil || *one.PRNumber != 7 {
		t.Fatalf("run 1 PRNumber = %v, want 7 (exactly one associated PR)", one.PRNumber)
	}
	if one.HeadBranch == nil || *one.HeadBranch != "main" || one.Event == nil || *one.Event != "push" {
		t.Fatalf("run 1 HeadBranch, Event = %v, %v, want main, push", one.HeadBranch, one.Event)
	}

	zero := runs[1]
	if zero.PRNumber != nil {
		t.Fatalf("run 2 PRNumber = %v, want nil (zero associated PRs)", zero.PRNumber)
	}
	if zero.HeadBranch != nil || zero.Event != nil {
		t.Fatalf("run 2 HeadBranch, Event = %v, %v, want nil for GitHub's empty strings", zero.HeadBranch, zero.Event)
	}

	many := runs[2]
	if many.PRNumber != nil {
		t.Fatalf("run 3 PRNumber = %v, want nil (more than one associated PR)", many.PRNumber)
	}
	if many.HeadBranch != nil || many.Event != nil {
		t.Fatalf("run 3 HeadBranch, Event = %v, %v, want nil when GitHub sends neither", many.HeadBranch, many.Event)
	}
	if many.Conclusion == nil || *many.Conclusion != "neutral" {
		t.Fatalf("run 3 Conclusion = %v, want the raw GitHub value 'neutral' to pass through unfiltered", many.Conclusion)
	}
}

func TestListWorkflowRunsPaginatesAcrossPages(t *testing.T) {
	t.Parallel()
	fake := newFakeGitHub(t)
	var pagesSeen []string
	fake.handle("GET /repos/acme/widgets/actions/workflows/deploy.yml/runs", func(w http.ResponseWriter, r *http.Request) {
		page := r.URL.Query().Get("page")
		pagesSeen = append(pagesSeen, page)
		switch page {
		case "1":
			githubtest.LinkNextPage(w, r, 2)
			mustEncode(t, w, map[string]any{"total_count": 120, "workflow_runs": repeatRunItems(100, 1)})
		case "2":
			mustEncode(t, w, map[string]any{"total_count": 120, "workflow_runs": repeatRunItems(20, 101)})
		default:
			refuseRequest(t, w, "unexpected page %q", page)
		}
	})
	client := fake.newTestClient()

	runs, err := collectWorkflowRuns(t.Context(), clock.Real(), client, "acme", "widgets", "deploy.yml",
		time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC), time.Date(2024, 1, 2, 0, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatalf("ListWorkflowRuns: %v", err)
	}
	if len(runs) != 120 {
		t.Fatalf("len(runs) = %d, want 120", len(runs))
	}
	if len(pagesSeen) != 2 || pagesSeen[0] != "1" || pagesSeen[1] != "2" {
		t.Fatalf("pages fetched = %v, want [1 2]", pagesSeen)
	}
	if mints := fake.tokenMints.Load(); mints != 1 {
		t.Fatalf("minted %d installation tokens over two pages, want 1", mints)
	}
}

func repeatRunItems(n int, startID int64) []map[string]any {
	items := make([]map[string]any, n)
	for i := range n {
		id := startID + int64(i)
		items[i] = map[string]any{
			"id": id, "head_sha": "sha", "html_url": "u", "status": "in_progress", "conclusion": nil,
			"run_started_at": "2024-01-01T00:00:00Z", "created_at": "2024-01-01T00:00:00Z",
			"updated_at": "2024-01-01T00:00:00Z", "head_commit": map[string]any{"timestamp": "2024-01-01T00:00:00Z"},
			"pull_requests": []map[string]any{},
		}
	}
	return items
}

func TestListWorkflowRunsHalvesOnOverflowWithoutGapOrOverlap(t *testing.T) {
	t.Parallel()
	fake := newFakeGitHub(t)
	type window struct{ since, until string }
	var windows []window
	fake.handle("GET /repos/acme/widgets/actions/workflows/deploy.yml/runs", func(w http.ResponseWriter, r *http.Request) {
		created := r.URL.Query().Get("created")
		parts := strings.SplitN(created, "..", 2)
		if len(parts) != 2 {
			refuseRequest(t, w, "created %q is not a..b", created)
			return
		}
		windows = append(windows, window{parts[0], parts[1]})

		if created == "2024-01-01T00:00:00Z..2024-01-02T00:00:00Z" {
			mustEncode(t, w, map[string]any{"total_count": 1001, "workflow_runs": repeatRunItems(100, 1)})
			return
		}
		mustEncode(t, w, map[string]any{"total_count": 1, "workflow_runs": repeatRunItems(1, 1)})
	})
	client := fake.newTestClient()

	since := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	until := time.Date(2024, 1, 2, 0, 0, 0, 0, time.UTC)
	runs, err := collectWorkflowRuns(t.Context(), clock.Real(), client, "acme", "widgets", "deploy.yml", since, until)
	if err != nil {
		t.Fatalf("ListWorkflowRuns: %v", err)
	}
	if len(runs) != 2 {
		t.Fatalf("len(runs) = %d, want 2 (one per half)", len(runs))
	}
	if len(windows) != 3 {
		t.Fatalf("requests made = %d, want 3 (original + two halves)", len(windows))
	}
	mid := since.Add(until.Sub(since) / 2)
	first, second := windows[1], windows[2]
	if first.since != since.UTC().Format(time.RFC3339) || first.until != mid.UTC().Format(time.RFC3339) {
		t.Fatalf("first half = %+v, want [%s, %s]", first, since.UTC().Format(time.RFC3339), mid.UTC().Format(time.RFC3339))
	}
	wantSecondSince := mid.Add(time.Second).UTC().Format(time.RFC3339)
	if second.since != wantSecondSince || second.until != until.UTC().Format(time.RFC3339) {
		t.Fatalf("second half = %+v, want [%s, %s]", second, wantSecondSince, until.UTC().Format(time.RFC3339))
	}
}

// If this test fails because it is brittle, delete it.
func TestListWorkflowRunsUpstream404IsWrapped(t *testing.T) {
	t.Parallel()
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/widgets/actions/workflows/deploy.yml/runs", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	})
	client := fake.newTestClient()

	_, err := collectWorkflowRuns(t.Context(), clock.Real(), client, "acme", "widgets", "deploy.yml",
		time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC), time.Date(2024, 1, 2, 0, 0, 0, 0, time.UTC))
	if err == nil || !strings.Contains(err.Error(), "404") {
		t.Fatalf("ListWorkflowRuns: err = %v, want an error naming the 404 status", err)
	}
}

// If this test fails because it is brittle, delete it.
func TestListWorkflowRunsUpstream500IsWrapped(t *testing.T) {
	t.Parallel()
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/widgets/actions/workflows/deploy.yml/runs", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	})
	client := fake.newTestClient()

	_, err := collectWorkflowRuns(t.Context(), clock.Real(), client, "acme", "widgets", "deploy.yml",
		time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC), time.Date(2024, 1, 2, 0, 0, 0, 0, time.UTC))
	if err == nil || !strings.Contains(err.Error(), "500") {
		t.Fatalf("ListWorkflowRuns: err = %v, want an error naming the 500 status", err)
	}
}

func TestListWorkflowEventRunsAsksGitHubForThatEventAlone(t *testing.T) {
	t.Parallel()
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/widgets/actions/workflows/ci.yaml/runs", func(w http.ResponseWriter, r *http.Request) {
		query := r.URL.Query()
		if query.Get("event") != "merge_group" || query.Get("created") != "2024-01-01T00:00:00Z..2024-01-01T23:59:59Z" {
			t.Errorf("runs request event=%q created=%q, want merge_group over the day", query.Get("event"), query.Get("created"))
		}
		mustEncode(t, w, map[string]any{"total_count": 2, "workflow_runs": repeatRunItems(2, 41)})
	})
	runs, err := ListWorkflowEventRuns(t.Context(), fake.newTestClient(), "acme", "widgets", "ci.yaml", "merge_group",
		time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC), time.Date(2024, 1, 1, 23, 59, 59, 0, time.UTC))
	if err != nil {
		t.Fatalf("ListWorkflowEventRuns: %v", err)
	}
	if len(runs) != 2 || runs[0].RunID != 41 || runs[1].RunID != 42 {
		t.Fatalf("runs = %+v, want runs 41 and 42", runs)
	}
}

func TestListWorkflowEventRunsRefusesAWindowGitHubListsShort(t *testing.T) {
	t.Parallel()
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/widgets/actions/workflows/ci.yaml/runs", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("page") == "1" {
			mustEncode(t, w, map[string]any{"total_count": 15, "workflow_runs": repeatRunItems(10, 1)})
			return
		}
		mustEncode(t, w, map[string]any{"total_count": 15, "workflow_runs": []map[string]any{}})
	})
	runs, err := ListWorkflowEventRuns(t.Context(), fake.newTestClient(), "acme", "widgets", "ci.yaml", "merge_group",
		time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC), time.Date(2024, 1, 1, 23, 59, 59, 0, time.UTC))
	if err == nil || !strings.Contains(err.Error(), "10 of the 15 runs") || runs != nil {
		t.Fatalf("ListWorkflowEventRuns over a short listing = %d runs, %v; want no runs and an error naming 10 of the 15 runs", len(runs), err)
	}
}

func TestListWorkflowEventRunsAsksOncePerHundredRuns(t *testing.T) {
	t.Parallel()
	day := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, row := range []struct {
		name     string
		runs     int
		runBytes int
		requests int64
	}{
		{"no run", 0, 0, 1},
		{"one page of the largest run seen", 100, 20_498, 1},
		{"a busy day", 250, 0, 3},
		{"the most runs that GitHub lists for one window", githubResultCap, 0, 10},
		{"ten busy days in one", 2500, 0, 31},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			runs := repeatRunItems(row.runs, 1)
			for i, run := range runs {
				run["created_at"] = day.Add(time.Duration(i) * 24 * time.Hour / time.Duration(row.runs)).Format(time.RFC3339)
				run["display_title"] = strings.Repeat("t", row.runBytes)
			}
			slices.Reverse(runs)
			fake := newFakeGitHub(t)
			var asked atomic.Int64
			fake.handle("GET /repos/acme/widgets/actions/workflows/ci.yaml/runs", func(w http.ResponseWriter, r *http.Request) {
				asked.Add(1)
				query := r.URL.Query()
				since, until, _ := strings.Cut(query.Get("created"), "..")
				if queryNumber(query, "per_page", 30)*queryNumber(query, "page", 1) > githubResultCap {
					refuseRequest(t, w, "page %s of %s runs is past the runs that GitHub lists for a window", query.Get("page"), query.Get("per_page"))
					return
				}
				created := slices.DeleteFunc(slices.Clone(runs), func(run map[string]any) bool {
					at := run["created_at"].(string)
					return at < since || at > until
				})
				page := onePage(w, r, created)
				mustEncode(t, w, map[string]any{"total_count": len(created), "workflow_runs": page})
			})

			listed, err := ListWorkflowEventRuns(t.Context(), fake.newTestClient(), "acme", "widgets", "ci.yaml", "merge_group", day, day.Add(24*time.Hour-time.Second))
			if err != nil {
				t.Fatalf("ListWorkflowEventRuns: %v", err)
			}
			ids := map[int64]bool{}
			for _, run := range listed {
				ids[run.RunID] = true
			}
			if len(listed) != row.runs || len(ids) != row.runs {
				t.Errorf("listed %d runs with %d IDs, want each of the %d runs once", len(listed), len(ids), row.runs)
			}
			t.Logf("%d runs cost %d requests", row.runs, asked.Load())
			if asked.Load() != row.requests {
				t.Errorf("%d runs cost %d requests, want %d", row.runs, asked.Load(), row.requests)
			}
		})
	}
}

func TestListWorkflowRunJobsMapsEveryField(t *testing.T) {
	t.Parallel()
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/widgets/actions/runs/42/jobs", func(w http.ResponseWriter, r *http.Request) {
		if got := r.URL.Query().Get("filter"); got != "latest" {
			t.Errorf("jobs request filter = %q, want latest", got)
		}
		mustEncode(t, w, map[string]any{
			"total_count": 2,
			"jobs": []map[string]any{
				{"name": "build", "status": "completed", "conclusion": "success", "started_at": "2024-01-01T00:00:00Z", "completed_at": "2024-01-01T00:05:00Z", "steps": []map[string]any{{"name": "Run ./.github/actions/apply", "status": "completed", "conclusion": "success", "number": 3}}},
				{"name": "deploy", "status": "queued", "conclusion": "skipped", "started_at": nil, "completed_at": nil},
			},
		})
	})
	client := fake.newTestClient()

	jobs, _, err := ListWorkflowRunJobs(t.Context(), clock.Real(), client, "acme", "widgets", 42)
	if err != nil {
		t.Fatalf("ListWorkflowRunJobs: %v", err)
	}
	if len(jobs) != 2 {
		t.Fatalf("len(jobs) = %d, want 2", len(jobs))
	}
	if jobs[0].Name != "build" || jobs[0].Status != "completed" || jobs[0].Conclusion == nil || *jobs[0].Conclusion != "success" {
		t.Fatalf("jobs[0] = %+v", jobs[0])
	}
	if jobs[0].StartedAt == nil || !jobs[0].StartedAt.Equal(*ptrTime("2024-01-01T00:00:00Z")) {
		t.Fatalf("jobs[0].StartedAt = %v", jobs[0].StartedAt)
	}
	if len(jobs[0].Steps) != 1 || jobs[0].Steps[0].Name != "Run ./.github/actions/apply" || jobs[0].Steps[0].Status != "completed" || jobs[0].Steps[0].Conclusion == nil || *jobs[0].Steps[0].Conclusion != "success" {
		t.Fatalf("jobs[0].Steps = %+v, want its apply step with success", jobs[0].Steps)
	}
	if jobs[1].Name != "deploy" || jobs[1].Status != "queued" || jobs[1].Conclusion == nil || *jobs[1].Conclusion != "skipped" {
		t.Fatalf("jobs[1] = %+v", jobs[1])
	}
	if jobs[1].StartedAt != nil || jobs[1].CompletedAt != nil {
		t.Fatalf("jobs[1] in-progress job carries a time: %+v", jobs[1])
	}
}

func TestRunJobsRecordsTheApplyStepOfAListedJob(t *testing.T) {
	t.Parallel()
	const step = "Run ./.github/actions/apply"
	fetched := []FetchedJob{
		{Name: "production / production-apply", Conclusion: new("success"), Steps: []FetchedStep{{Name: "Set up job", Conclusion: new("success")}, {Name: step, Conclusion: new("skipped")}}},
		{Name: "production-apply / production-apply", Conclusion: new("success"), Steps: []FetchedStep{{Name: "Set up job", Conclusion: new("success")}}},
		{Name: "build", Conclusion: new("success"), Steps: []FetchedStep{{Name: step, Conclusion: new("success")}}},
	}
	production := Production{JobNames: []string{"production / production-apply", "production-apply / production-apply"}, ApplyStep: new(step)}
	jobs := RunJobs("acme/widgets", 1, fetched, production)
	if jobs[0].ApplyStep == nil || *jobs[0].ApplyStep != step || jobs[0].ApplyStepConclusion == nil || *jobs[0].ApplyStepConclusion != DeliveryJobConclusionSkipped {
		t.Fatalf("listed job = %+v, want the step read as skipped", jobs[0])
	}
	if jobs[1].ApplyStep == nil || jobs[1].ApplyStepConclusion != nil {
		t.Fatalf("listed job without the step = %+v, want the step's name and no conclusion", jobs[1])
	}
	if jobs[2].ApplyStep != nil || jobs[2].ApplyStepConclusion != nil {
		t.Fatalf("unlisted job = %+v, want neither", jobs[2])
	}
	for _, job := range RunJobs("acme/widgets", 1, fetched, Production{JobNames: production.JobNames}) {
		if job.ApplyStep != nil || job.ApplyStepConclusion != nil {
			t.Fatalf("with no step configured, job %q = %+v, want neither", job.Name, job)
		}
	}
}

func TestListWorkflowRunJobsPaginatesAcrossPages(t *testing.T) {
	t.Parallel()
	fake := newFakeGitHub(t)
	var pagesSeen []string
	fake.handle("GET /repos/acme/widgets/actions/runs/7/jobs", func(w http.ResponseWriter, r *http.Request) {
		page := r.URL.Query().Get("page")
		pagesSeen = append(pagesSeen, page)
		switch page {
		case "1":
			githubtest.LinkNextPage(w, r, 2)
			mustEncode(t, w, map[string]any{"total_count": 110, "jobs": repeatJobItems(100)})
		case "2":
			mustEncode(t, w, map[string]any{"total_count": 110, "jobs": repeatJobItems(10)})
		default:
			refuseRequest(t, w, "unexpected page %q", page)
		}
	})
	client := fake.newTestClient()

	jobs, _, err := ListWorkflowRunJobs(t.Context(), clock.Real(), client, "acme", "widgets", 7)
	if err != nil {
		t.Fatalf("ListWorkflowRunJobs: %v", err)
	}
	if len(jobs) != 110 {
		t.Fatalf("len(jobs) = %d, want 110", len(jobs))
	}
	if len(pagesSeen) != 2 || pagesSeen[0] != "1" || pagesSeen[1] != "2" {
		t.Fatalf("pages fetched = %v, want [1 2]", pagesSeen)
	}
	if mints := fake.tokenMints.Load(); mints != 1 {
		t.Fatalf("minted %d installation tokens over two pages, want 1", mints)
	}
}

func repeatJobItems(n int) []map[string]any {
	items := make([]map[string]any, n)
	for i := range n {
		items[i] = map[string]any{"name": "job", "conclusion": "success", "started_at": "2024-01-01T00:00:00Z", "completed_at": "2024-01-01T00:01:00Z"}
	}
	return items
}

// TestTheLatestAttemptsJobsListingIsWholeOnlyWhereItsJobsReachOneTotal: the listing of a run's
// latest attempt is whole where its two pages hold every job GitHub counts, two of one name among
// them, and not whole where the second page repeats the first page's jobs, though the jobs listed
// then outnumber the total, where the second page comes back empty, or where GitHub counts one job
// more on the second page than on the first, though the jobs listed reach the first page's count.
func TestTheLatestAttemptsJobsListingIsWholeOnlyWhereItsJobsReachOneTotal(t *testing.T) {
	t.Parallel()
	job := func(checkRun int, name string) map[string]any {
		return map[string]any{"name": name, "check_run_url": fmt.Sprintf("https://api.github.com/repos/acme/widgets/check-runs/%d", checkRun),
			"conclusion": "success", "started_at": "2024-01-01T00:00:00Z", "completed_at": "2024-01-01T00:01:00Z"}
	}
	named := func(from, n int) []map[string]any {
		items := make([]map[string]any, n)
		for i := range n {
			items[i] = job(from+i+1, fmt.Sprintf("job-%d", from+i))
		}
		return items
	}
	held := runJobsPageSize + 1
	for _, row := range []struct {
		name        string
		secondTotal int
		second      []map[string]any
		listed      int
		whole       bool
	}{
		{"two pages that hold every job", held, named(runJobsPageSize, 1), held, true},
		{"two jobs of one name", held, []map[string]any{job(held, "job-0")}, held, true},
		{"a second page that repeats the first", held, named(0, runJobsPageSize), 2 * runJobsPageSize, false},
		{"a second page that comes back empty", held, nil, runJobsPageSize, false},
		{"a total that grows between the pages", held + 1, named(runJobsPageSize, 1), held, false},
	} {
		fake := newFakeGitHub(t)
		fake.handle("GET /repos/acme/widgets/actions/runs/7/jobs", func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Query().Get("page") == "2" {
				mustEncode(t, w, map[string]any{"total_count": row.secondTotal, "jobs": append([]map[string]any{}, row.second...)})
				return
			}
			githubtest.LinkNextPage(w, r, 2)
			mustEncode(t, w, map[string]any{"total_count": held, "jobs": named(0, runJobsPageSize)})
		})
		jobs, whole, err := ListWorkflowRunJobs(t.Context(), clock.Real(), fake.newTestClient(), "acme", "widgets", 7)
		if err != nil || len(jobs) != row.listed || whole != row.whole {
			t.Errorf("%s: listed %d jobs, whole %t, %v; want %d jobs, whole %t and no error", row.name, len(jobs), whole, err, row.listed, row.whole)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestListWorkflowRunJobsUpstream404IsWrapped(t *testing.T) {
	t.Parallel()
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/widgets/actions/runs/404/jobs", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	})
	client := fake.newTestClient()

	_, _, err := ListWorkflowRunJobs(t.Context(), clock.Real(), client, "acme", "widgets", 404)
	if err == nil || !strings.Contains(err.Error(), "404") {
		t.Fatalf("ListWorkflowRunJobs: err = %v, want an error naming the 404 status", err)
	}
}

// If this test fails because it is brittle, delete it.
func TestListWorkflowRunJobsUpstream500IsWrapped(t *testing.T) {
	t.Parallel()
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/widgets/actions/runs/500/jobs", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	})
	client := fake.newTestClient()

	_, _, err := ListWorkflowRunJobs(t.Context(), clock.Real(), client, "acme", "widgets", 500)
	if err == nil || !strings.Contains(err.Error(), "500") {
		t.Fatalf("ListWorkflowRunJobs: err = %v, want an error naming the 500 status", err)
	}
}

func TestFetchWorkflowRunReadsThePathTheRepositoryAndTheReferencedWorkflows(t *testing.T) {
	t.Parallel()
	const head, called = "480dd5d418bb723d963c83e62504b328cfb96d18", "dc2fbe47174859d64c1f2b3ee14c459bfdc503ed"
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/widgets/actions/runs/{run_id}", func(w http.ResponseWriter, r *http.Request) {
		run := map[string]any{
			"id": 46005406939, "run_attempt": 2, "path": ".github/workflows/ci-results-push.yaml", "event": "push",
			"status": "completed", "conclusion": "success", "head_branch": "feature", "head_sha": head,
			"created_at": "2026-11-27T13:14:34Z", "updated_at": "2026-11-27T13:39:29Z",
			"repository": map[string]any{"full_name": "acme/widgets"},
			"referenced_workflows": []map[string]any{
				{"path": "acme/widgets/.github/workflows/ci-results.yaml@refs/heads/main", "sha": called, "ref": "refs/heads/main"},
				{"path": "acme/widgets/.github/workflows/lint.yaml@" + called, "sha": called},
			},
		}
		if r.PathValue("run_id") == "8" {
			run["id"], run["path"], run["event"], run["referenced_workflows"] = 8, ".github/workflows/ci-results.yaml", "schedule", []any{}
		}
		mustEncode(t, w, run)
	})
	client := fake.newTestClient()

	run, err := FetchWorkflowRun(t.Context(), clock.Real(), client, "acme", "widgets", 46005406939)
	if err != nil {
		t.Fatalf("FetchWorkflowRun: %v", err)
	}
	if run.RunID != 46005406939 || run.RunAttempt == nil || *run.RunAttempt != 2 || run.Path != ".github/workflows/ci-results-push.yaml" ||
		run.Event == nil || *run.Event != "push" || run.Status != "completed" || run.Conclusion == nil || *run.Conclusion != "success" ||
		run.HeadBranch == nil || *run.HeadBranch != "feature" || run.HeadSHA != head {
		t.Fatalf("run = %+v, want GitHub's id, attempt, path, event, status, conclusion, branch and commit", run)
	}
	if run.Repository != "acme/widgets" {
		t.Fatalf("repository = %q, want acme/widgets", run.Repository)
	}
	want := []ReferencedWorkflow{
		{Path: "acme/widgets/.github/workflows/ci-results.yaml@refs/heads/main", Ref: "refs/heads/main", SHA: called},
		{Path: "acme/widgets/.github/workflows/lint.yaml@" + called, SHA: called},
	}
	if !slices.Equal(run.ReferencedWorkflows, want) {
		t.Fatalf("referenced workflows = %+v, want %+v", run.ReferencedWorkflows, want)
	}

	scheduled, err := FetchWorkflowRun(t.Context(), clock.Real(), client, "acme", "widgets", 8)
	if err != nil {
		t.Fatalf("FetchWorkflowRun: %v", err)
	}
	if scheduled.Path != ".github/workflows/ci-results.yaml" || scheduled.Event == nil || *scheduled.Event != "schedule" ||
		scheduled.Repository != "acme/widgets" || len(scheduled.ReferencedWorkflows) != 0 {
		t.Fatalf("scheduled run = %+v, want its path and event, its repository and no referenced workflow", scheduled)
	}
}

func TestRunReadsTellNotFoundAndRefusedApart(t *testing.T) {
	t.Parallel()
	reads := map[string]func(*githubapp.Client) error{
		"the run": func(c *githubapp.Client) error {
			_, err := FetchWorkflowRun(t.Context(), clock.Real(), c, "acme", "widgets", 7)
			return err
		},
		"the latest attempt's jobs": func(c *githubapp.Client) error {
			_, _, err := ListWorkflowRunJobs(t.Context(), clock.Real(), c, "acme", "widgets", 7)
			return err
		},
		"one attempt's jobs": func(c *githubapp.Client) error {
			_, err := ListWorkflowRunAttemptJobs(t.Context(), clock.Real(), c, "acme", "widgets", 7, 2)
			return err
		},
		"the artifacts": func(c *githubapp.Client) error {
			_, err := ListWorkflowRunArtifacts(t.Context(), clock.Real(), c, "acme", "widgets", 7, "spec-report--go-checks")
			return err
		},
	}
	reset := strconv.FormatInt(time.Now().Add(time.Hour).Unix(), 10)
	for _, row := range []struct {
		name    string
		status  int
		header  map[string]string
		is      error
		limited bool
	}{
		{name: "a 404", status: http.StatusNotFound, is: ErrRunNotFound},
		{name: "a 403", status: http.StatusForbidden, is: ErrRunRefused},
		{name: "a rate limit at 403", status: http.StatusForbidden, header: map[string]string{"X-RateLimit-Remaining": "0", "X-RateLimit-Reset": reset}, limited: true},
		{name: "a 500", status: http.StatusInternalServerError},
	} {
		fake := newFakeGitHub(t)
		answer := func(w http.ResponseWriter, _ *http.Request) {
			for name, value := range row.header {
				w.Header().Set(name, value)
			}
			w.WriteHeader(row.status)
			mustEncode(t, w, map[string]any{"message": http.StatusText(row.status)})
		}
		for _, route := range []string{"/runs/7", "/runs/7/jobs", "/runs/7/attempts/2/jobs", "/runs/7/artifacts"} {
			fake.handle("GET /repos/acme/widgets/actions"+route, answer)
		}
		client := fake.newTestClient()
		for name, read := range reads {
			err := read(client)
			var limited *githubapp.RateLimitError
			var answered *githubapp.StatusError
			switch {
			case err == nil:
				t.Errorf("%s answered %s: no error", name, row.name)
			case errors.As(err, &limited) != row.limited:
				t.Errorf("%s answered %s: err = %v, a rate limit: %v, want %v", name, row.name, err, !row.limited, row.limited)
			case errors.Is(err, ErrRunNotFound) != (row.is == ErrRunNotFound), errors.Is(err, ErrRunRefused) != (row.is == ErrRunRefused):
				t.Errorf("%s answered %s: err = %v, want an error that is %v and no other kind", name, row.name, err, row.is)
			case !row.limited && (!errors.As(err, &answered) || answered.Status != row.status):
				t.Errorf("%s answered %s: err = %v, want GitHub's status beside it", name, row.name, err)
			}
		}
	}
}

func TestListWorkflowRunAttemptJobsReadsARecordedAnswer(t *testing.T) {
	t.Parallel()
	const commit = "9c715778818bddbafebc9b15e6ab5b11b8e246d4"
	recorded, err := os.ReadFile("testdata/run-attempt-jobs.json")
	if err != nil {
		t.Fatalf("read the recorded answer: %v", err)
	}
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/widgets/actions/runs/46572710309/attempts/1/jobs", func(w http.ResponseWriter, r *http.Request) {
		if query := r.URL.Query(); query.Has("filter") || query.Get("per_page") != strconv.Itoa(runJobsPageSize) || query.Get("page") != "1" {
			t.Errorf("jobs request query = %q, want per_page=%d&page=1 and no filter", r.URL.RawQuery, runJobsPageSize)
		}
		w.Write(recorded)
	})

	jobs, err := ListWorkflowRunAttemptJobs(t.Context(), clock.Real(), fake.newTestClient(), "acme", "widgets", 46572710309, 1)
	if err != nil {
		t.Fatalf("ListWorkflowRunAttemptJobs: %v", err)
	}
	want := []struct {
		checkRun   int64
		name       string
		conclusion string
	}{
		{142387493149, "changes", "success"},
		{142387495043, "changelog-fragments", "skipped"},
		{142387788929, "lint / lint", "success"},
		{142387789012, "lint / private-names", "success"},
		{142387789228, "daemon-go / daemon-go (leg 2)", "success"},
	}
	if len(jobs) != len(want) {
		t.Fatalf("listed %d jobs, want %d", len(jobs), len(want))
	}
	for i, job := range jobs {
		if job.CheckRunID != want[i].checkRun || job.Name != want[i].name ||
			job.Conclusion == nil || *job.Conclusion != want[i].conclusion || job.HeadSHA != commit {
			t.Errorf("job %d = %+v, want check run %d, %q, %s, at %s", i, job, want[i].checkRun, want[i].name, want[i].conclusion, commit)
		}
	}
}

func TestAJobsCheckRunIsTheOneItsURLNames(t *testing.T) {
	t.Parallel()
	for url, want := range map[string]int64{
		"https://api.github.com/repos/acme/widgets/check-runs/42": 42,
		"": 0,
		"https://api.github.com/repos/acme/widgets/check-runs/":    0,
		"https://api.github.com/repos/acme/widgets/check-runs/x":   0,
		"https://api.github.com/repos/acme/widgets/check-runs/-3":  0,
		"https://api.github.com/repos/acme/widgets/check-suites/9": 0,
	} {
		jobs, _, err := DecodeJobsPage([]byte(`{"total_count":1,"jobs":[{"id":42,"name":"build","check_run_url":"` + url + `"}]}`))
		if err != nil || len(jobs) != 1 || jobs[0].CheckRunID != want {
			t.Errorf("check_run_url %q: jobs = %+v, %v; want the check run %d", url, jobs, err, want)
		}
	}
}

func TestListWorkflowRunArtifactsReadsEveryPageOfTheName(t *testing.T) {
	t.Parallel()
	const name, digest = "spec-report--go-checks", "sha256:8b0954edd39155146c732d28a4681bec288cd5c087174ed029778b7c832171ef"
	fake := newFakeGitHub(t)
	var pages atomic.Int64
	fake.handle("GET /repos/acme/widgets/actions/runs/7/artifacts", func(w http.ResponseWriter, r *http.Request) {
		query := r.URL.Query()
		page, err := strconv.Atoi(query.Get("page"))
		if err != nil || query.Get("name") != name || query.Get("per_page") != strconv.Itoa(artifactsPageSize) {
			t.Errorf("artifacts request query = %q, want name=%s, per_page=%d and a page", r.URL.RawQuery, name, artifactsPageSize)
		}
		pages.Add(1)
		count := artifactsPageSize
		if page == 2 {
			count = 1
		}
		artifacts := make([]map[string]any, count)
		for i := range artifacts {
			id := 15201889647 + int64((page-1)*artifactsPageSize+i)
			artifacts[i] = map[string]any{
				"id": id, "node_id": "MDg6QXJ0aWZhY3QxNTIwMTg4OTY0Nw==", "name": name, "size_in_bytes": 35079686,
				"url":                  "https://api.github.com/repos/acme/widgets/actions/artifacts/" + strconv.FormatInt(id, 10),
				"archive_download_url": "https://api.github.com/repos/acme/widgets/actions/artifacts/" + strconv.FormatInt(id, 10) + "/zip",
				"expired":              false, "digest": digest,
				"created_at": "2026-11-27T13:39:05Z", "updated_at": "2026-11-27T13:39:05Z", "expires_at": "2026-12-04T13:39:05Z",
				"workflow_run": map[string]any{"id": 7, "repository_id": 1, "head_repository_id": 1, "head_branch": "main", "head_sha": "480dd5d418bb723d963c83e62504b328cfb96d18"},
			}
		}
		if page == 2 {
			artifacts[0]["expired"], artifacts[0]["digest"], artifacts[0]["workflow_run"] = true, nil, nil
		} else {
			githubtest.LinkNextPage(w, r, 2)
		}
		mustEncode(t, w, map[string]any{"total_count": artifactsPageSize + 1, "artifacts": artifacts})
	})

	artifacts, err := ListWorkflowRunArtifacts(t.Context(), clock.Real(), fake.newTestClient(), "acme", "widgets", 7, name)
	if err != nil {
		t.Fatalf("ListWorkflowRunArtifacts: %v", err)
	}
	if len(artifacts) != artifactsPageSize+1 || pages.Load() != 2 {
		t.Fatalf("listed %d artifacts over %d pages, want %d over 2", len(artifacts), pages.Load(), artifactsPageSize+1)
	}
	first := FetchedArtifact{ID: 15201889647, Name: name, SizeInBytes: 35079686, Digest: digest, RunID: 7,
		HeadSHA: "480dd5d418bb723d963c83e62504b328cfb96d18", CreatedAt: time.Date(2026, 11, 27, 13, 39, 5, 0, time.UTC)}
	if artifacts[0] != first {
		t.Fatalf("artifacts[0] = %+v, want %+v", artifacts[0], first)
	}
	last := artifacts[artifactsPageSize]
	if last.ID != 15201889647+artifactsPageSize || !last.Expired || last.Digest != "" || last.RunID != 0 || last.HeadSHA != "" {
		t.Fatalf("the last artifact = %+v, want it expired with no digest and no run", last)
	}
}

type runListingRead struct {
	name  string
	route string
	key   string
	full  []map[string]any
	what  string
	list  func(*githubapp.Client) (int, error)
}

func runListingReads(t *testing.T) []runListingRead {
	artifactItems := make([]map[string]any, artifactsPageSize)
	for i := range artifactItems {
		artifactItems[i] = map[string]any{"id": i + 1, "name": "spec-report--go-checks", "workflow_run": map[string]any{"id": 7}}
	}
	return []runListingRead{
		{"one attempt's jobs", "/attempts/2/jobs", "jobs", repeatJobItems(runJobsPageSize), "jobs of acme/widgets run 7 attempt 2",
			func(c *githubapp.Client) (int, error) {
				jobs, err := ListWorkflowRunAttemptJobs(t.Context(), clock.Real(), c, "acme", "widgets", 7, 2)
				return len(jobs), err
			}},
		{"the artifacts", "/artifacts", "artifacts", artifactItems, `artifacts of acme/widgets run 7 named "spec-report--go-checks"`,
			func(c *githubapp.Client) (int, error) {
				artifacts, err := ListWorkflowRunArtifacts(t.Context(), clock.Real(), c, "acme", "widgets", 7, "spec-report--go-checks")
				return len(artifacts), err
			}},
		{"the latest attempt's jobs", "/jobs", "jobs", repeatJobItems(runJobsPageSize), "",
			func(c *githubapp.Client) (int, error) {
				jobs, _, err := ListWorkflowRunJobs(t.Context(), clock.Real(), c, "acme", "widgets", 7)
				return len(jobs), err
			}},
	}
}

// If this test fails because it is brittle, delete it.
func TestRunReadsOfACIResultsRunRefuseAListingShortOfItsTotal(t *testing.T) {
	t.Parallel()
	for _, read := range runListingReads(t) {
		for _, short := range []struct {
			name  string
			full  int
			total int
		}{
			{"an empty first page", 0, 3},
			{"an empty page after a full one", 1, len(read.full) + 5},
		} {
			fake := newFakeGitHub(t)
			fake.handle("GET /repos/acme/widgets/actions/runs/7"+read.route, func(w http.ResponseWriter, r *http.Request) {
				items := []map[string]any{}
				if page, err := strconv.Atoi(r.URL.Query().Get("page")); err == nil && page <= short.full {
					items = read.full
					githubtest.LinkNextPage(w, r, page+1)
				}
				mustEncode(t, w, map[string]any{"total_count": short.total, read.key: items})
			})
			listed, err := read.list(fake.newTestClient())
			held := short.full * len(read.full)
			if read.what == "" {
				if err != nil || listed != held {
					t.Errorf("%s, %s: listed %d, %v; want the %d items of the pages before the empty one and no error", read.name, short.name, listed, err, held)
				}
				continue
			}
			page := short.full + 1
			if err == nil || !strings.Contains(err.Error(), fmt.Sprintf("list %s (page %d): ", read.what, page)) ||
				!strings.Contains(err.Error(), fmt.Sprintf(" %d of the %d items ", held, short.total)) {
				t.Errorf("%s, %s: listed %d, %v; want an error naming the %s, page %d and %d of the %d items", read.name, short.name, listed, err, read.what, page, held, short.total)
			}
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestRunReadsOfACIResultsRunRefuseAListingWhoseTotalChanges(t *testing.T) {
	t.Parallel()
	for _, read := range runListingReads(t) {
		held := len(read.full) + 1
		for _, change := range []struct {
			name          string
			first, second int
		}{
			{"a total that shrinks", held + 1, held},
			{"a total that grows", held, held + 1},
		} {
			fake := newFakeGitHub(t)
			fake.handle("GET /repos/acme/widgets/actions/runs/7"+read.route, func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Query().Get("page") {
				case "1":
					githubtest.LinkNextPage(w, r, 2)
					mustEncode(t, w, map[string]any{"total_count": change.first, read.key: read.full})
				case "2":
					mustEncode(t, w, map[string]any{"total_count": change.second, read.key: read.full[:1]})
				default:
					mustEncode(t, w, map[string]any{"total_count": change.second, read.key: []map[string]any{}})
				}
			})
			listed, err := read.list(fake.newTestClient())
			if read.what == "" {
				if err != nil || listed != held {
					t.Errorf("%s, %s: listed %d, %v; want the %d items the pages hold and no error", read.name, change.name, listed, err, held)
				}
				continue
			}
			want := fmt.Sprintf("list %s (page 2): GitHub counts %d items, and counted %d on page 1", read.what, change.second, change.first)
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("%s, %s: listed %d, %v; want an error that contains %q", read.name, change.name, listed, err, want)
			}
		}
	}
}

func TestRunReadsOfACIResultsRunReadATotalOfZeroAsAnEmptyListing(t *testing.T) {
	t.Parallel()
	fake := newFakeGitHub(t)
	var pages atomic.Int64
	empty := func(key string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			pages.Add(1)
			mustEncode(t, w, map[string]any{"total_count": 0, key: []map[string]any{}})
		}
	}
	fake.handle("GET /repos/acme/widgets/actions/runs/7/attempts/2/jobs", empty("jobs"))
	fake.handle("GET /repos/acme/widgets/actions/runs/7/artifacts", empty("artifacts"))
	client := fake.newTestClient()

	jobs, err := ListWorkflowRunAttemptJobs(t.Context(), clock.Real(), client, "acme", "widgets", 7, 2)
	if err != nil || len(jobs) != 0 {
		t.Fatalf("ListWorkflowRunAttemptJobs = %+v, %v; want no job and no error", jobs, err)
	}
	artifacts, err := ListWorkflowRunArtifacts(t.Context(), clock.Real(), client, "acme", "widgets", 7, "spec-report--go-checks")
	if err != nil || len(artifacts) != 0 {
		t.Fatalf("ListWorkflowRunArtifacts = %+v, %v; want no artifact and no error", artifacts, err)
	}
	if pages.Load() != 2 {
		t.Fatalf("asked GitHub for %d pages, want one of each listing", pages.Load())
	}
}

const storageSignature = "sig=storage-signature"

func artifactStorage(t *testing.T, answer http.HandlerFunc) string {
	t.Helper()
	return githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		if _, carried := r.Header["Authorization"]; carried {
			t.Errorf("storage was sent an Authorization header")
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		answer(w, r)
	}}) + "/blobs/9?" + storageSignature
}

func storing(zipped []byte) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) { w.Write(zipped) }
}

func serveDownload(t *testing.T, fake *fakeGitHub, answer http.HandlerFunc) *atomic.Int64 {
	t.Helper()
	asked := &atomic.Int64{}
	fake.handle("GET /repos/acme/widgets/actions/artifacts/9/zip", func(w http.ResponseWriter, r *http.Request) {
		asked.Add(1)
		if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ghs_fake_") {
			t.Errorf("GitHub's download was asked with Authorization %q, want the installation token", r.Header.Get("Authorization"))
		}
		answer(w, r)
	})
	return asked
}

func redirectTo(location string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Location", location)
		w.WriteHeader(http.StatusFound)
	}
}

func reportArtifact(zipped []byte) FetchedArtifact {
	sum := sha256.Sum256(zipped)
	return FetchedArtifact{ID: 9, Name: "spec-report--go-checks", SizeInBytes: int64(len(zipped)), Digest: "sha256:" + hex.EncodeToString(sum[:]), RunID: 7}
}

func zipOf(t *testing.T, entries ...[2]string) []byte {
	t.Helper()
	var zipped bytes.Buffer
	writer := zip.NewWriter(&zipped)
	for _, entry := range entries {
		file, err := writer.Create(entry[0])
		if err != nil {
			t.Fatalf("zip %s: %v", entry[0], err)
		}
		if _, err := file.Write([]byte(entry[1])); err != nil {
			t.Fatalf("zip %s: %v", entry[0], err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("close the zip: %v", err)
	}
	return zipped.Bytes()
}

func TestReadArtifactFileReadsTheReportWithoutHandingStorageTheToken(t *testing.T) {
	t.Parallel()
	const report = `{"Action":"pass","Package":"example.com/widgets","Test":"TestWidgets"}` + "\n"
	zipped := zipOf(t, [2]string{"report.jsonl", report})
	var stored atomic.Int64
	location := artifactStorage(t, func(w http.ResponseWriter, r *http.Request) {
		stored.Add(1)
		if r.URL.RawQuery != storageSignature {
			t.Errorf("storage was asked %q, want the location GitHub named", r.URL.String())
		}
		w.Write(zipped)
	})
	fake := newFakeGitHub(t)
	asked := serveDownload(t, fake, redirectTo(location))

	read, err := ReadArtifactFile(t.Context(), clock.Real(), fake.newTestClient(), "acme", "widgets", reportArtifact(zipped), "report.jsonl", SpecReportLimit)
	if err != nil || string(read) != report {
		t.Fatalf("ReadArtifactFile = %q, %v; want the report", read, err)
	}
	if asked.Load() != 1 || stored.Load() != 1 {
		t.Fatalf("GitHub was asked %d times and storage %d, want once each", asked.Load(), stored.Load())
	}
}

func TestReadArtifactFileRefusesBytesThatAreNotTheDigest(t *testing.T) {
	t.Parallel()
	zipped := zipOf(t, [2]string{"report.jsonl", "{}\n"})
	other := reportArtifact([]byte("another zip")).Digest
	for _, row := range []struct {
		digest string
		asked  int64
	}{
		{other, 1},
		{"", 0},
		{"sha1:" + strings.Repeat("ab", 20), 0},
		{"sha256:" + strings.Repeat("zz", 32), 0},
		{reportArtifact(zipped).Digest + "0", 0},
	} {
		fake := newFakeGitHub(t)
		asked := serveDownload(t, fake, redirectTo(artifactStorage(t, storing(zipped))))
		artifact := reportArtifact(zipped)
		artifact.Digest = row.digest
		read, err := ReadArtifactFile(t.Context(), clock.Real(), fake.newTestClient(), "acme", "widgets", artifact, "report.jsonl", SpecReportLimit)
		if !errors.Is(err, ErrArtifactDigestMismatch) || read != nil || asked.Load() != row.asked {
			t.Errorf("digest %q: ReadArtifactFile = %q, %v after %d downloads; want ErrArtifactDigestMismatch after %d", row.digest, read, err, asked.Load(), row.asked)
		}
	}
}

func TestReadArtifactFileHoldsTheArtifactToTheBound(t *testing.T) {
	t.Parallel()
	const limit = 1024
	noise := make([]byte, 0, 2*limit)
	for seed := sha256.Sum256([]byte("noise")); len(noise) < 2*limit; seed = sha256.Sum256(seed[:]) {
		noise = append(noise, seed[:]...)
	}
	atBound := strings.Repeat("a", limit)
	for _, row := range []struct {
		name   string
		zipped []byte
		listed int64
		asked  int64
		whole  string
	}{
		{name: "an artifact listed over the bound", zipped: zipOf(t, [2]string{"report.jsonl", "{}"}), listed: limit + 1},
		{name: "a zip past the bound", zipped: zipOf(t, [2]string{"report.jsonl", string(noise)}), listed: 100, asked: 1},
		{name: "a file past the bound", zipped: zipOf(t, [2]string{"report.jsonl", atBound + "a"}), asked: 1},
		{name: "a file at the bound", zipped: zipOf(t, [2]string{"report.jsonl", atBound}), asked: 1, whole: atBound},
	} {
		fake := newFakeGitHub(t)
		asked := serveDownload(t, fake, redirectTo(artifactStorage(t, storing(row.zipped))))
		artifact := reportArtifact(row.zipped)
		if row.listed != 0 {
			artifact.SizeInBytes = row.listed
		}
		read, err := ReadArtifactFile(t.Context(), clock.Real(), fake.newTestClient(), "acme", "widgets", artifact, "report.jsonl", limit)
		if row.whole != "" && (err != nil || string(read) != row.whole) {
			t.Errorf("%s: ReadArtifactFile = %d bytes, %v; want the file whole", row.name, len(read), err)
		}
		if row.whole == "" && (!errors.Is(err, ErrArtifactTooLarge) || read != nil) {
			t.Errorf("%s: ReadArtifactFile = %d bytes, %v; want ErrArtifactTooLarge", row.name, len(read), err)
		}
		if asked.Load() != row.asked {
			t.Errorf("%s: GitHub was asked for the download %d times, want %d", row.name, asked.Load(), row.asked)
		}
	}
}

func TestReadArtifactFileRefusesAZipOfAnotherShape(t *testing.T) {
	t.Parallel()
	raw := func(header *zip.FileHeader, content string) []byte {
		var zipped bytes.Buffer
		writer := zip.NewWriter(&zipped)
		file, err := writer.CreateRaw(header)
		if err == nil {
			_, err = file.Write([]byte(content))
		}
		if err == nil {
			err = writer.Close()
		}
		if err != nil {
			t.Fatalf("zip %s: %v", header.Name, err)
		}
		return zipped.Bytes()
	}
	link := &zip.FileHeader{Name: "report.jsonl", Method: zip.Store, CRC32: crc32.ChecksumIEEE([]byte("target")), CompressedSize64: 6, UncompressedSize64: 6}
	link.SetMode(fs.ModeSymlink | 0o777)
	corrupt := &zip.FileHeader{Name: "report.jsonl", Method: zip.Store, CRC32: crc32.ChecksumIEEE([]byte("{}\n")) ^ 1, CompressedSize64: 3, UncompressedSize64: 3}
	for _, row := range []struct {
		name   string
		zipped []byte
	}{
		{"bytes that are no zip", []byte("not a zip")},
		{"a zip of no entry", zipOf(t)},
		{"a zip of another file", zipOf(t, [2]string{"other.jsonl", "{}\n"})},
		{"a zip of two files", zipOf(t, [2]string{"report.jsonl", "{}\n"}, [2]string{"extra.txt", "x"})},
		{"a zip of a link by the name", raw(link, "target")},
		{"a zip of a file that fails its checksum", raw(corrupt, "{}\n")},
	} {
		fake := newFakeGitHub(t)
		serveDownload(t, fake, redirectTo(artifactStorage(t, storing(row.zipped))))
		read, err := ReadArtifactFile(t.Context(), clock.Real(), fake.newTestClient(), "acme", "widgets", reportArtifact(row.zipped), "report.jsonl", SpecReportLimit)
		if !errors.Is(err, ErrArtifactShape) || read != nil {
			t.Errorf("%s: ReadArtifactFile = %q, %v; want ErrArtifactShape", row.name, read, err)
		}
	}
}

func TestReadArtifactFileTellsGoneAndRefusedApart(t *testing.T) {
	t.Parallel()
	zipped := zipOf(t, [2]string{"report.jsonl", "{}\n"})
	answering := func(status int) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(status)
			mustEncode(t, w, map[string]any{"message": http.StatusText(status)})
		}
	}
	for _, row := range []struct {
		name    string
		expired bool
		github  func(t *testing.T) http.HandlerFunc
		is      error
		asked   int64
	}{
		{name: "an expired artifact", expired: true, github: func(*testing.T) http.HandlerFunc { return answering(http.StatusGone) }, is: ErrArtifactNotFound},
		{name: "GitHub's 404", github: func(*testing.T) http.HandlerFunc { return answering(http.StatusNotFound) }, is: ErrArtifactNotFound, asked: 1},
		{name: "GitHub's 410", github: func(*testing.T) http.HandlerFunc { return answering(http.StatusGone) }, is: ErrArtifactNotFound, asked: 1},
		{name: "GitHub's 403", github: func(*testing.T) http.HandlerFunc { return answering(http.StatusForbidden) }, is: ErrRunRefused, asked: 1},
		{name: "storage's 403", github: func(t *testing.T) http.HandlerFunc {
			return redirectTo(artifactStorage(t, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusForbidden) }))
		}, asked: 1},
	} {
		fake := newFakeGitHub(t)
		asked := serveDownload(t, fake, row.github(t))
		artifact := reportArtifact(zipped)
		artifact.Expired = row.expired
		_, err := ReadArtifactFile(t.Context(), clock.Real(), fake.newTestClient(), "acme", "widgets", artifact, "report.jsonl", SpecReportLimit)
		kinds := []error{ErrArtifactNotFound, ErrRunRefused, ErrArtifactTooLarge, ErrArtifactDigestMismatch, ErrArtifactShape}
		if err == nil || strings.Contains(err.Error(), storageSignature) {
			t.Errorf("%s: err = %v, want an error that names no storage location", row.name, err)
		}
		for _, kind := range kinds {
			if errors.Is(err, kind) != (kind == row.is) {
				t.Errorf("%s: err = %v, is %v: %v, want %v", row.name, err, kind, kind != row.is, kind == row.is)
			}
		}
		if asked.Load() != row.asked {
			t.Errorf("%s: GitHub was asked for the download %d times, want %d", row.name, asked.Load(), row.asked)
		}
	}
}

func collectWorkflowRuns(ctx context.Context, waits pageClock, client *githubapp.Client, owner, repo, workflowPath string, since, until time.Time) ([]FetchedRun, error) {
	var runs []FetchedRun
	err := ListWorkflowRuns(ctx, waits, client, owner, repo, workflowPath, since, until, githubResultCap, githubapp.WorkflowRunsPageSize, nil, func(_ time.Time, window []FetchedRun) error {
		runs = append(runs, window...)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return runs, nil
}
