package cijobs

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"
)

type transportFunc func(context.Context, string) (Answer, error)

func (f transportFunc) Get(c context.Context, p string) (Answer, error) { return f(c, p) }

type memoryUploads struct {
	files map[string][]byte
	puts  []string
	fail  string
}

func (u *memoryUploads) Put(_ context.Context, name, path string, _ bool) error {
	if strings.Contains(name, u.fail) && u.fail != "" {
		return errors.New("upload refused")
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	u.files[name] = b
	u.puts = append(u.puts, name)
	return nil
}
func (u *memoryUploads) Get(_ context.Context, name string) ([]byte, error) {
	b, ok := u.files[name]
	if !ok {
		return nil, os.ErrNotExist
	}
	return b, nil
}

type engineRig struct {
	t       *testing.T
	dir     string
	now     time.Time
	engine  Engine
	options Options
	calls   []string
	reply   func(string) Answer
	uploads *memoryUploads
}

func newEngineRig(t *testing.T) *engineRig {
	t.Helper()
	r := &engineRig{t: t, dir: t.TempDir(), now: time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC), uploads: &memoryUploads{files: map[string][]byte{}}}
	r.options = Options{Dir: r.dir, Installation: "0000000001", WindowEnd: r.now, PartBytes: DefaultPartBytes, BatchSeconds: 170}
	p := Population{AppID: "0000000001", Proof: ProvisionalProof, Installations: []Installation{{ID: r.options.Installation, Owner: "owner-a", Listed: true, Repositories: []Repository{{Name: "owner-a/repo-0001"}}}}}
	writeTestJSON(t, filepath.Join(r.dir, "population.json"), p)
	r.engine = Engine{Now: func() time.Time { return r.now }, PodID: "pod-placeholder-a", Uploader: r.uploads, Sleep: func(_ context.Context, d time.Duration) error { r.now = r.now.Add(d); return nil }}
	r.engine.Transport = transportFunc(func(_ context.Context, call string) (Answer, error) {
		r.calls = append(r.calls, call)
		a := r.defaultReply(call)
		if r.reply != nil {
			a = r.reply(call)
		}
		a.Call = call
		a.At = r.now
		if a.Header == nil {
			a.Header = http.Header{}
		}
		a.Header.Set("X-RateLimit-Limit", "15000")
		a.Header.Set("X-RateLimit-Remaining", "12000")
		a.Header.Set("X-RateLimit-Reset", strconv.FormatInt(r.now.Add(time.Hour).Unix(), 10))
		return a, nil
	})
	return r
}
func writeTestJSON(t testing.TB, path string, v any) {
	t.Helper()
	b, e := json.Marshal(v)
	if e != nil {
		t.Fatal(e)
	}
	if e = os.WriteFile(path, b, 0600); e != nil {
		t.Fatal(e)
	}
}
func answerJSON(v any) Answer { b, _ := json.Marshal(v); return Answer{Status: 200, Body: b} }
func (r *engineRig) defaultReply(call string) Answer {
	switch {
	case strings.Contains(call, "/environments?"):
		return capturedAnswer(r.t, "environments-branch-policy.json")
	case strings.Contains(call, "/actions/runs?"):
		return capturedAnswer(r.t, "runs-empty.json")
	case strings.Contains(call, "/jobs?"):
		return answerJSON(map[string]any{"total_count": 0, "jobs": []any{}})
	case strings.Contains(call, "/approvals"):
		return capturedAnswer(r.t, "approvals-empty.json")
	case strings.Contains(call, "/check-runs?"):
		return answerJSON(map[string]any{"total_count": 0, "check_runs": []any{}})
	case strings.Contains(call, "/check-suites?"):
		return answerJSON(map[string]any{"total_count": 0, "check_suites": []any{}})
	case strings.Contains(call, "/attempts/"):
		return capturedAnswer(r.t, "run-attempt-1.json")
	default:
		return answerJSON([]any{})
	}
}
func (r *engineRig) batch() Batch {
	r.t.Helper()
	b, e := r.engine.Collect(r.t.Context(), r.options)
	if e != nil {
		r.t.Fatalf("collect: %v", e)
	}
	return b
}
func (r *engineRig) finish() State {
	r.t.Helper()
	for range 500 {
		b := r.batch()
		if b.Exit == 0 {
			return r.state()
		}
		if b.Exit != 10 {
			r.t.Fatalf("unexpected exit %+v", b)
		}
		if b.NextAt.After(r.now) {
			r.now = b.NextAt
		}
	}
	r.t.Fatal("collection did not settle after 500 batches")
	return State{}
}
func (r *engineRig) state() State {
	r.t.Helper()
	s, e := LoadState(filepath.Join(r.dir, StateName(r.options.Installation)))
	if e != nil {
		r.t.Fatal(e)
	}
	return s
}
func (r *engineRig) run(id int64, attempt int, updated time.Time) map[string]any {
	return map[string]any{"id": id, "run_attempt": attempt, "created_at": r.options.WindowEnd.Add(-24 * time.Hour), "updated_at": updated, "head_sha": fmt.Sprintf("%040d", id)}
}
func (r *engineRig) oneRun(attempt int) {
	r.reply = func(call string) Answer {
		if strings.Contains(call, "/actions/runs?") {
			return answerJSON(map[string]any{"total_count": 1, "workflow_runs": []any{r.run(1, attempt, r.options.WindowEnd.Add(-time.Hour))}})
		}
		return r.defaultReply(call)
	}
}
func countCalls(calls []string, contains string) int {
	n := 0
	for _, c := range calls {
		if strings.Contains(c, contains) {
			n++
		}
	}
	return n
}
func partAnswers(t testing.TB, path string) []Answer {
	t.Helper()
	f, e := os.Open(path)
	if e != nil {
		t.Fatal(e)
	}
	defer f.Close()
	g, e := gzip.NewReader(f)
	if e != nil {
		t.Fatal(e)
	}
	defer g.Close()
	tr := tar.NewReader(g)
	var out []Answer
	for {
		_, e := tr.Next()
		if e == io.EOF {
			break
		}
		if e != nil {
			t.Fatal(e)
		}
		var a Answer
		if e = json.NewDecoder(tr).Decode(&a); e != nil {
			t.Fatal(e)
		}
		out = append(out, a)
	}
	return out
}

func TestThePopulationIsTheRepositoriesOfEveryListedInstallation(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, file, app string
		count           int
	}{{"Cloud Logging remains provisional", "daemon-rate-readings-logging.json", "2283942309", 3}, {"own token error still lists installation", "daemon-rate-reading-own-error.log", "0000000001", 3}, {"refused list supplies no installation", "daemon-rate-reading-refused.log", "0000000001", 0}, {"no installation", "daemon-rate-reading-error.log", "0000000001", 0}} {
		t.Run(row.name, func(t *testing.T) {
			p, e := PopulationFromLogs(fixture(t, row.file), row.app)
			if e != nil {
				t.Fatal(e)
			}
			if len(p.Installations) != row.count || p.Complete || p.Proof != ProvisionalProof {
				t.Fatalf("population count=%d complete=%t proof=%q", len(p.Installations), p.Complete, p.Proof)
			}
		})
	}
	t.Run("fourth line added without a time group", func(t *testing.T) {
		raw := append(bytes.Clone(fixture(t, "daemon-rate-reading-own-error.log")), []byte("{\"msg\":\"github_rate_reading\",\"app_id\":\"0000000001\",\"installation_id\":\"0000000004\",\"owner\":\"owner-d\"}\n")...)
		p, e := PopulationFromLogs(raw, "0000000001")
		if e != nil || len(p.Installations) != 4 || p.Complete {
			t.Fatalf("%+v %v", p, e)
		}
	})
	t.Run("excluded repository listed never read and all pages retained", func(t *testing.T) {
		r := newEngineRig(t)
		if err := os.Remove(filepath.Join(r.dir, "population.json")); err != nil {
			t.Fatal(err)
		}
		base := r.engine.Transport
		r.engine.Transport = transportFunc(func(_ context.Context, c string) (Answer, error) {
			r.calls = append(r.calls, c)
			a := answerJSON(map[string]any{"total_count": 2, "repositories": []any{map[string]any{"full_name": "owner-a/repo-0001"}}})
			if strings.Contains(c, "page=2") {
				a = answerJSON(map[string]any{"total_count": 2, "repositories": []any{map[string]any{"full_name": "owner-a/repo-excluded"}}})
			} else {
				a.Header = http.Header{"Link": {"<https://api.github.com/installation/repositories?per_page=100&page=2>; rel=\"next\""}}
			}
			return a, nil
		})
		p, e := r.engine.Population(t.Context(), r.dir, "0000000001", fixture(t, "daemon-rate-reading-own-error.log"), "0000000001", []string{"owner-a/repo-excluded"})
		if e != nil {
			t.Fatal(e)
		}
		if len(p.Installations) != 3 || len(p.Installations[0].Repositories) != 2 || p.Installations[0].Repositories[1].Excluded == "" || len(r.calls) != 2 {
			t.Fatalf("population %+v calls %v", p, r.calls)
		}
		r.engine.Transport = base
		s := r.finish()
		if len(s.Repositories) != 2 || countCalls(r.calls, "repos/owner-a/repo-excluded/") != 0 {
			t.Fatalf("excluded repository read: %+v %v", s, r.calls)
		}
	})
}

func TestDiscoverySplitsEachRangeUntilItHoldsAtMostOneThousandRuns(t *testing.T) {
	t.Parallel()
	for _, total := range []int{2500, 1354, 1001, 1000, 0} {
		t.Run(strconv.Itoa(total), func(t *testing.T) {
			r := newEngineRig(t)
			from := r.options.WindowEnd.AddDate(0, 0, -72)
			to := r.options.WindowEnd.Add(-time.Second)
			r.reply = func(c string) Answer {
				if !strings.Contains(c, "/actions/runs?") {
					return r.defaultReply(c)
				}
				u, _ := url.Parse(c)
				q := u.Query()
				bounds := strings.Split(q.Get("created"), "..")
				a, _ := time.Parse(time.RFC3339, bounds[0])
				z, _ := time.Parse(time.RFC3339, bounds[1])
				n := int(int64(total) * int64(z.Sub(a)/time.Second+1) / int64(to.Sub(from)/time.Second+1))
				page, _ := strconv.Atoi(q.Get("page"))
				rows := min(100, max(n-(page-1)*100, 0))
				runs := make([]any, rows)
				for i := range runs {
					runs[i] = r.run(int64((page-1)*100+i+1), 1, r.options.WindowEnd.AddDate(0, 0, -20))
				}
				reported := n
				if page > 1 {
					reported = 0
				}
				return answerJSON(map[string]any{"total_count": reported, "workflow_runs": runs})
			}
			s := r.finish()
			if len(s.Repositories) == 0 {
				t.Fatal("no repository state")
			}
			proofs := s.Repositories[0].Ranges
			want := 1
			if total > 1000 {
				want = 2
			}
			if total > 2000 {
				want = 4
			}
			if len(proofs) != want {
				t.Fatalf("ranges %d want %d", len(proofs), want)
			}
			for _, p := range proofs {
				if !p.Proven || p.Total > 1000 || p.Rows != p.Total || len(p.Pages) == 0 {
					t.Fatalf("unproved range %+v", p)
				}
			}
		})
	}
	t.Run("one second cannot split and stays incomplete", func(t *testing.T) {
		r := newEngineRig(t)
		s := State{Version: 1, Installation: r.options.Installation, WindowStart: r.options.WindowEnd.AddDate(0, 0, -7), WindowEnd: r.options.WindowEnd, DiscoveryStart: r.options.WindowEnd.AddDate(0, 0, -72), Phase: "A", Repositories: []RepoState{{Repository: Repository{Name: "owner-a/repo-0001"}, Stage: "discovery"}}, Pending: []Request{{Purpose: "runs", Page: 1, From: r.now.Add(-time.Second), To: r.now.Add(-time.Second)}}, PodID: r.engine.PodID}
		writeTestJSON(t, filepath.Join(r.dir, StateName(r.options.Installation)), s)
		r.reply = func(c string) Answer {
			if strings.Contains(c, "/actions/runs?") {
				return answerJSON(map[string]any{"total_count": 1001, "workflow_runs": []any{}})
			}
			return r.defaultReply(c)
		}
		s = r.finish()
		if len(s.Repositories) == 0 || len(s.Repositories[0].Failures) == 0 || s.Repositories[0].Ranges[0].Proven {
			t.Fatalf("one second saturation not recorded %+v", s)
		}
	})
}
func TestDiscoveryStartsSixtyFiveDaysBeforeTheWindow(t *testing.T) {
	t.Parallel()
	r := newEngineRig(t)
	s := r.finish()
	if !s.DiscoveryStart.Equal(r.options.WindowEnd.AddDate(0, 0, -72)) || countCalls(r.calls, "created=2026-09-27T00%3A00%3A00Z") != 1 {
		t.Fatalf("start %s calls %v", s.DiscoveryStart, r.calls)
	}
}
func TestRunsUpdatedBeforeTheWindowGetNoJobsRead(t *testing.T) {
	t.Parallel()
	r := newEngineRig(t)
	r.reply = func(c string) Answer {
		if strings.Contains(c, "/actions/runs?") {
			return answerJSON(map[string]any{"total_count": 2, "workflow_runs": []any{r.run(1, 1, r.now.AddDate(0, 0, -8)), r.run(2, 1, r.now.Add(-time.Hour))}})
		}
		return r.defaultReply(c)
	}
	s := r.finish()
	if countCalls(r.calls, "/runs/1/jobs") != 0 || countCalls(r.calls, "/runs/2/jobs") != 1 || s.Repositories[0].SettledRuns != 1 {
		t.Fatalf("jobs reads %v state %+v", r.calls, s)
	}
}
func TestEveryAttemptsJobsAreRead(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name                  string
		missing, fail, run404 bool
	}{{"two attempts across two pages", false, false, false}, {"missing attempt read and earlier record", true, false, false}, {"jobs page two 404 run not found", false, true, true}, {"jobs page two 404 run exists", false, true, false}, {"attempt jobs 404", true, true, true}} {
		t.Run(row.name, func(t *testing.T) {
			r := newEngineRig(t)
			r.oneRun(2)
			runs := r.reply
			r.reply = func(c string) Answer {
				switch {
				case strings.Contains(c, "/attempts/1/jobs?"):
					if row.fail {
						return capturedAnswer(t, "run-jobs-not-found.json")
					}
					return answerJSON(map[string]any{"total_count": 0, "jobs": []any{}})
				case strings.Contains(c, "/runs/1/jobs?"):
					if strings.Contains(c, "page=2") {
						if row.fail {
							return capturedAnswer(t, "run-jobs-not-found.json")
						}
						return capturedAnswer(t, "jobs-all-p2.json")
					}
					a := capturedAnswer(t, "jobs-all-p1.json")
					if row.missing {
						a = answerJSON(map[string]any{"total_count": 1, "jobs": []any{map[string]any{"id": 1, "run_attempt": 2}}})
					}
					return a
				case strings.HasSuffix(c, "/runs/1"):
					if row.run404 {
						return capturedAnswer(t, "run-not-found.json")
					}
					return capturedAnswer(t, "run.json")
				default:
					return runs(c)
				}
			}
			s := r.finish()
			if len(s.Repositories) == 0 {
				t.Fatal("repository missing")
			}
			if row.fail {
				if len(s.Repositories[0].Runs) != 1 {
					t.Fatal("omitted run cause was lost")
				}
				run := s.Repositories[0].Runs[0]
				want := "failed reads"
				if row.run404 {
					want = "runs not found"
				}
				if !run.Omitted || run.Cause != want || countCalls(r.calls, "/runs/1") == 0 {
					t.Fatalf("omission %+v calls %v", run, r.calls)
				}
			} else {
				covered := map[int]bool{}
				records, rows := 0, 0
				empty := false
				for _, part := range s.Parts {
					for _, answer := range partAnswers(t, filepath.Join(r.dir, part.Name)) {
						if answer.Purpose == "run-attempt" && answer.Attempt == 1 {
							records++
						}
						if answer.Purpose != "jobs" && answer.Purpose != "attempt-jobs" {
							continue
						}
						var body struct {
							Jobs []struct {
								Attempt int `json:"run_attempt"`
							} `json:"jobs"`
						}
						if err := json.Unmarshal(answer.Body, &body); err != nil {
							t.Fatal(err)
						}
						rows += len(body.Jobs)
						for _, job := range body.Jobs {
							covered[job.Attempt] = true
						}
						if answer.Purpose == "attempt-jobs" && len(body.Jobs) == 0 {
							covered[answer.Attempt] = true
							empty = true
						}
					}
				}
				wantRows := 162
				if row.missing {
					wantRows = 1
				}
				if !covered[1] || !covered[2] || records != 1 || rows != wantRows || row.missing && !empty || s.Repositories[0].SettledRuns != 1 {
					t.Fatalf("raw attempt proofs: covered=%v records=%d rows=%d empty=%t", covered, records, rows, empty)
				}
				if row.missing && countCalls(r.calls, "/attempts/1/jobs?") != 1 {
					t.Fatalf("missing attempt not read %v", r.calls)
				}
			}
		})
	}
}
func TestTheWindowIsSevenUTCDaysFixedAtTheFirstBatch(t *testing.T) {
	t.Parallel()
	r := newEngineRig(t)
	s := r.finish()
	if !s.WindowStart.Equal(r.now.AddDate(0, 0, -7)) || !s.WindowEnd.Equal(r.options.WindowEnd) {
		t.Fatalf("window %s..%s", s.WindowStart, s.WindowEnd)
	}
	r.options.WindowEnd = r.options.WindowEnd.AddDate(0, 0, 1)
	b, e := r.engine.Collect(t.Context(), r.options)
	if e == nil || b.Exit != 2 {
		t.Fatalf("moved fixed window: %+v %v", b, e)
	}
	r = newEngineRig(t)
	r.options.WindowEnd = r.options.WindowEnd.Add(time.Second)
	b, e = r.engine.Collect(t.Context(), r.options)
	if e == nil || b.Exit != 2 {
		t.Fatalf("non-midnight accepted %+v %v", b, e)
	}
}
func TestReviewerRepositoriesReadEveryQualifyingRunsApprovals(t *testing.T) {
	t.Parallel()
	for _, reviewer := range []bool{false, true} {
		t.Run(fmt.Sprint(reviewer), func(t *testing.T) {
			r := newEngineRig(t)
			r.reply = func(c string) Answer {
				switch {
				case strings.Contains(c, "/environments?"):
					if strings.Contains(c, "page=2") {
						return answerJSON(map[string]any{"environments": []any{}})
					}
					if reviewer {
						return capturedAnswer(t, "environments-reviewers.json")
					}
				case strings.Contains(c, "/actions/runs?"):
					return answerJSON(map[string]any{"total_count": 2, "workflow_runs": []any{r.run(1, 1, r.now.Add(-time.Hour)), r.run(2, 1, r.now.Add(-time.Hour))}})
				case strings.Contains(c, "/deployments?"):
					return capturedAnswer(t, "deployments-refused.json")
				}
				return r.defaultReply(c)
			}
			s := r.finish()
			want := 0
			if reviewer {
				want = 2
			}
			if countCalls(r.calls, "/approvals?") != want {
				t.Fatalf("approval reads %v", r.calls)
			}
			if reviewer {
				found := false
				for _, f := range s.Repositories[0].Failures {
					if f.Cause == "deployments refused" && f.Seq > 0 {
						found = true
					}
				}
				if !found || s.Repositories[0].Unreadable {
					t.Fatalf("deployment refusal scope %+v", s.Repositories[0])
				}
			}
		})
	}
}
func TestPhaseBReadsTheHeadsFromFourSourcesAndSamplesCheckRuns(t *testing.T) {
	t.Parallel()
	run := func(t *testing.T) State {
		r := newEngineRig(t)
		r.oneRun(1)
		base := r.reply
		seen422 := false
		r.reply = func(c string) Answer {
			switch {
			case strings.Contains(c, "/commits?"):
				heads := make([]any, 201)
				for i := range heads {
					heads[i] = map[string]any{"sha": fmt.Sprintf("%040d", i+1)}
				}
				if strings.Contains(c, "page=2") {
					heads = heads[100:200]
				} else if strings.Contains(c, "page=3") {
					heads = heads[200:]
				} else {
					heads = heads[:100]
				}
				return answerJSON(heads)
			case strings.Contains(c, "/pulls?"):
				return answerJSON([]any{map[string]any{"updated_at": r.now.Add(-time.Hour), "head": map[string]any{"sha": fmt.Sprintf("%040d", 202)}}})
			case strings.Contains(c, "/branches?"):
				return answerJSON([]any{map[string]any{"commit": map[string]any{"sha": fmt.Sprintf("%040d", 203)}}})
			case strings.Contains(c, "/check-runs?"):
				if !strings.Contains(c, "filter=all") {
					t.Error("check-runs does not use filter=all")
				}
				if !seen422 {
					seen422 = true
					return capturedAnswer(t, "check-runs-no-commit.json")
				}
			case strings.Contains(c, "/check-suites?"):
				return answerJSON(map[string]any{"total_count": 1, "check_suites": []any{map[string]any{"id": 1}}})
			}
			return base(c)
		}
		s := r.finish()
		if len(s.Repositories) == 0 {
			t.Fatal("repository missing")
		}
		repo := s.Repositories[0]
		good, omitted, truncated := 0, 0, 0
		for _, h := range repo.Sample {
			if h.Omitted {
				omitted++
			} else if h.Done {
				good++
			}
			if h.Truncated {
				truncated++
			}
		}
		if len(repo.Heads) != 203 || good != 200 || omitted != 1 || truncated != 0 || repo.Seed == "" || countCalls(r.calls, "/check-runs?") != 201 {
			t.Fatalf("heads=%d good=%d omitted=%d truncated=%d seed=%q", len(repo.Heads), good, omitted, truncated, repo.Seed)
		}
		return s
	}
	a := run(t)
	b := run(t)
	if !reflect.DeepEqual(a.Repositories[0].Heads, b.Repositories[0].Heads) || !reflect.DeepEqual(a.Repositories[0].Sample, b.Repositories[0].Sample) {
		t.Fatal("sample changed across restarts")
	}
}
func TestARefusalIsScopedToItsRead(t *testing.T) {
	t.Parallel()
	for _, purpose := range []string{"environments", "runs", "jobs", "attempt-jobs", "run-attempt", "approvals", "deployments", "deployment-statuses", "commits", "pulls", "branches", "history", "suite-check-runs", "check-suites"} {
		t.Run(purpose, func(t *testing.T) {
			r := newEngineRig(t)
			s := State{Version: 1, Installation: r.options.Installation, WindowStart: r.now.AddDate(0, 0, -7), WindowEnd: r.now, DiscoveryStart: r.now.AddDate(0, 0, -72), Phase: "A", PodID: r.engine.PodID, Repositories: []RepoState{{Repository: Repository{Name: "owner-a/repo-0001"}, Stage: "jobs", Runs: []RunState{{ID: 1, Attempt: 1, Attempts: []AttemptState{{Number: 1}}}}, Sample: []HeadState{{SHA: "sha-a"}}}}, Pending: []Request{{Purpose: purpose, Page: 1, RunID: 1, SHA: "sha-a", Environment: "environment-a", DeploymentID: 1}}}
			writeTestJSON(t, filepath.Join(r.dir, StateName(r.options.Installation)), s)
			refused := false
			r.reply = func(c string) Answer {
				if !refused {
					refused = true
					return capturedAnswer(t, "integration-refused.http")
				}
				return r.defaultReply(c)
			}
			s = r.finish()
			if len(s.Repositories) == 0 || len(s.Repositories[0].Failures) == 0 {
				t.Fatal("refusal was not recorded")
			}
			repo := s.Repositories[0]
			if repo.Unreadable != (purpose == "runs") {
				t.Fatalf("scope %s unreadable=%t", purpose, repo.Unreadable)
			}
			if (purpose == "jobs" || purpose == "attempt-jobs" || purpose == "run-attempt") && !repo.Runs[0].Omitted {
				t.Fatal("failed job source counted run")
			}
			if repo.Failures[0].Seq == 0 || repo.Failures[0].Purpose != purpose {
				t.Fatalf("lost refusal evidence %+v", repo.Failures)
			}
		})
	}
}
func TestTheCensusReadsOneCallForARepositoryWithNoRuns(t *testing.T) {
	t.Parallel()
	r := newEngineRig(t)
	c, e := r.engine.Census(t.Context(), r.dir, r.options.Installation, r.options.WindowEnd)
	if e != nil {
		t.Fatal(e)
	}
	if len(r.calls) != 1 || !strings.Contains(r.calls[0], "per_page=1") || c.WithRuns != 0 || c.Repositories != 1 || len(c.Calls) < 10 {
		t.Fatalf("census %+v calls %v", c, r.calls)
	}
}

func TestTheCollectionResumesFromItsSavedState(t *testing.T) {
	t.Parallel()
	t.Run("clean local batches keep cursor and accounting", func(t *testing.T) {
		r := newEngineRig(t)
		r.oneRun(1)
		r.options.BatchSeconds = 1
		base := r.engine.Transport
		r.engine.Transport = transportFunc(func(ctx context.Context, c string) (Answer, error) {
			a, e := base.Get(ctx, c)
			r.now = r.now.Add(time.Second)
			return a, e
		})
		s := r.finish()
		if !s.Done || s.Unclean || s.Seq != uint64(len(r.calls)) || s.Pace.OwnCalls != len(r.calls) {
			t.Fatalf("state %+v calls %d", s, len(r.calls))
		}
		counts := map[string]int{}
		for _, c := range r.calls {
			counts[c]++
		}
		for c, n := range counts {
			if n != 1 {
				t.Errorf("read %d times: %s", n, c)
			}
		}
	})
	t.Run("three installations have independent files", func(t *testing.T) {
		r := newEngineRig(t)
		p := Population{Proof: ProvisionalProof}
		for i := 1; i <= 3; i++ {
			p.Installations = append(p.Installations, Installation{ID: fmt.Sprintf("%010d", i), Owner: "owner-a", Listed: true, Repositories: []Repository{{Name: "owner-a/repo-0001"}}})
		}
		writeTestJSON(t, filepath.Join(r.dir, "population.json"), p)
		for i := 1; i <= 3; i++ {
			r.options.Installation = fmt.Sprintf("%010d", i)
			s := r.finish()
			if s.Installation != r.options.Installation || !s.Done {
				t.Fatalf("wrong state %+v", s)
			}
		}
		for i := 1; i <= 3; i++ {
			if _, e := os.Stat(filepath.Join(r.dir, StateName(fmt.Sprintf("%010d", i)))); e != nil {
				t.Error(e)
			}
		}
	})
	t.Run("secondary streak survives batches and explicit resume", func(t *testing.T) {
		r := newEngineRig(t)
		r.reply = func(string) Answer { return capturedAnswer(t, "secondary-403.http") }
		for i := range 6 {
			b := r.batch()
			if i == 5 {
				if b.Exit != 20 {
					t.Fatalf("sixth answer %+v", b)
				}
			} else {
				if b.Exit != 10 {
					t.Fatal(b)
				}
				r.now = b.NextAt
			}
		}
		before := len(r.calls)
		if b := r.batch(); b.Exit != 20 || len(r.calls) != before {
			t.Fatalf("stopped state read %+v", b)
		}
		r.options.ResumeAfterLimit = true
		r.reply = nil
		s := r.finish()
		if s.Pace.Stopped || s.Pace.SecondaryStreak != 0 {
			t.Fatalf("resume %+v", s.Pace)
		}
	})
	for _, newPod := range []bool{false, true} {
		t.Run(fmt.Sprintf("2500 uploaded plus 500 lost new pod %t", newPod), func(t *testing.T) {
			r := newEngineRig(t)
			r.options.PartBytes = 0
			r.options.BatchSeconds = 1
			base := r.engine.Transport
			r.engine.Transport = transportFunc(func(ctx context.Context, c string) (Answer, error) {
				a, e := base.Get(ctx, c)
				r.now = r.now.Add(time.Second)
				return a, e
			})
			r.batch()
			if err := uploadBatch(t, r, false); err != nil {
				t.Fatal(err)
			}
			s := r.state()
			s.Pace.OwnCalls = 2500
			s.Pace.ResetAt = r.now.Add(20 * time.Minute)
			s.Pace.Limit = 15000
			s.Unclean = true
			writeTestJSON(t, filepath.Join(r.dir, StateName(r.options.Installation)), s)
			uploaded, _ := json.Marshal(s)
			r.uploads.files[StateName(r.options.Installation)] = uploaded
			if newPod {
				if e := os.Remove(filepath.Join(r.dir, StateName(r.options.Installation))); e != nil {
					t.Fatal(e)
				}
				r.engine.PodID = "pod-placeholder-b"
				if err := uploadBatch(t, r, false); err != nil {
					t.Fatal(err)
				}
			}
			before := len(r.calls)
			recovery := r.now
			b := r.batch()
			if len(r.calls) != before || b.NextAt.Before(recovery.Add(time.Hour)) {
				t.Fatalf("lost 500 calls admitted again: batch %+v calls %d", b, len(r.calls)-before)
			}
			pause := b.NextAt
			r.now = r.now.Add(time.Minute)
			b = r.batch()
			if !b.NextAt.Equal(pause) || len(r.calls) != before {
				t.Fatalf("restart changed recovery guard %+v", b)
			}
			s = r.state()
			if s.Pace.OwnCalls != 2500 {
				t.Fatalf("discarded known charges before pause %+v", s.Pace)
			}
			r.now = pause
			r.batch()
			if len(r.calls) == before {
				t.Fatal("no read after conservative reset")
			}
		})
	}
}

func TestEachRawPartIsAtMostTwentyFiveMebibytesAndNamesItsHash(t *testing.T) {
	t.Parallel()
	for _, threshold := range []int64{DefaultPartBytes, MaxPartBytes} {
		t.Run(fmt.Sprint("20 MiB closure and 25 MiB bound ", threshold), func(t *testing.T) {
			r := newEngineRig(t)
			r.options.PartBytes = threshold
			r.options.MaxCalls = 8
			random := make([]byte, 3<<20)
			_, _ = rand.NewChaCha8([32]byte{1}).Read(random)
			padding := hex.EncodeToString(random)
			environments := make([]any, 100)
			for i := range environments {
				environments[i] = map[string]string{"name": fmt.Sprint("environment-", i)}
			}
			r.reply = func(string) Answer {
				return answerJSON(map[string]any{"environments": environments, "padding": padding})
			}
			r.batch()
			if err := uploadBatch(t, r, false); err != nil {
				t.Fatal(err)
			}
			s := r.state()
			if len(s.Parts) == 0 || s.Parts[0].Size < DefaultPartBytes {
				t.Fatalf("20 MiB part was not closed: %+v", s.Parts)
			}
			for _, p := range s.Parts {
				if p.Size > MaxPartBytes || p.SHA256 == "" || !p.Uploaded {
					t.Fatalf("unbounded or unhashed part %+v", p)
				}
			}
		})
	}
	t.Run("rollover bounded and hashed", func(t *testing.T) {
		r := newEngineRig(t)
		r.options.PartBytes = 1500
		r.oneRun(1)
		r.finish()
		if err := uploadBatch(t, r, false); err != nil {
			t.Fatal(err)
		}
		s := r.state()
		if len(s.Parts) < 2 {
			t.Fatalf("no rollover: %+v", s.Parts)
		}
		var all []Answer
		for _, p := range s.Parts {
			b, e := os.ReadFile(filepath.Join(r.dir, p.Name))
			if e != nil {
				t.Fatal(e)
			}
			sum := sha256.Sum256(b)
			if p.Size != int64(len(b)) || p.Size > MaxPartBytes || p.SHA256 != hex.EncodeToString(sum[:]) || !p.Uploaded {
				t.Fatalf("part %+v", p)
			}
			all = append(all, partAnswers(t, filepath.Join(r.dir, p.Name))...)
		}
		if len(all) != len(r.calls) {
			t.Fatalf("answers=%d calls=%d", len(all), len(r.calls))
		}
		for i, a := range all {
			if a.Seq != uint64(i+1) {
				t.Errorf("sequence %d at %d", a.Seq, i)
			}
		}
		if len(r.uploads.puts) != len(s.Parts)+1 || r.uploads.puts[len(s.Parts)] != StateName(r.options.Installation) {
			t.Fatalf("checkpoint did not follow all closed parts: %v", r.uploads.puts)
		}
	})
	t.Run("open part persists then flush reads nothing", func(t *testing.T) {
		r := newEngineRig(t)
		r.options.BatchSeconds = 1
		base := r.engine.Transport
		r.engine.Transport = transportFunc(func(ctx context.Context, c string) (Answer, error) {
			a, e := base.Get(ctx, c)
			r.now = r.now.Add(time.Second)
			return a, e
		})
		r.batch()
		s := r.state()
		if s.OpenPart == nil || len(s.Parts) != 0 {
			t.Fatalf("no durable open part %+v", s)
		}
		before := len(r.calls)
		if err := uploadBatch(t, r, true); err != nil {
			t.Fatal(err)
		}
		s = r.state()
		if len(r.calls) != before || s.OpenPart != nil || len(s.Parts) != 1 || !s.Parts[0].Uploaded {
			t.Fatalf("flush state %+v", s)
		}
	})
	t.Run("upload checkpoint is the uploaded answer frontier", func(t *testing.T) {
		r := newEngineRig(t)
		r.options.PartBytes = 0
		r.options.BatchSeconds = 1
		base := r.engine.Transport
		r.engine.Transport = transportFunc(func(ctx context.Context, c string) (Answer, error) {
			a, e := base.Get(ctx, c)
			r.now = r.now.Add(time.Second)
			return a, e
		})
		r.batch()
		if err := uploadBatch(t, r, false); err != nil {
			t.Fatal(err)
		}
		var uploaded State
		if e := json.Unmarshal(r.uploads.files[StateName(r.options.Installation)], &uploaded); e != nil {
			t.Fatal(e)
		}
		r.options.PartBytes = DefaultPartBytes
		r.batch()
		local := r.state()
		if local.Seq <= uploaded.Seq || uploaded.OpenPart != nil {
			t.Fatalf("frontiers local=%d uploaded=%d", local.Seq, uploaded.Seq)
		}
		lostCall := r.calls[len(r.calls)-1]
		if e := os.Remove(filepath.Join(r.dir, StateName(r.options.Installation))); e != nil {
			t.Fatal(e)
		}
		if err := uploadBatch(t, r, false); err != nil {
			t.Fatal(err)
		}
		b := r.batch()
		if b.Exit != 10 {
			t.Fatal(b)
		}
		r.now = b.NextAt
		r.batch()
		if r.calls[len(r.calls)-1] != lostCall {
			t.Fatalf("recovery skipped unuploaded call %s; calls %v", lostCall, r.calls)
		}
	})
	t.Run("failed upload and failed save do not advance an uploaded cursor", func(t *testing.T) {
		for _, saveFailure := range []bool{false, true} {
			r := newEngineRig(t)
			r.options.PartBytes = 0
			if saveFailure {
				r.engine.Save = func(string, any) error { return errors.New("disk refused") }
			} else {
				r.uploads.fail = "ci-raw-"
			}
			b, e := r.engine.Collect(t.Context(), r.options)
			if !saveFailure && e == nil {
				e = uploadBatch(t, r, false)
			}
			if e == nil || saveFailure && b.Exit != 1 || len(r.uploads.files[StateName(r.options.Installation)]) != 0 {
				t.Fatalf("failure counted %+v %v", b, e)
			}
		}
	})
}
