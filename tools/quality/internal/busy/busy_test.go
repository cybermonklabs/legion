package busy

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type fakeJob struct {
	Name       string `json:"name"`
	RunnerName string `json:"runner_name"`
	CreatedAt  string `json:"created_at"`
	StartedAt  string `json:"started_at"`
}

// fakeAPI answers the jobs route of run 77, attempt 2, with pages of jobs, and records each path
// it was asked.
func fakeAPI(t *testing.T, pages [][]fakeJob, asked *[]string) *httptest.Server {
	t.Helper()
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*asked = append(*asked, r.URL.RequestURI())
		if r.URL.Path != "/repos/acme/repo/actions/runs/77/attempts/2/jobs" {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("Authorization") != "Bearer secret" {
			http.Error(w, "no token", http.StatusUnauthorized)
			return
		}
		page := 1
		if value := r.URL.Query().Get("page"); value != "" {
			if _, err := fmt.Sscan(value, &page); err != nil {
				t.Errorf("read page %q: %v", value, err)
				http.Error(w, "invalid page", http.StatusBadRequest)
				return
			}
		}
		if page < len(pages) {
			w.Header().Set("Link", fmt.Sprintf(`<%s%s?per_page=100&page=%d>; rel="next"`, srv.URL, r.URL.Path, page+1))
		}
		if err := json.NewEncoder(w).Encode(map[string]any{"jobs": pages[page-1]}); err != nil {
			t.Errorf("write jobs response: %v", err)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func query(srv *httptest.Server, runner string) Query {
	return Query{API: srv.URL, Token: "secret", Repo: "acme/repo", RunID: "77", Attempt: "2", Runner: runner}
}

func TestBusyReadsThisRunnersJobWait(t *testing.T) {
	var asked []string
	srv := fakeAPI(t, [][]fakeJob{
		{{Name: "changes", RunnerName: "GitHub Actions 1", CreatedAt: "2026-11-29T10:00:00Z", StartedAt: "2026-11-29T10:00:05Z"}},
		{{Name: "lint / lint", RunnerName: "GitHub Actions 9", CreatedAt: "2026-11-29T10:01:00Z", StartedAt: "2026-11-29T10:08:12Z"}},
	}, &asked)
	job, err := Read(context.Background(), srv.Client(), query(srv, "GitHub Actions 9"))
	if err != nil {
		t.Fatal(err)
	}
	if job.Wait() != 7*time.Minute+12*time.Second {
		t.Fatalf("Wait = %v, want 7m12s", job.Wait())
	}
	if want := time.Date(2026, 11, 29, 10, 8, 12, 0, time.UTC); !job.Started.Equal(want) {
		t.Fatalf("Started = %v, want %v", job.Started, want)
	}
	if len(asked) != 2 || !strings.Contains(asked[0], "per_page=100") {
		t.Fatalf("asked %v, want two pages of per_page=100", asked)
	}
}

func TestBusyReadOfARefusedCallIsAnError(t *testing.T) {
	var asked []string
	srv := fakeAPI(t, [][]fakeJob{{}}, &asked)
	q := query(srv, "GitHub Actions 9")
	q.Token = "wrong"
	_, err := Read(context.Background(), srv.Client(), q)
	if err == nil || !strings.Contains(err.Error(), "401") {
		t.Fatalf("err = %v, want one naming the status 401", err)
	}
}

func TestBusyReadWithNoJobOfThisRunnerIsAnError(t *testing.T) {
	var asked []string
	srv := fakeAPI(t, [][]fakeJob{{{Name: "changes", RunnerName: "GitHub Actions 1", CreatedAt: "2026-11-29T10:00:00Z", StartedAt: "2026-11-29T10:00:05Z"}}}, &asked)
	_, err := Read(context.Background(), srv.Client(), query(srv, "GitHub Actions 9"))
	if err == nil || !strings.Contains(err.Error(), "GitHub Actions 9") {
		t.Fatalf("err = %v, want one naming the runner", err)
	}
}

func TestFromEnvNeedsEveryValue(t *testing.T) {
	env := map[string]string{
		"GITHUB_API_URL": "https://api.example", "GH_TOKEN": "t", "GITHUB_REPOSITORY": "acme/repo",
		"GITHUB_RUN_ID": "77", "GITHUB_RUN_ATTEMPT": "2", "RUNNER_NAME": "GitHub Actions 9",
	}
	q, ok := FromEnv(func(k string) string { return env[k] })
	if !ok || q != (Query{API: "https://api.example", Token: "t", Repo: "acme/repo", RunID: "77", Attempt: "2", Runner: "GitHub Actions 9"}) {
		t.Fatalf("FromEnv = %+v, %v", q, ok)
	}
	delete(env, "RUNNER_NAME")
	if _, ok := FromEnv(func(k string) string { return env[k] }); ok {
		t.Fatal("FromEnv without RUNNER_NAME says it can read the wait")
	}
	env["RUNNER_NAME"] = "r"
	delete(env, "GITHUB_API_URL")
	if q, ok := FromEnv(func(k string) string { return env[k] }); !ok || q.API != "https://api.github.com" {
		t.Fatalf("FromEnv without GITHUB_API_URL = %+v, %v; want api.github.com", q, ok)
	}
}
