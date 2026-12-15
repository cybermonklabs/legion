package cijobs

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// recordedRun is one runs.tsv row with the job lines its creation day's file holds.
type recordedRun struct {
	repo, status, sha string
	id                int64
	attempt           int
	created, updated  time.Time
	jobs              []recordedJob
}

type recordedJob struct {
	id                                            int64
	attempt                                       int
	status, started, completed, conclusion, label string
}

// recordedWorld is the GitHub that an Actions-history directory records, for the runs created in
// [from, to): it answers each collector read with the fields the collector reads. A run with no
// job line has no job, as a skipped run has.
type recordedWorld struct {
	owner string
	repos []string
	runs  map[string][]*recordedRun
	byID  map[int64]*recordedRun
}

func loadRecordedWorld(t *testing.T, dir string, from, to time.Time) *recordedWorld {
	t.Helper()
	w := &recordedWorld{owner: openActionsState(t, dir).owner, runs: map[string][]*recordedRun{}, byID: map[int64]*recordedRun{}}
	repos := map[string]bool{}
	if err := readTSV(dir, "listed.tsv", func(_ int, cols [][]byte) error {
		repos[string(cols[0])] = true
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := readTSV(dir, "runs.tsv", func(_ int, cols [][]byte) error {
		created, _ := time.Parse(time.RFC3339, string(cols[5]))
		if created.Before(from) || !created.Before(to) {
			return nil
		}
		run := &recordedRun{repo: string(cols[0]), status: string(cols[4]), created: created, sha: string(cols[9])}
		run.id, _ = strconv.ParseInt(string(cols[1]), 10, 64)
		run.updated, _ = time.Parse(time.RFC3339, string(cols[6]))
		run.attempt, _ = strconv.Atoi(string(cols[8]))
		repos[run.repo] = true
		w.runs[run.repo] = append(w.runs[run.repo], run)
		w.byID[run.id] = run
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for day := from; day.Before(to); day = day.AddDate(0, 0, 1) {
		name := filepath.Join("jobs", day.Format(time.DateOnly)+".tsv")
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
			continue
		}
		if err := readTSV(dir, name, func(_ int, cols [][]byte) error {
			id, _ := strconv.ParseInt(string(cols[0]), 10, 64)
			run := w.byID[id]
			if run == nil || string(cols[2]) == "-" {
				return nil
			}
			job := recordedJob{status: string(cols[3]), started: string(cols[4]), completed: string(cols[5]), label: string(cols[6]), conclusion: string(cols[9])}
			job.id, _ = strconv.ParseInt(string(cols[2]), 10, 64)
			job.attempt, _ = strconv.Atoi(string(cols[1]))
			run.jobs = append(run.jobs, job)
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	w.repos = slices.Sorted(maps.Keys(repos))
	for _, runs := range w.runs {
		slices.SortFunc(runs, func(a, b *recordedRun) int { return cmp.Or(b.created.Compare(a.created), cmp.Compare(b.id, a.id)) })
		for _, run := range runs {
			slices.SortFunc(run.jobs, func(a, b recordedJob) int { return cmp.Or(cmp.Compare(a.attempt, b.attempt), cmp.Compare(a.id, b.id)) })
		}
	}
	return w
}

func (r *recordedRun) record(attempt int) map[string]any {
	return map[string]any{"id": r.id, "run_attempt": attempt, "created_at": r.created, "run_started_at": r.created, "updated_at": r.updated, "status": r.status, "head_sha": r.sha}
}

func (j recordedJob) record(run int64) map[string]any {
	return map[string]any{"id": j.id, "run_id": run, "run_attempt": j.attempt, "status": j.status, "created_at": synthTime(j.started), "started_at": synthTime(j.started), "completed_at": synthTime(j.completed), "conclusion": synthTime(j.conclusion), "labels": []string{j.label}}
}

// page is one page of rows, as GitHub pages a list by page and per_page.
func page[T any](q url.Values, key string, rows []T) Answer {
	n, _ := strconv.Atoi(q.Get("page"))
	per, _ := strconv.Atoi(q.Get("per_page"))
	from, to := min((n-1)*per, len(rows)), min(n*per, len(rows))
	return answerJSON(map[string]any{"total_count": len(rows), key: rows[from:to]})
}

func (w *recordedWorld) reply(call string) Answer {
	u, _ := url.Parse("/" + call)
	q := u.Query()
	if strings.HasPrefix(call, "installation/repositories?") {
		var list []any
		for _, name := range w.repos {
			list = append(list, map[string]any{"full_name": w.owner + "/" + name})
		}
		return answerJSON(map[string]any{"total_count": len(list), "repositories": list})
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	rest := strings.Join(parts[3:], "/")
	var run *recordedRun
	if len(parts) > 5 && parts[3] == "actions" && parts[4] == "runs" {
		id, _ := strconv.ParseInt(parts[5], 10, 64)
		if run = w.byID[id]; run == nil {
			return Answer{Status: 404, Body: []byte(`{"message":"Not Found"}`)}
		}
	}
	jobs := func(attempt int) []map[string]any {
		var out []map[string]any
		for _, job := range run.jobs {
			if attempt == 0 || job.attempt == attempt {
				out = append(out, job.record(run.id))
			}
		}
		return out
	}
	switch {
	case rest == "actions/runs":
		bounds := strings.Split(q.Get("created"), "..")
		from, _ := time.Parse(time.RFC3339, bounds[0])
		to, _ := time.Parse(time.RFC3339, bounds[1])
		var rows []map[string]any
		for _, r := range w.runs[parts[2]] {
			if !r.created.Before(from) && !r.created.After(to) {
				rows = append(rows, r.record(r.attempt))
			}
		}
		return page(q, "workflow_runs", rows)
	case len(parts) == 6 && run != nil:
		return answerJSON(run.record(run.attempt))
	case len(parts) == 7 && parts[6] == "jobs":
		return page(q, "jobs", jobs(0))
	case len(parts) == 8 && parts[6] == "attempts":
		n, _ := strconv.Atoi(parts[7])
		return answerJSON(run.record(n))
	case len(parts) == 9 && parts[8] == "jobs":
		n, _ := strconv.Atoi(parts[7])
		return page(q, "jobs", jobs(n))
	case rest == "environments":
		return answerJSON(map[string]any{"total_count": 0, "environments": []any{}})
	case rest == "commits" && q.Get("sha") != "":
		return answerJSON([]any{map[string]any{"sha": q.Get("sha")}})
	case strings.HasSuffix(rest, "/check-suites"):
		return answerJSON(map[string]any{"total_count": 0, "check_suites": []any{}})
	}
	return answerJSON([]any{})
}

// measureRequests collects the recorded world to its end in one batch and returns the GitHub
// requests and the store's answers by purpose, and the reads the fake GitHub received. The state
// is kept in memory: a day's cursor holds tens of thousands of runs, and saving it to disk after
// each of tens of thousands of answers would rewrite it as many times.
func measureRequests(t *testing.T, w *recordedWorld, end time.Time, store *ActionsState) (github, stored map[string]int, received int) {
	t.Helper()
	r := newEngineRig(t)
	r.now, r.options.Installation, r.options.WindowEnd = end, synthInstallation, end
	if err := os.Remove(filepath.Join(r.dir, "population.json")); err != nil {
		t.Fatal(err)
	}
	r.engine.Transport = transportFunc(func(_ context.Context, call string) (Answer, error) {
		received++
		a := w.reply(call)
		a.Call, a.At, a.Header = call, r.now, http.Header{}
		a.Header.Set("X-RateLimit-Limit", "1000000000")
		a.Header.Set("X-RateLimit-Remaining", "1000000000")
		a.Header.Set("X-RateLimit-Reset", strconv.FormatInt(r.now.Add(time.Hour).Unix(), 10))
		return a, nil
	})
	if _, err := r.engine.Population(t.Context(), r.dir, synthInstallation, synthSnapshot(synthInstallation, w.owner), "0000000001", nil); err != nil {
		t.Fatal(err)
	}
	received = 0
	var latest *State
	r.engine.Save = func(_ string, v any) error {
		if s, ok := v.(*State); ok {
			latest = s
		}
		return nil
	}
	r.engine.ActionsState = store
	if b, err := r.engine.Collect(t.Context(), r.options); err != nil || b.Exit != 0 {
		t.Fatalf("the recorded collection did not finish in one batch: %+v %v", b, err)
	}
	return latest.RequestCounts, latest.ActionsStateCounts, received
}

// TestActionsStateRequestCountsOnARecordedDirectory prints the collection's GitHub requests by
// purpose without and with the store, over the world a directory records. It reads the fixture,
// or the directory CI_JOBS_ACTIONS_STATE names for the runs created on CI_JOBS_ACTIONS_STATE_DAY.
func TestActionsStateRequestCountsOnARecordedDirectory(t *testing.T) {
	t.Parallel()
	dir, end := actionsStateFixture, time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC)
	from := end.AddDate(0, 0, -72)
	if named := os.Getenv("CI_JOBS_ACTIONS_STATE"); named != "" {
		day, err := time.Parse(time.DateOnly, os.Getenv("CI_JOBS_ACTIONS_STATE_DAY"))
		if err != nil {
			t.Fatalf("CI_JOBS_ACTIONS_STATE_DAY: %v", err)
		}
		dir, from, end = named, day, day.AddDate(0, 0, 1)
	}
	w := loadRecordedWorld(t, dir, from, end)
	without, none, receivedWithout := measureRequests(t, w, end, nil)
	with, answered, receivedWith := measureRequests(t, w, end, openActionsState(t, dir))
	if len(none) != 0 || receivedWithout != sumCounts(without) || receivedWith != sumCounts(with) {
		t.Fatalf("the collector's counts disagree with the reads the fake GitHub received: %d and %d received, %v and %v counted", receivedWithout, receivedWith, without, with)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%d runs created %s..%s in %d repositories\n%-16s %10s %10s %10s\n", len(w.byID), from.Format(time.DateOnly), end.Format(time.DateOnly), len(w.repos), "purpose", "without", "with", "store")
	for _, purpose := range slices.Sorted(maps.Keys(without)) {
		if with[purpose]+answered[purpose] != without[purpose] {
			t.Errorf("%s: %d GitHub requests and %d store answers with the store, %d requests without it", purpose, with[purpose], answered[purpose], without[purpose])
		}
		fmt.Fprintf(&b, "%-16s %10d %10d %10d\n", purpose, without[purpose], with[purpose], answered[purpose])
	}
	fmt.Fprintf(&b, "%-16s %10d %10d %10d", "total", receivedWithout, receivedWith, sumCounts(answered))
	t.Log("GitHub requests by purpose, without and with -actions-state:\n" + b.String())
	if sumCounts(answered) == 0 {
		t.Error("the store answered no read of the recorded world")
	}
}
