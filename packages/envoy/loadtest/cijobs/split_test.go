package cijobs

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/githubtest"
)

// pageOf answers one page as GitHub's REST API does: page and per_page select the items
// (page-1)*per_page up to page*per_page, whatever the size.
func pageOf(call string, items []any) []any {
	u, _ := url.Parse("/" + call)
	page, _ := strconv.Atoi(u.Query().Get("page"))
	size, _ := strconv.Atoi(u.Query().Get("per_page"))
	page, size = max(page, 1), max(size, 1)
	return items[min((page-1)*size, len(items)):min(page*size, len(items))]
}

// pageKey names a read's page and size, such as "page=3&per_page=50".
func pageKey(call string) string {
	u, _ := url.Parse("/" + call)
	return "page=" + u.Query().Get("page") + "&per_page=" + u.Query().Get("per_page")
}

// pageSequence is the order of the distinct pages read of calls containing contains.
func pageSequence(calls []string, contains string) []string {
	var out []string
	for _, c := range calls {
		if !strings.Contains(c, contains) {
			continue
		}
		if k := pageKey(c); len(out) == 0 || out[len(out)-1] != k {
			out = append(out, k)
		}
	}
	return out
}

func (r *engineRig) jobRecords(n int, first int64) []any {
	at := r.options.WindowEnd.Add(-12 * time.Hour)
	jobs := make([]any, n)
	for i := range jobs {
		jobs[i] = map[string]any{"id": first + int64(i), "run_attempt": 1, "created_at": at, "started_at": at, "completed_at": at.Add(time.Minute), "conclusion": "success"}
	}
	return jobs
}

func (r *engineRig) paginationReply(call string) Answer {
	u, _ := url.Parse(call)
	if sha := u.Query().Get("sha"); sha != "" && strings.Contains(call, "/commits?") {
		return answerJSON([]any{map[string]any{"sha": sha}})
	}
	return r.defaultReply(call)
}

// evidence replays the collection's own raw parts the way the summary and verifier do.
func (r *engineRig) evidence(s State) *installationEvidence {
	r.t.Helper()
	if s.OpenPart != nil || len(s.Parts) == 0 {
		r.t.Fatalf("the finished collection left no closed part: open %+v parts %+v", s.OpenPart, s.Parts)
	}
	ev := replayParts(r.dir, s, ReadingWindow{From: s.WindowStart, To: s.WindowEnd}, s.DiscoveryStart, false, map[string]bool{})
	if len(ev.problems) != 0 || !ev.done {
		r.t.Fatalf("replay problems %v done=%v", ev.problems, ev.done)
	}
	if !sameJSON(s.Repositories, ev.derived.Repositories) || !sameJSON(s.Pending, ev.derived.Pending) {
		r.t.Fatalf("replay did not reconstruct the saved repository proofs and cursor")
	}
	seen := map[int64]bool{}
	for _, part := range s.Parts {
		if err := walkRawPart(filepath.Join(r.dir, part.Name), func(a Answer) error {
			if a.Status != 200 || a.Purpose != "jobs" && a.Purpose != "attempt-jobs" {
				return nil
			}
			var body struct {
				Jobs []struct {
					ID int64 `json:"id"`
				} `json:"jobs"`
			}
			if err := json.Unmarshal(a.Body, &body); err != nil {
				return err
			}
			for _, job := range body.Jobs {
				if seen[job.ID] {
					return fmt.Errorf("job %d was read twice in successful pages", job.ID)
				}
				seen[job.ID] = true
			}
			return nil
		}); err != nil {
			r.t.Fatal(err)
		}
	}
	return ev
}

func (r *engineRig) charged() int {
	r.t.Helper()
	var c requestCharges
	raw, err := os.ReadFile(filepath.Join(r.dir, "ci-request-charges-"+r.options.Installation+".json"))
	if err == nil {
		err = json.Unmarshal(raw, &c)
	}
	if err != nil {
		r.t.Fatal(err)
	}
	return c.Pace.OwnCalls
}

func TestAPageGitHubKeepsFailingIsReadAtHalfTheSize(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		list    string
		items   int
		failing []string
		want    []string
	}{
		{"jobs page 2 at 100", "jobs", 250, []string{"page=2&per_page=100"}, []string{"page=1&per_page=100", "page=2&per_page=100", "page=3&per_page=50", "page=4&per_page=50", "page=3&per_page=100"}},
		{"jobs page 2 at 100 and its first half at 50", "jobs", 250, []string{"page=2&per_page=100", "page=3&per_page=50"}, []string{"page=1&per_page=100", "page=2&per_page=100", "page=3&per_page=50", "page=11&per_page=10", "page=12&per_page=10", "page=13&per_page=10", "page=14&per_page=10", "page=15&per_page=10", "page=4&per_page=50", "page=3&per_page=100"}},
		{"jobs list that ends inside the split page", "jobs", 162, []string{"page=2&per_page=100"}, []string{"page=1&per_page=100", "page=2&per_page=100", "page=3&per_page=50", "page=4&per_page=50"}},
		{"discovery page 2", "runs", 150, []string{"page=2&per_page=100"}, []string{"page=1&per_page=100", "page=2&per_page=100", "page=3&per_page=50", "page=4&per_page=50"}},
		{"discovery page 1 carries total_count at 50", "runs", 150, []string{"page=1&per_page=100"}, []string{"page=1&per_page=100", "page=1&per_page=50", "page=2&per_page=50", "page=2&per_page=100"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newEngineRig(t)
			if len(row.failing) > 1 {
				r.options.MaxCalls = 1
			}
			jobs := r.jobRecords(row.items, 1000)
			runs := make([]any, row.items)
			for i := range runs {
				runs[i] = r.run(int64(i+1), 1, r.options.WindowEnd.AddDate(0, 0, -20))
			}
			list := "/actions/runs/1/jobs?"
			if row.list == "runs" {
				list = "/actions/runs?"
			}
			r.reply = func(call string) Answer {
				if strings.Contains(call, list) {
					for _, f := range row.failing {
						if pageKey(call) == f {
							return capturedAnswer(t, "server-error.http")
						}
					}
				}
				switch {
				case row.list == "jobs" && strings.Contains(call, "/actions/runs?"):
					return answerJSON(map[string]any{"total_count": 1, "workflow_runs": []any{r.run(1, 1, r.options.WindowEnd.Add(-time.Hour))}})
				case row.list == "jobs" && strings.Contains(call, list):
					return answerJSON(map[string]any{"total_count": len(jobs), "jobs": pageOf(call, jobs)})
				case row.list == "runs" && strings.Contains(call, list):
					total := 0
					if strings.HasPrefix(pageKey(call), "page=1&") {
						total = len(runs)
					}
					return answerJSON(map[string]any{"total_count": total, "workflow_runs": pageOf(call, runs)})
				}
				return r.paginationReply(call)
			}
			s := r.finish()
			if got := pageSequence(r.calls, list); strings.Join(got, " ") != strings.Join(row.want, " ") {
				t.Fatalf("pages read %v, want %v", got, row.want)
			}
			for _, f := range row.failing {
				n := 0
				for _, c := range r.calls {
					if strings.Contains(c, list) && pageKey(c) == f {
						n++
					}
				}
				if n != 2*5 {
					t.Fatalf("%s was read %d times, want two failure cycles of five", f, n)
				}
			}
			repo := s.Repositories[0]
			if len(repo.Failures) != 0 || s.Pace.OwnCalls != len(r.calls) || r.charged() != len(r.calls) {
				t.Fatalf("failures %+v own calls %d charged %d calls %d", repo.Failures, s.Pace.OwnCalls, r.charged(), len(r.calls))
			}
			ev := r.evidence(s)
			if row.list == "jobs" {
				if repo.SettledRuns != 1 || len(repo.Runs) != 0 {
					t.Fatalf("the run did not settle: settled %d runs %+v", repo.SettledRuns, repo.Runs)
				}
				if got := ev.repos[0].records[countKey{"workflow_job.queued", jobRecords}]; got != row.items || len(ev.repos[0].runCauses) != 0 {
					t.Fatalf("replay counted %d jobs, want each of %d once; causes %+v", got, row.items, ev.repos[0].runCauses)
				}
				return
			}
			if len(repo.Ranges) != 1 {
				t.Fatalf("ranges %+v", repo.Ranges)
			}
			p := repo.Ranges[0]
			if !p.Proven || p.Rows != row.items || p.Total != row.items || len(p.Pages) != len(row.want)-len(row.failing) {
				t.Fatalf("range proof %+v", p)
			}
		})
	}
}

func TestARequestThatFailsAtEverySizeIsAFailedRead(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		answer func(t *testing.T) Answer
		status int
	}{
		{"server error", func(t *testing.T) Answer { return capturedAnswer(t, "server-error.http") }, 502},
		{"transport timeout", func(*testing.T) Answer {
			return Answer{Error: `Get "https://api.github.com/": context deadline exceeded (Client.Timeout exceeded while awaiting headers)`, ErrorKind: FailureTransport}
		}, 0},
		{"transport EOF", func(*testing.T) Answer {
			return Answer{Error: "EOF", ErrorKind: FailureTransport}
		}, 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newEngineRig(t)
			jobs := r.jobRecords(2, 2000)
			earlierJobs := r.jobRecords(150, 1000)
			r.reply = func(call string) Answer {
				switch {
				case strings.Contains(call, "/actions/runs?"):
					in := r.options.WindowEnd.Add(-time.Hour)
					return answerJSON(map[string]any{"total_count": 2, "workflow_runs": []any{r.run(1, 1, in), r.run(2, 1, in)}})
				case strings.Contains(call, "/actions/runs/1/jobs?"):
					if pageKey(call) == "page=1&per_page=100" {
						return answerJSON(map[string]any{"total_count": len(earlierJobs), "jobs": pageOf(call, earlierJobs)})
					}
					return row.answer(t)
				case strings.Contains(call, "/actions/runs/2/jobs?"):
					return answerJSON(map[string]any{"total_count": len(jobs), "jobs": pageOf(call, jobs)})
				}
				return r.paginationReply(call)
			}
			s := r.finish()
			want := []string{"page=1&per_page=100", "page=2&per_page=100", "page=3&per_page=50", "page=11&per_page=10"}
			if got := pageSequence(r.calls, "/actions/runs/1/jobs?"); strings.Join(got, " ") != strings.Join(want, " ") || countCalls(r.calls, "/actions/runs/1/jobs?") != 1+3*2*5 {
				t.Fatalf("run 1 pages %v in %d reads, want %v in two cycles each", got, countCalls(r.calls, "/actions/runs/1/jobs?"), want)
			}
			runRead, lastFailed, firstOther := 0, -1, -1
			for i, c := range r.calls {
				switch {
				case c == "repos/owner-a/repo-0001/actions/runs/1":
					runRead++
				case strings.Contains(c, "/actions/runs/1/jobs?"):
					lastFailed = i
				case strings.Contains(c, "/actions/runs/2/jobs?") && firstOther < 0:
					firstOther = i
				}
			}
			if runRead != 1 || firstOther < lastFailed {
				t.Fatalf("run read %d times; run 2 read at %d, run 1 last failed at %d", runRead, firstOther, lastFailed)
			}
			repo := s.Repositories[0]
			if !s.Done || len(repo.Runs) != 1 || repo.Runs[0].ID != 1 || !repo.Runs[0].Omitted || repo.Runs[0].Cause != "failed reads" || repo.SettledRuns != 1 {
				t.Fatalf("done=%v runs %+v settled %d", s.Done, repo.Runs, repo.SettledRuns)
			}
			if len(repo.Failures) != 1 || repo.Failures[0].Purpose != "jobs" || repo.Failures[0].RunID != 1 || repo.Failures[0].Status != row.status || !strings.Contains(repo.Failures[0].Cause, "10 per page") {
				t.Fatalf("failed read %+v", repo.Failures)
			}
			if s.Pace.OwnCalls != len(r.calls) || r.charged() != len(r.calls) {
				t.Fatalf("own calls %d charged %d, want every one of %d reads", s.Pace.OwnCalls, r.charged(), len(r.calls))
			}
			ev := r.evidence(s)
			causes := ev.repos[0].runCauses
			if got := ev.repos[0].records[countKey{"workflow_job.queued", jobRecords}]; got != 2 || len(causes) != 1 || causes[0].Code != "run-failed-read" || causes[0].Run != 1 {
				t.Fatalf("replay counted %d jobs; causes %+v", got, causes)
			}
		})
	}
}

func TestOnlyAFailedReadCountsTowardASplit(t *testing.T) {
	t.Parallel()
	t.Run("proxy 503", func(t *testing.T) {
		t.Parallel()
		r := newEngineRig(t)
		response := capturedAnswer(t, "broker-grant-read-failed.http")
		proxy := githubtest.Serve(t, githubtest.Spec{Handle: func(w http.ResponseWriter, req *http.Request) {
			if req.Method != http.MethodConnect {
				githubtest.Unexpected(t, w, req)
				return
			}
			for key, values := range response.Header {
				for _, value := range values {
					w.Header().Add(key, value)
				}
			}
			w.Header().Set("Content-Length", fmt.Sprint(len(response.Body)))
			w.WriteHeader(response.Status)
			_, _ = w.Write(response.Body)
		}})
		tr, err := newHTTPTransport(func(string) string { return "placeholder-not-saved" }, func(string) error { return nil })
		if err != nil {
			t.Fatal(err)
		}
		base := tr.Client.Transport.(*http.Transport)
		u, _ := url.Parse(proxy.URL)
		base.Proxy = http.ProxyURL(u)
		defer base.CloseIdleConnections()
		r.engine.Transport = tr
		for range 3 {
			b := r.batch()
			r.now = b.NextAt
		}
		s := r.state()
		head, _ := json.Marshal(s.Pending)
		if s.Pace.OwnCalls != 15 || len(s.Pending) != 1 || s.Pending[0].Purpose != "environments" || s.Pending[0].Page != 1 || strings.Contains(string(head), "per_page") || len(s.Repositories[0].Failures) != 0 {
			t.Fatalf("proxy refusals moved the read: calls %d pending %s failures %+v", s.Pace.OwnCalls, head, s.Repositories[0].Failures)
		}
		a, _ := tr.Get(t.Context(), "repos/owner-a/repo-0001/environments?page=1&per_page=100")
		if saved, _ := json.Marshal(a); !strings.Contains(string(saved), `"proxy":true`) {
			t.Fatalf("the saved answer does not mark the broker's own refusal: %s", saved)
		}
	})
	for _, row := range []struct {
		name  string
		other func() Answer
		want  []string
	}{
		{"a rate limit between failures restarts the count", func() Answer {
			a, _ := ParseHTTP([]byte("HTTP/1.1 403 Forbidden\r\nContent-Type: application/json\r\nRetry-After: 60\r\n\r\n{\"message\":\"API rate limit exceeded\"}"))
			return a
		}, []string{"page=1&per_page=100"}},
		{"a canceled read neither counts nor restarts the count", func() Answer {
			return Answer{Error: context.Canceled.Error(), ErrorKind: FailureCanceled}
		}, []string{"page=1&per_page=100", "page=1&per_page=50"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newEngineRig(t)
			reads := 0
			r.reply = func(call string) Answer {
				if !strings.Contains(call, "/environments?") {
					return r.defaultReply(call)
				}
				reads++
				switch {
				case reads == 6:
					return row.other()
				case reads <= 11 && pageKey(call) == "page=1&per_page=100":
					return capturedAnswer(t, "server-error.http")
				}
				return capturedAnswer(t, "environments-branch-policy.json")
			}
			s := r.finish()
			if got := pageSequence(r.calls, "/environments?"); strings.Join(got, " ") != strings.Join(row.want, " ") || len(s.Repositories[0].Failures) != 0 {
				t.Fatalf("pages %v want %v; failures %+v", got, row.want, s.Repositories[0].Failures)
			}
		})
	}
}

func TestCollectionsFromBeforePageSplittingResume(t *testing.T) {
	t.Parallel()
	for _, strip := range []bool{false, true} {
		name := "saved failure count"
		if strip {
			name = "state without page fields"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newEngineRig(t)
			jobs := r.jobRecords(162, 1000)
			r.reply = func(call string) Answer {
				switch {
				case strings.Contains(call, "/actions/runs?"):
					return answerJSON(map[string]any{"total_count": 1, "workflow_runs": []any{r.run(1, 1, r.options.WindowEnd.Add(-time.Hour))}})
				case strings.Contains(call, "/jobs?") && pageKey(call) == "page=2&per_page=100":
					return capturedAnswer(t, "server-error.http")
				case strings.Contains(call, "/jobs?"):
					return answerJSON(map[string]any{"total_count": len(jobs), "jobs": pageOf(call, jobs)})
				}
				return r.paginationReply(call)
			}
			r.options.MaxCalls = 6
			if b := r.batch(); b.Exit != 10 || countCalls(r.calls, "page=2&per_page=100") != 3 {
				t.Fatalf("first batch %+v calls %v", b, r.calls)
			}
			path := filepath.Join(r.dir, StateName(r.options.Installation))
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			var old map[string]any
			if err = json.Unmarshal(raw, &old); err != nil {
				t.Fatal(err)
			}
			if strip {
				for _, p := range old["pending"].([]any) {
					delete(p.(map[string]any), "per_page")
					delete(p.(map[string]any), "transient_failures")
				}
			}
			writeTestJSON(t, path, old)
			r.options.MaxCalls = 0
			for i := 0; i < 40 && !r.state().Done; i++ {
				if b := r.batch(); b.NextAt.After(r.now) {
					r.now = b.NextAt
				}
			}
			s := r.state()
			want := 10
			if strip {
				want = 13
			}
			if !s.Done || countCalls(r.calls, "page=2&per_page=100") != want || countCalls(r.calls, "page=3&per_page=50") != 1 || countCalls(r.calls, "page=4&per_page=50") != 1 {
				t.Fatalf("done=%v page 2 read %d times, want %d; calls %v", s.Done, countCalls(r.calls, "page=2&per_page=100"), want, r.calls[len(r.calls)-min(len(r.calls), 4):])
			}
			if got := r.evidence(s).repos[0].records[countKey{"workflow_job.queued", jobRecords}]; got != len(jobs) {
				t.Fatalf("replay counted %d jobs, want %d", got, len(jobs))
			}
		})
	}
	t.Run("answers saved without a failure count", func(t *testing.T) {
		t.Parallel()
		now := time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC)
		s := State{Version: 1, Installation: "0000000001", Phase: "A", WindowStart: now.AddDate(0, 0, -7), WindowEnd: now, Repositories: []RepoState{{Repository: Repository{Name: "owner-a/repo-0001"}, Stage: "jobs", Runs: []RunState{{ID: 1, Attempt: 1, Attempts: []AttemptState{{Number: 1}}}}}}, Pending: []Request{{Purpose: "jobs", RunID: 1, Page: 2}}}
		call := requestCall("owner-a/repo-0001", s.Pending[0], s.WindowStart, s.WindowEnd)
		for seq := uint64(1); seq <= 12; seq++ {
			a := capturedAnswer(t, "server-error.http")
			a.Seq, a.Installation, a.Purpose, a.RunID, a.Page, a.Call, a.At = seq, s.Installation, "jobs", 1, 2, call, now.Add(time.Duration(seq)*time.Minute)
			if step, err := s.replayAnswer(a); err != nil || step.Accepted {
				t.Fatalf("answer %d: %+v %v", seq, step, err)
			}
		}
		r := &engineRig{t: t, options: Options{WindowEnd: now}}
		a := answerJSON(map[string]any{"total_count": 162, "jobs": r.jobRecords(62, 1100)})
		a.Seq, a.Installation, a.Purpose, a.RunID, a.Page, a.Call, a.At = 13, s.Installation, "jobs", 1, 2, call, now.Add(time.Hour)
		if step, err := s.replayAnswer(a); err != nil || !step.Accepted || !s.Repositories[0].Runs[0].JobsDone || s.Repositories[0].Runs[0].Attempts[0].Jobs != 62 {
			t.Fatalf("the old answer did not continue the cursor: %+v %v %+v", step, err, s.Repositories[0].Runs)
		}
	})
}
