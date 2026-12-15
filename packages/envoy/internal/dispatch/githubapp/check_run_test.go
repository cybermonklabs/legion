package githubapp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/githubtest"
)

// checkRunCommit is the commit the check runs below were made for.
const checkRunCommit = "0123456789abcdef0123456789abcdef01234567"

// CheckRun reads one check run by its id, including the App that created it.
func TestCheckRunReadsTheNameAndCommitOfOneRun(t *testing.T) {
	client, fake := startPollGitHub(t, func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintf(w, `{"id":97,"name":"go-checks (linux, 1.27)","head_sha":%q,"status":"in_progress","app":{"id":15368}}`, checkRunCommit)
	})

	run, err := client.CheckRun(context.Background(), "installation-token", "acme", "web", 97)
	if err != nil {
		t.Fatalf("CheckRun: %v", err)
	}
	if sent := fake.last(t); sent.method != http.MethodGet || sent.path != "/repos/acme/web/check-runs/97" || sent.query != "" {
		t.Fatalf("CheckRun asked for %s %s?%s, want GET /repos/acme/web/check-runs/97", sent.method, sent.path, sent.query)
	}
	if want := (CheckRun{ID: 97, Name: "go-checks (linux, 1.27)", HeadSHA: checkRunCommit, AppID: 15368}); run != want {
		t.Fatalf("CheckRun = %+v, want %+v", run, want)
	}
}

func TestCheckRunWithoutAnAppAnswersZeroAppID(t *testing.T) {
	client, _ := startPollGitHub(t, func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintf(w, `{"id":97,"name":"go-checks","head_sha":%q,"app":null}`, checkRunCommit)
	})
	run, err := client.CheckRun(context.Background(), "installation-token", "acme", "web", 97)
	if err != nil {
		t.Fatal(err)
	}
	if run.AppID != 0 {
		t.Fatalf("AppID = %d, want 0", run.AppID)
	}
}

// GitHub's 404 for a check run is ErrRepositoryUnreadable, as every repository read's is: the
// installation cannot see the run, which says nothing of whose it is.
func TestCheckRunGitHubCannotShowIsUnreadable(t *testing.T) {
	client, _ := startPollGitHub(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprint(w, `{"message":"Not Found"}`)
	})

	if _, err := client.CheckRun(context.Background(), "installation-token", "acme", "web", 97); !errors.Is(err, ErrRepositoryUnreadable) {
		t.Fatalf("CheckRun of a run GitHub answers 404 for: %v, want ErrRepositoryUnreadable", err)
	}
}

// An answer that is not the run asked for, or that names no name or no whole commit, is an
// error and never a run: a result held to a run must be held to that run's own facts.
func TestCheckRunRefusesAnAnswerThatIsNotTheRun(t *testing.T) {
	for name, body := range map[string]string{
		"another id":     fmt.Sprintf(`{"id":98,"name":"go-checks","head_sha":%q}`, checkRunCommit),
		"no name":        fmt.Sprintf(`{"id":97,"name":"","head_sha":%q}`, checkRunCommit),
		"a short commit": `{"id":97,"name":"go-checks","head_sha":"0123456"}`,
		"no commit":      `{"id":97,"name":"go-checks"}`,
		"not JSON":       `<html>`,
	} {
		t.Run(name, func(t *testing.T) {
			client, _ := startPollGitHub(t, func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, body) })
			if run, err := client.CheckRun(context.Background(), "installation-token", "acme", "web", 97); err == nil {
				t.Fatalf("CheckRun of %s = %+v, want an error", body, run)
			}
		})
	}
}

// A client with no App key answers ErrNoAppKey, as every read of this package does.
func TestCheckRunWithNoAppKey(t *testing.T) {
	var client *Client
	if _, err := client.CheckRun(context.Background(), "installation-token", "acme", "web", 97); !errors.Is(err, ErrNoAppKey) {
		t.Fatalf("CheckRun on a nil client: %v, want ErrNoAppKey", err)
	}
}

// CreateCheckRun posts one completed run with its conclusion, its output and its external id, and
// answers the id GitHub gave it; UpdateCheckRunOutput patches the run's output and nothing else.
func TestCheckRunWritesSendTheRunAndItsOutput(t *testing.T) {
	var body map[string]any
	client, fake := startPollGitHub(t, func(w http.ResponseWriter, r *http.Request) {
		body = nil
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode the write: %v", err)
		}
		if r.Method == http.MethodPost {
			w.WriteHeader(http.StatusCreated)
		}
		fmt.Fprint(w, `{"id":4242}`)
	})
	id, err := client.CreateCheckRun(context.Background(), "installation-token", "acme", "web", CheckRunPost{
		Name: "merge-window", HeadSHA: checkRunCommit, Conclusion: "failure", Title: "Held by #7", Summary: "#9 waits for #7.", ExternalID: checkRunCommit,
	})
	if err != nil || id != 4242 {
		t.Fatalf("CreateCheckRun = %d, %v; want 4242", id, err)
	}
	if sent := fake.last(t); sent.method != http.MethodPost || sent.path != "/repos/acme/web/check-runs" {
		t.Fatalf("CreateCheckRun sent %s %s, want POST /repos/acme/web/check-runs", sent.method, sent.path)
	}
	completed, _ := body["completed_at"].(string)
	delete(body, "completed_at")
	want := map[string]any{"name": "merge-window", "head_sha": checkRunCommit, "status": "completed", "conclusion": "failure", "external_id": checkRunCommit,
		"output": map[string]any{"title": "Held by #7", "summary": "#9 waits for #7."}}
	if !reflect.DeepEqual(body, want) || completed == "" {
		t.Fatalf("CreateCheckRun posted %v at %q, want %v and a completed_at", body, completed, want)
	}
	if err := client.UpdateCheckRunOutput(context.Background(), "installation-token", "acme", "web", 4242, "Held by #8", "#9 waits for #8."); err != nil {
		t.Fatalf("UpdateCheckRunOutput: %v", err)
	}
	if sent := fake.last(t); sent.method != http.MethodPatch || sent.path != "/repos/acme/web/check-runs/4242" {
		t.Fatalf("UpdateCheckRunOutput sent %s %s, want PATCH /repos/acme/web/check-runs/4242", sent.method, sent.path)
	}
	if want := map[string]any{"output": map[string]any{"title": "Held by #8", "summary": "#9 waits for #8."}}; !reflect.DeepEqual(body, want) {
		t.Fatalf("UpdateCheckRunOutput patched %v, want %v", body, want)
	}
}

// A write GitHub refuses, and a create it answers with no run id, is an error naming what GitHub
// answered, never a run.
func TestCheckRunWritesRefused(t *testing.T) {
	for name, answer := range map[string]struct {
		status int
		body   string
		names  string
	}{
		"a refusal":            {http.StatusForbidden, `{"message":"Resource not accessible by integration"}`, "status 403"},
		"an answer with no id": {http.StatusCreated, `{}`, "no run id"},
	} {
		t.Run(name, func(t *testing.T) {
			client, _ := startPollGitHub(t, func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(answer.status)
				fmt.Fprint(w, answer.body)
			})
			id, err := client.CreateCheckRun(context.Background(), "installation-token", "acme", "web", CheckRunPost{Name: "merge-window", HeadSHA: checkRunCommit, Conclusion: "success"})
			if err == nil || !strings.Contains(err.Error(), answer.names) {
				t.Fatalf("CreateCheckRun = %d, %v; want an error naming %q", id, err, answer.names)
			}
		})
	}
	client, _ := startPollGitHub(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprint(w, `{"message":"Not Found"}`)
	})
	if err := client.UpdateCheckRunOutput(context.Background(), "installation-token", "acme", "web", 4242, "t", "s"); err == nil || !strings.Contains(err.Error(), "status 404") {
		t.Fatalf("UpdateCheckRunOutput of a run GitHub cannot find: %v, want an error naming status 404", err)
	}
}

func TestCreateCheckRunPostsCompletedWhenNoStatusIsGiven(t *testing.T) {
	TestCheckRunWritesSendTheRunAndItsOutput(t)
}

func TestCreateCheckRunPostsInProgressWithNoConclusion(t *testing.T) {
	var body map[string]any
	client, _ := startPollGitHub(t, func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		w.WriteHeader(http.StatusCreated)
		_, _ = fmt.Fprint(w, `{"id":501}`)
	})
	id, err := client.CreateCheckRun(t.Context(), "token", "acme", "web", CheckRunPost{
		Name: "merge-bot", HeadSHA: checkRunCommit, Status: "in_progress", Conclusion: "failure", ExternalID: "intent",
	})
	if err != nil || id != 501 {
		t.Fatalf("create = %d, %v", id, err)
	}
	if body["status"] != "in_progress" {
		t.Fatalf("status = %v, want in_progress", body["status"])
	}
	for _, key := range []string{"conclusion", "completed_at"} {
		if _, present := body[key]; present {
			t.Fatalf("in_progress posted %s: %v", key, body)
		}
	}
}

func TestCompleteCheckRunPatchesStatusConclusionAndOutput(t *testing.T) {
	var body map[string]any
	client, fake := startPollGitHub(t, func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		_, _ = fmt.Fprint(w, `{"id":501}`)
	})
	if err := client.CompleteCheckRun(t.Context(), "token", "acme", "web", 501, "failure", "CI failed", "see the run"); err != nil {
		t.Fatal(err)
	}
	sent := fake.last(t)
	if sent.method != http.MethodPatch || sent.path != "/repos/acme/web/check-runs/501" ||
		body["status"] != "completed" || body["conclusion"] != "failure" || body["completed_at"] == nil ||
		!reflect.DeepEqual(body["output"], map[string]any{"title": "CI failed", "summary": "see the run"}) {
		t.Fatalf("patch %v: %v", sent, body)
	}
}

func TestCheckRunsAtReadsEachRunsExternalID(t *testing.T) {
	client, _ := startPollGitHub(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/acme/web/commits/"+checkRunCommit+"/check-runs" || r.URL.Query().Get("check_name") != "merge-bot" {
			t.Errorf("read %s", r.URL)
		}
		_, _ = fmt.Fprintf(w, `{"total_count":2,"check_runs":[{"id":501,"name":"merge-bot","head_sha":%q,"external_id":"one"},{"id":502,"name":"merge-bot","head_sha":%q,"external_id":"two"}]}`, checkRunCommit, checkRunCommit)
	})
	runs, err := client.CheckRunsAt(t.Context(), "token", "acme", "web", checkRunCommit, "merge-bot")
	if err != nil || len(runs) != 2 || runs[0].ExternalID != "one" || runs[1].ExternalID != "two" {
		t.Fatalf("runs = %+v, %v", runs, err)
	}
}

func TestDispatchWorkflowSendsTheIntentAndMigrationBase(t *testing.T) {
	var body map[string]any
	client, fake := startPollGitHub(t, func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		w.WriteHeader(http.StatusNoContent)
	})
	if err := client.DispatchWorkflow(t.Context(), "actions-token", "acme", "web", "refs/heads/gh-readonly-queue/main/pr-7-parent", "base", "intent-id"); err != nil {
		t.Fatal(err)
	}
	if sent := fake.last(t); sent.method != http.MethodPost || sent.path != "/repos/acme/web/actions/workflows/ci.yaml/dispatches" {
		t.Fatalf("dispatch %+v", sent)
	}
	want := map[string]any{"ref": "refs/heads/gh-readonly-queue/main/pr-7-parent", "inputs": map[string]any{"migration-base": "base", "merge-bot-intent": "intent-id"}}
	if !reflect.DeepEqual(body, want) {
		t.Fatalf("dispatch body=%v, want %v", body, want)
	}
}
func TestDispatchStagingWorkflowReturnsStartedRun(t *testing.T) {
	var body map[string]any
	client, _ := startPollGitHub(t, func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprint(w, `{"workflow_run_id":123,"run_url":"https://example.test/run/123"}`)
	})
	run, err := client.DispatchStagingWorkflow(t.Context(), "actions-token", "acme", "web", "automation/merge-bot/unique/1", "base", "019404f0-0000-7000-8000-000000000001")
	if err != nil || run != 123 {
		t.Fatalf("started run = %d, %v", run, err)
	}
	want := map[string]any{"ref": "automation/merge-bot/unique/1", "inputs": map[string]any{"migration-base": "base", "merge-bot-staging": "true", "merge-bot-intent": "019404f0-0000-7000-8000-000000000001"}, "return_run_details": true}
	if !reflect.DeepEqual(body, want) {
		t.Fatalf("dispatch body=%v, want %v", body, want)
	}
}
func TestDispatchStagingWorkflowRefusesUnidentifiedRun(t *testing.T) {
	for _, body := range []string{`{}`, `{"workflow_run_id":0}`, `invalid`} {
		t.Run(body, func(t *testing.T) {
			client, _ := startPollGitHub(t, func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusOK)
				_, _ = fmt.Fprint(w, body)
			})
			run, err := client.DispatchStagingWorkflow(t.Context(), "token", "acme", "web", "ref", "base", "019404f0-0000-7000-8000-000000000001")
			if err == nil || run != 0 {
				t.Fatalf("run=%d err=%v, want refusal", run, err)
			}
		})
	}
}

func TestCheckRunsAtReadsLargeCheckOutputs(t *testing.T) {
	client, _ := startPollGitHub(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprint(w, `{"total_count":9,"check_runs":[`)
		for i := range 9 {
			if i != 0 {
				_, _ = fmt.Fprint(w, ",")
			}
			_, _ = fmt.Fprintf(w, `{"id":%d,"name":"merge-bot","head_sha":%q,"external_id":"intent","output":{"summary":%q,"text":%q}}`, i+1, checkRunCommit, strings.Repeat("s", 65535), strings.Repeat("t", 65535))
		}
		_, _ = fmt.Fprint(w, `]}`)
	})
	runs, err := client.CheckRunsAt(t.Context(), "token", "acme", "web", checkRunCommit, "merge-bot")
	if err != nil || len(runs) != 9 {
		t.Fatalf("runs=%d err=%v, want all 9 runs", len(runs), err)
	}
}

func TestCancelWorkflowRunUsesAnEmptyBodyAndAcceptsAnEndedRun(t *testing.T) {
	for _, status := range []int{http.StatusAccepted, http.StatusConflict, http.StatusBadGateway} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			client, fake := startPollGitHub(t, func(w http.ResponseWriter, r *http.Request) {
				if r.ContentLength != 0 {
					t.Errorf("cancel body length=%d, want no body", r.ContentLength)
				}
				w.WriteHeader(status)
			})
			err := client.CancelWorkflowRun(t.Context(), "token", "acme", "web", 700)
			if (err != nil) != (status == http.StatusBadGateway) {
				t.Fatalf("cancel err=%v status=%d", err, status)
			}
			if sent := fake.last(t); sent.method != http.MethodPost || sent.path != "/repos/acme/web/actions/runs/700/cancel" {
				t.Fatalf("cancel %+v", sent)
			}
		})
	}
}

func TestCheckRunsAtReadsStatusAndConclusionOnEveryPage(t *testing.T) {
	client, _ := startPollGitHub(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Query().Get("page") {
		case "1":
			githubtest.LinkNextPage(w, r, 2)
			_, _ = fmt.Fprintf(w, `{"total_count":2,"check_runs":[{"id":501,"name":"merge-bot","head_sha":%q,"status":"in_progress","external_id":"intent"}]}`, checkRunCommit)
		case "2":
			_, _ = fmt.Fprintf(w, `{"total_count":2,"check_runs":[{"id":502,"name":"merge-bot","head_sha":%q,"status":"completed","conclusion":"success","external_id":"intent"}]}`, checkRunCommit)
		default:
			t.Errorf("unexpected page %s", r.URL)
			w.WriteHeader(400)
		}
	})
	runs, err := client.CheckRunsAt(t.Context(), "token", "acme", "web", checkRunCommit, "merge-bot")
	if err != nil || len(runs) != 2 || runs[0].Status != "in_progress" || runs[1].Status != "completed" || runs[1].Conclusion != "success" {
		t.Fatalf("runs=%+v err=%v", runs, err)
	}
}
