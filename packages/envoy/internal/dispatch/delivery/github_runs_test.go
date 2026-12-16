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
	"io"
	"io/fs"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/githubtest"
)

// expiringTokens makes fake mint installation tokens that live 250 ms on a fake clock, under
// githubapp's own five-minute renewal margin, so the client mints one each time it is asked for a
// token, and counts every request that carries a token past its expiry on that clock, which it
// answers as GitHub does: 401 Bad credentials. A handler that returns true has answered. outlive
// moves the clock past a token's life, so every token minted before it has expired: a page handler
// that calls it before it answers stands for a page answered after its token expired.
//
// The clock moves only by outlive (clocktest.New), so no time a loaded machine takes between a
// mint and the request that carries the token can expire it. The client reads a token's
// expires_at on its own wall clock (githubapp.Client.Token, whose clock no option sets) and keeps
// it until five minutes before it (tokenExpirySlack). The fake clock starts at the wall clock's
// moment and each outlive moves it on twice a token's life, so every expiry it stamps lies well
// inside that margin of the client's moment, and the client still mints a token each time.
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

// TestListWorkflowRunsAsksForATokenPerPage: a walk whose pages outlast the installation token its
// first page used goes on with a new one and never sends an expired token. A reconcile walk over a
// busy repository runs past a token's hour, and GitHub answers the next page 401 Bad credentials.
// The first page here is answered after its token has expired.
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

// TestListWorkflowRunJobsAsksForATokenPerPage: a run's jobs pages, too, each ask for a token, so a
// page answered after the previous page's token expired is asked for with a new one.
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
			mustEncode(t, w, map[string]any{"total_count": runJobsPageSize + 5, "jobs": repeatJobItems(runJobsPageSize)})
		default:
			mustEncode(t, w, map[string]any{"total_count": runJobsPageSize + 5, "jobs": repeatJobItems(5)})
		}
	})
	jobs, err := ListWorkflowRunJobs(t.Context(), clock.Real(), fake.newTestClient(), "acme", "widgets", 7)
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
					// A run with exactly one associated pull request.
					"id": 1, "head_sha": "sha1", "html_url": "https://github.com/acme/widgets/actions/runs/1",
					"status": "completed", "conclusion": "success", "head_branch": "main", "event": "push",
					"run_started_at": "2024-01-01T00:00:00Z", "created_at": "2024-01-01T00:00:00Z",
					"updated_at":    "2024-01-01T00:10:00Z",
					"head_commit":   map[string]any{"timestamp": "2023-12-31T23:55:00Z"},
					"pull_requests": []map[string]any{{"number": 7}},
				},
				{
					// A run with zero associated pull requests (e.g. a push run).
					"id": 2, "head_sha": "sha2", "html_url": "https://github.com/acme/widgets/actions/runs/2",
					"status": "completed", "conclusion": "failure", "head_branch": "", "event": "",
					"run_started_at": "2024-01-01T01:00:00Z", "created_at": "2024-01-01T01:00:00Z",
					"updated_at":    "2024-01-01T01:05:00Z",
					"head_commit":   map[string]any{"timestamp": "2024-01-01T00:59:00Z"},
					"pull_requests": []map[string]any{},
				},
				{
					// A run with more than one associated pull request, and a conclusion the
					// delivery_runs schema's check constraint does not accept.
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
	// Each page asks for its token; under GitHub's hour the cached one answers the second ask.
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
	// GitHub's created:A..B qualifier is inclusive on BOTH ends, so the second half must start
	// one second after the midpoint (GitHub's own query granularity), not at the midpoint itself
	// -- otherwise a run created exactly at the midpoint would be counted in both halves.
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

// TestListWorkflowEventRunsAsksGitHubForThatEventAlone: the read of one event's runs names the
// event and the creation range to GitHub, and answers every run GitHub lists in it. A listing that
// sent no event would answer the workflow's pull-request and push runs beside its merge-group runs.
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

// TestListWorkflowEventRunsRefusesAWindowGitHubListsShort: a window whose pages end before the
// runs GitHub named for it is refused, naming how many of them it listed, rather than answered
// with the part it holds. GitHub names 15 runs here and its second page holds none.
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

	jobs, err := ListWorkflowRunJobs(t.Context(), clock.Real(), client, "acme", "widgets", 42)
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

// TestRunJobsRecordsTheApplyStepOfAListedJob proves that only listed production jobs carry the
// configured apply step and its conclusion into the stored representation.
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
			mustEncode(t, w, map[string]any{"total_count": 110, "jobs": repeatJobItems(100)})
		case "2":
			mustEncode(t, w, map[string]any{"total_count": 110, "jobs": repeatJobItems(10)})
		default:
			refuseRequest(t, w, "unexpected page %q", page)
		}
	})
	client := fake.newTestClient()

	jobs, err := ListWorkflowRunJobs(t.Context(), clock.Real(), client, "acme", "widgets", 7)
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

func TestListWorkflowRunJobsUpstream404IsWrapped(t *testing.T) {
	t.Parallel()
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/widgets/actions/runs/404/jobs", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	})
	client := fake.newTestClient()

	_, err := ListWorkflowRunJobs(t.Context(), clock.Real(), client, "acme", "widgets", 404)
	if err == nil || !strings.Contains(err.Error(), "404") {
		t.Fatalf("ListWorkflowRunJobs: err = %v, want an error naming the 404 status", err)
	}
}

func TestListWorkflowRunJobsUpstream500IsWrapped(t *testing.T) {
	t.Parallel()
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/widgets/actions/runs/500/jobs", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	})
	client := fake.newTestClient()

	_, err := ListWorkflowRunJobs(t.Context(), clock.Real(), client, "acme", "widgets", 500)
	if err == nil || !strings.Contains(err.Error(), "500") {
		t.Fatalf("ListWorkflowRunJobs: err = %v, want an error naming the 500 status", err)
	}
}

// TestFetchWorkflowRunReadsThePathTheRepositoryAndTheHeadRepository: the run read gives what the
// reader of CI runs holds it to, as GitHub's answer names it: its path, event, status,
// conclusion, branch, commit and attempt, its repository and its head repository, a fork's for a
// pull request from a fork. A run whose head repository GitHub names as null reads as none.
func TestFetchWorkflowRunReadsThePathTheRepositoryAndTheHeadRepository(t *testing.T) {
	t.Parallel()
	const head = "480dd5d418bb723d963c83e62504b328cfb96d18"
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/widgets/actions/runs/{run_id}", func(w http.ResponseWriter, r *http.Request) {
		run := map[string]any{
			"id": 46005406939, "run_attempt": 2, "path": ".github/workflows/ci.yaml", "event": "pull_request",
			"status": "completed", "conclusion": "success", "head_branch": "feature", "head_sha": head,
			"created_at": "2026-11-27T13:14:34Z", "updated_at": "2026-11-27T13:39:29Z",
			"repository": map[string]any{"full_name": "acme/widgets"}, "head_repository": map[string]any{"full_name": "someone/widgets"},
		}
		if r.PathValue("run_id") == "8" {
			run["id"], run["event"], run["head_repository"] = 8, "schedule", nil
		}
		mustEncode(t, w, run)
	})
	client := fake.newTestClient()

	run, err := FetchWorkflowRun(t.Context(), clock.Real(), client, "acme", "widgets", 46005406939)
	if err != nil {
		t.Fatalf("FetchWorkflowRun: %v", err)
	}
	if run.RunID != 46005406939 || run.RunAttempt == nil || *run.RunAttempt != 2 || run.Path != ".github/workflows/ci.yaml" ||
		run.Event == nil || *run.Event != "pull_request" || run.Status != "completed" || run.Conclusion == nil || *run.Conclusion != "success" ||
		run.HeadBranch == nil || *run.HeadBranch != "feature" || run.HeadSHA != head {
		t.Fatalf("run = %+v, want GitHub's id, attempt, path, event, status, conclusion, branch and commit", run)
	}
	if run.Repository != "acme/widgets" || run.HeadRepository != "someone/widgets" {
		t.Fatalf("repository = %q and head repository %q, want acme/widgets and someone/widgets", run.Repository, run.HeadRepository)
	}

	scheduled, err := FetchWorkflowRun(t.Context(), clock.Real(), client, "acme", "widgets", 8)
	if err != nil {
		t.Fatalf("FetchWorkflowRun: %v", err)
	}
	if scheduled.Event == nil || *scheduled.Event != "schedule" || scheduled.Repository != "acme/widgets" || scheduled.HeadRepository != "" {
		t.Fatalf("scheduled run = %+v, want its event, its repository and no head repository", scheduled)
	}
}

// TestRunReadsTellNotFoundAndRefusedApart: the run read and each listing of a run's parts answer
// GitHub's 404 as ErrRunNotFound and its 403 as ErrRunRefused, each with GitHub's status beside it.
// A rate limit behind a 403 is the *githubapp.RateLimitError and no refusal, and a 500 is neither.
func TestRunReadsTellNotFoundAndRefusedApart(t *testing.T) {
	t.Parallel()
	reads := map[string]func(*githubapp.Client) error{
		"the run": func(c *githubapp.Client) error {
			_, err := FetchWorkflowRun(t.Context(), clock.Real(), c, "acme", "widgets", 7)
			return err
		},
		"the latest attempt's jobs": func(c *githubapp.Client) error {
			_, err := ListWorkflowRunJobs(t.Context(), clock.Real(), c, "acme", "widgets", 7)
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

// TestListWorkflowRunAttemptJobsReadsARecordedAnswer: testdata/run-attempt-jobs.json is GitHub's
// answer to GET /repos/cybermonklabs/legion/actions/runs/46572710309/attempts/1/jobs, recorded on
// 2026-12-01 and cut to five of its jobs and a few fields of each: two jobs of the workflow
// itself, one of them skipped, two jobs of a called workflow, which GitHub names `<caller> /
// <job>`, and a leg of one. The read asks for that attempt's jobs with no filter and gives each
// job the check run its check_run_url names, its name, conclusion and commit. Here each job's
// check run has the job's id, as each of the 100 jobs of that answer's first page had; GitHub does
// not document that, and the read takes the check run from check_run_url.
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

// TestAJobsCheckRunIsTheOneItsURLNames: a job's check run is the id its check_run_url ends in, and
// none where that URL ends in no id.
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

// TestListWorkflowRunArtifactsReadsEveryPageOfTheName: the artifacts read asks for the run's
// artifacts of the name given, GitHub's most to a page, reads every page up to the total GitHub
// names, and gives each artifact's id, name, size, digest, expiry, run and creation time as
// GitHub's answer names them, in the shape of a recorded listing
// (packages/dispatch/e2e/__tests__/fixtures/shard-weights-run/run-46005406939-artifacts.json). A
// null digest and a null run read as empty.
func TestListWorkflowRunArtifactsReadsEveryPageOfTheName(t *testing.T) {
	t.Parallel()
	const name, digest = "spec-report--test-arm64--1", "sha256:8b0954edd39155146c732d28a4681bec288cd5c087174ed029778b7c832171ef"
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
	first := FetchedArtifact{ID: 15201889647, Name: name, SizeInBytes: 35079686, Digest: digest, RunID: 7, CreatedAt: time.Date(2026, 11, 27, 13, 39, 5, 0, time.UTC)}
	if artifacts[0] != first {
		t.Fatalf("artifacts[0] = %+v, want %+v", artifacts[0], first)
	}
	last := artifacts[artifactsPageSize]
	if last.ID != 15201889647+artifactsPageSize || !last.Expired || last.Digest != "" || last.RunID != 0 {
		t.Fatalf("the last artifact = %+v, want it expired with no digest and no run", last)
	}
}

// runListingRead is a read of one of the listings of run 7 of acme/widgets, which the tests of a
// CI-results run's reads each give the same pages.
type runListingRead struct {
	name  string
	route string           // the listing's route under the run's
	key   string           // the array of GitHub's answer that holds the listing's items
	full  []map[string]any // a full page of the listing
	what  string           // how an error names the listing; empty for the read that takes a short one
	list  func(*githubapp.Client) (int, error)
}

// runListingReads is one attempt's jobs and the artifacts of a name, each read whole, and the
// latest attempt's jobs, a read of a run that may still be running, which takes a short listing as
// it stands.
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
				jobs, err := ListWorkflowRunJobs(t.Context(), clock.Real(), c, "acme", "widgets", 7)
				return len(jobs), err
			}},
	}
}

// TestRunReadsOfACIResultsRunRefuseAListingShortOfItsTotal: one attempt's jobs and the artifacts
// are each read whole. An empty page that comes before the listing holds the total GitHub names is
// an error that names the listing, the page and how many of that total the listing holds, whether
// the empty page is the first or follows a full one. The latest attempt's jobs, a read of a run
// that may still be running, answer the same pages with the items the pages before the empty one
// held.
func TestRunReadsOfACIResultsRunRefuseAListingShortOfItsTotal(t *testing.T) {
	t.Parallel()
	for _, read := range runListingReads(t) {
		for _, short := range []struct {
			name  string
			full  int // the full pages before the empty one
			total int // the total GitHub names
		}{
			{"an empty first page", 0, 3},
			{"an empty page after a full one", 1, len(read.full) + 5},
		} {
			fake := newFakeGitHub(t)
			fake.handle("GET /repos/acme/widgets/actions/runs/7"+read.route, func(w http.ResponseWriter, r *http.Request) {
				items := []map[string]any{}
				if page, err := strconv.Atoi(r.URL.Query().Get("page")); err == nil && page <= short.full {
					items = read.full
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

// TestRunReadsOfACIResultsRunRefuseAListingWhoseTotalChanges: one attempt's jobs and the artifacts
// are each read whole, and a page whose total differs from the first page's is an error that names
// the listing, the page and both totals. The first page is full and the second holds one item:
// where the total shrinks by one between them, as when an item of the first page is gone before
// the second is read, the items listed add up to the second total, yet the item that moved onto the
// first page is on neither page read; where it grows by one, they are one short of it. The latest
// attempt's jobs answer the same pages with the items they hold and no error.
func TestRunReadsOfACIResultsRunRefuseAListingWhoseTotalChanges(t *testing.T) {
	t.Parallel()
	for _, read := range runListingReads(t) {
		held := len(read.full) + 1
		for _, change := range []struct {
			name          string
			first, second int // the total GitHub names on the first page, and on every later one
		}{
			{"a total that shrinks", held + 1, held},
			{"a total that grows", held, held + 1},
		} {
			fake := newFakeGitHub(t)
			fake.handle("GET /repos/acme/widgets/actions/runs/7"+read.route, func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Query().Get("page") {
				case "1":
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

// TestRunReadsOfACIResultsRunReadATotalOfZeroAsAnEmptyListing: an answer whose total_count is 0
// and whose first page is empty is a whole listing of no item, for one attempt's jobs and for the
// artifacts, each read in one page.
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

// storageSignature stands for the query of a storage location, which grants its read and so is
// named in no error.
const storageSignature = "sig=storage-signature"

// artifactStorage stands in for GitHub's artifact storage, which must never be handed the
// installation token: it refuses a request that carries an Authorization header, failing the test,
// and answers every other request with answer. It returns the location GitHub's stand-in redirects
// to.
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

// storing is a storage answer of zipped.
func storing(zipped []byte) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) { w.Write(zipped) }
}

// serveDownload makes fake answer the download of artifact 9 of acme/widgets with answer, failing
// the test for a download asked without an installation token, and counts the downloads asked for.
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

// redirectTo is GitHub's answer to a download: its redirect to location.
func redirectTo(location string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Location", location)
		w.WriteHeader(http.StatusFound)
	}
}

// reportArtifact is artifact 9 of run 7 as GitHub lists it: a zip of zipped's size and digest.
func reportArtifact(zipped []byte) FetchedArtifact {
	sum := sha256.Sum256(zipped)
	return FetchedArtifact{ID: 9, Name: "spec-report--test-arm64--1", SizeInBytes: int64(len(zipped)), Digest: "sha256:" + hex.EncodeToString(sum[:]), RunID: 7}
}

// zipOf is a zip of each entry, a name and its content, deflated.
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

// TestReadArtifactFileReadsTheReportWithoutHandingStorageTheToken: the report is read from GitHub's
// download, which GitHub's stand-in answers only to the installation token, with a redirect to
// storage, whose stand-in refuses a request that carries any Authorization header. The zip's
// sha256 is the artifact's digest, and the one file of the zip is the answer, within the bound a
// report is given.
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

// TestReadArtifactFileRefusesBytesThatAreNotTheDigest: a zip whose sha256 is not the digest GitHub
// lists is ErrArtifactDigestMismatch, and nothing inside it is read; an artifact whose digest is
// no sha256 is refused the same, before GitHub is asked for it.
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

// TestReadArtifactFileHoldsTheArtifactToTheBound: an artifact GitHub lists over the bound is
// ErrArtifactTooLarge before GitHub is asked for it, and so is a zip past the bound however small
// GitHub lists it, and a zip whose file is past the bound however small the zip. A file at the
// bound reads whole.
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

// TestReadArtifactFileRefusesAZipOfAnotherShape: a zip that is not one regular file of the name
// asked for, whose bytes match its checksum, is ErrArtifactShape, however its bytes match the
// digest: bytes that are no zip, a zip of no entry, of another file, of two files, of a link by the
// name, and of a file whose bytes fail its checksum.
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

// TestReadArtifactEntriesHandsAFileAsItIsUnzippedAndChecksItsEnd: the entries read hands an
// entry's reader its file of the zip whose sha256 is the artifact's digest, and reads the file to
// its end after the reader returns, so a reader that reads part of it still has its checksum
// checked: a file that fails its checksum is ErrArtifactShape, to a reader that reads it whole and
// to one that reads none of it. An error of the reader's own is answered as it is. A file past its
// bound, a zip past the zip bound and bytes that are not the digest are refused before the reader
// is called.
func TestReadArtifactEntriesHandsAFileAsItIsUnzippedAndChecksItsEnd(t *testing.T) {
	t.Parallel()
	const report = `{"Action":"pass","Package":"example.com/widgets","Test":"TestWidgets"}` + "\n"
	corrupt := &zip.FileHeader{Name: "report.jsonl", Method: zip.Store, CRC32: crc32.ChecksumIEEE([]byte(report)) ^ 1,
		CompressedSize64: uint64(len(report)), UncompressedSize64: uint64(len(report))}
	var corrupted bytes.Buffer
	writer := zip.NewWriter(&corrupted)
	file, err := writer.CreateRaw(corrupt)
	if err == nil {
		_, err = file.Write([]byte(report))
	}
	if err == nil {
		err = writer.Close()
	}
	if err != nil {
		t.Fatalf("zip the corrupt report: %v", err)
	}
	errOwn := errors.New("the reader's own error")
	whole := func(got *string) func(io.Reader) error {
		return func(r io.Reader) error {
			read, err := io.ReadAll(r)
			*got = string(read)
			return err
		}
	}
	for _, row := range []struct {
		name    string
		zipped  []byte
		digest  string
		limits  [2]int64
		read    func(*string) func(io.Reader) error
		called  bool
		want    string
		refusal error
	}{
		{name: "a report read whole", zipped: zipOf(t, [2]string{"report.jsonl", report}), limits: [2]int64{SpecReportZipLimit, SpecReportLimit},
			read: whole, called: true, want: report},
		{name: "a report read in part", zipped: zipOf(t, [2]string{"report.jsonl", report}), limits: [2]int64{SpecReportZipLimit, SpecReportLimit},
			read: func(got *string) func(io.Reader) error {
				return func(r io.Reader) error {
					part := make([]byte, 9)
					_, err := io.ReadFull(r, part)
					*got = string(part)
					return err
				}
			}, called: true, want: report[:9]},
		{name: "a file that fails its checksum, read whole", zipped: corrupted.Bytes(), limits: [2]int64{SpecReportZipLimit, SpecReportLimit},
			read: whole, called: true, want: report, refusal: ErrArtifactShape},
		{name: "a file that fails its checksum, read not at all", zipped: corrupted.Bytes(), limits: [2]int64{SpecReportZipLimit, SpecReportLimit},
			read: func(*string) func(io.Reader) error { return func(io.Reader) error { return nil } }, called: true, refusal: ErrArtifactShape},
		{name: "the reader's own error", zipped: zipOf(t, [2]string{"report.jsonl", report}), limits: [2]int64{SpecReportZipLimit, SpecReportLimit},
			read: func(*string) func(io.Reader) error { return func(io.Reader) error { return errOwn } }, called: true, refusal: errOwn},
		{name: "a file past the file bound", zipped: zipOf(t, [2]string{"report.jsonl", report}), limits: [2]int64{SpecReportZipLimit, int64(len(report)) - 1},
			read: whole, refusal: ErrArtifactTooLarge},
		{name: "a zip past the zip bound", zipped: zipOf(t, [2]string{"report.jsonl", report}), limits: [2]int64{8, SpecReportLimit},
			read: whole, refusal: ErrArtifactTooLarge},
		{name: "bytes that are not the digest", zipped: zipOf(t, [2]string{"report.jsonl", report}), digest: reportArtifact([]byte("another zip")).Digest,
			limits: [2]int64{SpecReportZipLimit, SpecReportLimit}, read: whole, refusal: ErrArtifactDigestMismatch},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			fake := newFakeGitHub(t)
			serveDownload(t, fake, redirectTo(artifactStorage(t, storing(row.zipped))))
			artifact := reportArtifact(row.zipped)
			if row.digest != "" {
				artifact.Digest = row.digest
			}
			var got string
			called := false
			read := row.read(&got)
			err := ReadArtifactEntries(t.Context(), clock.Real(), fake.newTestClient(), "acme", "widgets", artifact, row.limits[0],
				ArtifactEntry{Name: "report.jsonl", Limit: row.limits[1], Read: func(r io.Reader) error {
					called = true
					return read(r)
				}})
			switch {
			case row.refusal == nil && err != nil:
				t.Fatalf("ReadArtifactEntries = %v, want no error", err)
			case row.refusal != nil && !errors.Is(err, row.refusal):
				t.Fatalf("ReadArtifactEntries = %v, want %v", err, row.refusal)
			case called != row.called:
				t.Fatalf("the reader was called %v, want %v", called, row.called)
			case got != row.want:
				t.Fatalf("the reader read %q, want %q", got, row.want)
			}
		})
	}
}

// TestReadArtifactEntriesReadsEachNamedFileInTheOrderGiven: the read hands each entry its own file
// in the order of the entries, whatever the zip's order; refuses a zip that lacks a named file,
// holds one twice or holds another, before any reader is called (ErrArtifactShape); and reads no
// later file once an entry's reader answers an error of its own.
func TestReadArtifactEntriesReadsEachNamedFileInTheOrderGiven(t *testing.T) {
	t.Parallel()
	errOwn := errors.New("the first reader's own error")
	for _, row := range []struct {
		name     string
		zipped   []byte
		firstErr error
		want     []string
		refusal  error
	}{
		{name: "both files, the zip's order the other way", zipped: zipOf(t, [2]string{"report.jsonl", "R"}, [2]string{"tree", "T"}), want: []string{"tree:T", "report.jsonl:R"}},
		{name: "a zip without the tree", zipped: zipOf(t, [2]string{"report.jsonl", "R"}), refusal: ErrArtifactShape},
		{name: "a zip with a third file", zipped: zipOf(t, [2]string{"tree", "T"}, [2]string{"report.jsonl", "R"}, [2]string{"x", "X"}), refusal: ErrArtifactShape},
		{name: "a zip with the tree twice", zipped: zipOf(t, [2]string{"tree", "T"}, [2]string{"tree", "U"}), refusal: ErrArtifactShape},
		{name: "the first reader's own error", zipped: zipOf(t, [2]string{"tree", "T"}, [2]string{"report.jsonl", "R"}), firstErr: errOwn, want: []string{"tree:T"}, refusal: errOwn},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			fake := newFakeGitHub(t)
			serveDownload(t, fake, redirectTo(artifactStorage(t, storing(row.zipped))))
			var read []string
			entry := func(name string, answer error) ArtifactEntry {
				return ArtifactEntry{Name: name, Limit: 16, Read: func(r io.Reader) error {
					body, err := io.ReadAll(r)
					read = append(read, name+":"+string(body))
					return errors.Join(err, answer)
				}}
			}
			err := ReadArtifactEntries(t.Context(), clock.Real(), fake.newTestClient(), "acme", "widgets", reportArtifact(row.zipped), SpecReportZipLimit,
				entry("tree", row.firstErr), entry("report.jsonl", nil))
			switch {
			case row.refusal == nil && err != nil:
				t.Fatalf("ReadArtifactEntries = %v, want no error", err)
			case row.refusal != nil && !errors.Is(err, row.refusal):
				t.Fatalf("ReadArtifactEntries = %v, want %v", err, row.refusal)
			case !slices.Equal(read, row.want):
				t.Fatalf("the readers read %q, want %q", read, row.want)
			}
		})
	}
}

// TestTheArtifactsListingReadsEachArtifactsCreationTime: an artifact's created_at, which a reader
// of a leg's report compares with the leg's run, is read from the listing, and an artifact whose
// created_at GitHub names as null reads as created at no time.
func TestTheArtifactsListingReadsEachArtifactsCreationTime(t *testing.T) {
	t.Parallel()
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/widgets/actions/runs/{run_id}/artifacts", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, map[string]any{"total_count": 2, "artifacts": []map[string]any{
			{"id": 1, "name": "spec-report--test-arm64--1", "created_at": "2026-12-16T07:36:24Z", "workflow_run": map[string]any{"id": 7}},
			{"id": 2, "name": "spec-report--test-arm64--2", "created_at": nil, "workflow_run": map[string]any{"id": 7}},
		}})
	})
	listed, err := ListWorkflowRunArtifacts(t.Context(), clock.Real(), fake.newTestClient(), "acme", "widgets", 7, "")
	if err != nil || len(listed) != 2 {
		t.Fatalf("ListWorkflowRunArtifacts = %+v, %v; want two artifacts", listed, err)
	}
	if want := time.Date(2026, 12, 16, 7, 36, 24, 0, time.UTC); !listed[0].CreatedAt.Equal(want) || !listed[1].CreatedAt.IsZero() {
		t.Fatalf("created at %v and %v, want %v and no time", listed[0].CreatedAt, listed[1].CreatedAt, want)
	}
}

// TestReadArtifactFileTellsGoneAndRefusedApart: an artifact GitHub lists expired is
// ErrArtifactNotFound before GitHub is asked for it, as GitHub's 404 and 410 to its download are;
// GitHub's 403 is ErrRunRefused; and storage refusing the read is an error of neither kind, which
// names no storage location.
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

// collectWorkflowRuns is ListWorkflowRuns for a test that wants every run at once rather than one
// window at a time, with the full 1,000-result window the GitHub cap allows (reconcile's own
// runsWindow is smaller, and its per-window progress is reconcile_test.go's subject, not this
// file's), its pages waiting between their tries on waits.
func collectWorkflowRuns(ctx context.Context, waits pageClock, client *githubapp.Client, owner, repo, workflowPath string, since, until time.Time) ([]FetchedRun, error) {
	var runs []FetchedRun
	err := ListWorkflowRuns(ctx, waits, client, owner, repo, workflowPath, since, until, githubResultCap, nil, func(_ time.Time, window []FetchedRun) error {
		runs = append(runs, window...)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return runs, nil
}
