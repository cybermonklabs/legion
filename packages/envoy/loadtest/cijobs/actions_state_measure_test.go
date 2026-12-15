package cijobs

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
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
// job line has no job, as a skipped run has. Where records holds a run's record, an attempt's
// jobs or an earlier attempt's record, it sends those bytes; fromRecords counts the objects it
// sent so.
type recordedWorld struct {
	owner       string
	repos       []string
	runs        map[string][]*recordedRun
	byID        map[int64]*recordedRun
	records     string
	fromRecords int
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

func (w *recordedWorld) runRecord(r *recordedRun, attempt int) []byte {
	b, _ := json.Marshal(map[string]any{"id": r.id, "run_attempt": attempt, "created_at": r.created, "run_started_at": r.created, "updated_at": r.updated, "status": r.status, "head_sha": r.sha,
		"repository": map[string]any{"full_name": w.owner + "/" + r.repo}})
	return b
}

func (w *recordedWorld) jobRecord(r *recordedRun, j recordedJob) []byte {
	b, _ := json.Marshal(map[string]any{"id": j.id, "run_id": r.id, "run_attempt": j.attempt, "status": j.status, "created_at": synthTime(j.started), "started_at": synthTime(j.started), "completed_at": synthTime(j.completed), "conclusion": synthTime(j.conclusion), "labels": []string{j.label},
		"run_url": fmt.Sprintf("https://api.github.com/repos/%s/%s/actions/runs/%d", w.owner, r.repo, r.id)})
	return b
}

// recorded is the object of run's records of kind (runs, jobs or attempts) named file, or the
// newest run record when file is empty; ok is false when the records hold none.
func (w *recordedWorld) recorded(r *recordedRun, kind, file string) (raw []byte, ok bool) {
	if w.records == "" {
		return nil, false
	}
	dir := filepath.Join(w.records, r.repo, r.created.Format(time.DateOnly), kind, strconv.FormatInt(r.id, 10))
	if file == "" {
		entries, _ := os.ReadDir(dir)
		for _, e := range entries {
			if strings.HasSuffix(e.Name(), ".json") {
				file = e.Name()
			}
		}
	}
	raw, err := os.ReadFile(filepath.Join(dir, file))
	if err != nil || file == "" {
		return nil, false
	}
	w.fromRecords++
	return bytes.TrimSpace(raw), true
}

func (w *recordedWorld) jobs(r *recordedRun, attempt int) [][]byte {
	var rows [][]byte
	if raw, ok := w.recorded(r, "jobs", strconv.Itoa(attempt)+".jsonl"); ok {
		for line := range bytes.Lines(raw) {
			rows = append(rows, bytes.TrimSpace(line))
		}
		return rows
	}
	for _, job := range r.jobs {
		if job.attempt == attempt {
			rows = append(rows, w.jobRecord(r, job))
		}
	}
	return rows
}

// page is one page of a list of n records as GitHub pages it by page and per_page, row giving
// each record's bytes, which it joins as they are: a JSON encoder would escape <, > and & in them.
func page(q url.Values, key string, n int, row func(i int) []byte) Answer {
	p, _ := strconv.Atoi(q.Get("page"))
	per, _ := strconv.Atoi(q.Get("per_page"))
	var rows [][]byte
	for i := min((p-1)*per, n); i < min(p*per, n); i++ {
		rows = append(rows, row(i))
	}
	return Answer{Status: 200, Body: fmt.Appendf(nil, `{"total_count":%d,%q:[%s]}`, n, key, bytes.Join(rows, []byte{','}))}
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
	latest := func(r *recordedRun) []byte {
		if raw, ok := w.recorded(r, "runs", ""); ok {
			return raw
		}
		return w.runRecord(r, r.attempt)
	}
	switch {
	case rest == "actions/runs":
		bounds := strings.Split(q.Get("created"), "..")
		from, _ := time.Parse(time.RFC3339, bounds[0])
		to, _ := time.Parse(time.RFC3339, bounds[1])
		var listed []*recordedRun
		for _, r := range w.runs[parts[2]] {
			if !r.created.Before(from) && !r.created.After(to) {
				listed = append(listed, r)
			}
		}
		return page(q, "workflow_runs", len(listed), func(i int) []byte { return latest(listed[i]) })
	case len(parts) == 6 && run != nil:
		return Answer{Status: 200, Body: latest(run)}
	case len(parts) == 7 && parts[6] == "jobs":
		var rows [][]byte
		for n := 1; n <= run.attempt; n++ {
			rows = append(rows, w.jobs(run, n)...)
		}
		return page(q, "jobs", len(rows), func(i int) []byte { return rows[i] })
	case len(parts) == 8 && parts[6] == "attempts":
		n, _ := strconv.Atoi(parts[7])
		if raw, ok := w.recorded(run, "attempts", parts[7]+".json"); ok {
			return Answer{Status: 200, Body: raw}
		}
		return Answer{Status: 200, Body: w.runRecord(run, n)}
	case len(parts) == 9 && parts[8] == "jobs":
		n, _ := strconv.Atoi(parts[7])
		rows := w.jobs(run, n)
		return page(q, "jobs", len(rows), func(i int) []byte { return rows[i] })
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

// historyRuns are the world's runs, whose records the Actions-history loader keeps.
func (w *recordedWorld) historyRuns() []historyRun {
	var runs []historyRun
	for _, repo := range w.repos {
		for _, run := range w.runs[repo] {
			runs = append(runs, historyRun{w.owner + "/" + repo, run.id, run.created.Format(time.RFC3339), run.attempt, run.status == "completed"})
		}
	}
	return runs
}

// recordsOf is a directory of the records of the runs created in [from, to) alone, the world the
// test collects, so that no run list the records answer names a run the fake GitHub lacks.
func recordsOf(t *testing.T, records string, from, to time.Time) string {
	t.Helper()
	view := t.TempDir()
	repos, err := os.ReadDir(records)
	if err != nil {
		t.Fatal(err)
	}
	for _, repo := range repos {
		for day := from; day.Before(to); day = day.AddDate(0, 0, 1) {
			held, err := filepath.Abs(filepath.Join(records, repo.Name(), day.Format(time.DateOnly)))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(held); err != nil {
				continue
			}
			if err := os.MkdirAll(filepath.Join(view, repo.Name()), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(held, filepath.Join(view, repo.Name(), day.Format(time.DateOnly))); err != nil {
				t.Fatal(err)
			}
		}
	}
	return view
}

// TestActionsStateRequestCountsOnARecordedDirectory prints the collection's GitHub requests by
// purpose over the world an Actions-history directory records: without the directory, with it,
// and with it and its records. It reads the fixture, with records written from its world, or the
// directory CI_JOBS_ACTIONS_STATE names for the runs created on CI_JOBS_ACTIONS_STATE_DAY, with
// those runs' records from the directory CI_JOBS_ACTIONS_RECORDS names.
func TestActionsStateRequestCountsOnARecordedDirectory(t *testing.T) {
	t.Parallel()
	dir, end := actionsStateFixture, time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC)
	from := end.AddDate(0, 0, -72)
	records := ""
	if named := os.Getenv("CI_JOBS_ACTIONS_STATE"); named != "" {
		day, err := time.Parse(time.DateOnly, os.Getenv("CI_JOBS_ACTIONS_STATE_DAY"))
		if err != nil {
			t.Fatalf("CI_JOBS_ACTIONS_STATE_DAY: %v", err)
		}
		if records = os.Getenv("CI_JOBS_ACTIONS_RECORDS"); records == "" {
			t.Fatal("CI_JOBS_ACTIONS_RECORDS names no records directory")
		}
		dir, from, end = named, day, day.AddDate(0, 0, 1)
	}
	w := loadRecordedWorld(t, dir, from, end)
	if records == "" {
		records = t.TempDir()
		writeRecords(t, records, w.reply, w.historyRuns())
	} else {
		records = recordsOf(t, records, from, end)
	}
	w.records = records
	columns := []struct {
		store          *ActionsState
		github, stored map[string]int
		received       int
	}{{}, {store: openActionsState(t, dir)}, {store: openActionsHistory(t, dir, records)}}
	for i := range columns {
		c := &columns[i]
		c.github, c.stored, c.received = measureRequests(t, w, end, c.store)
		if c.received != sumCounts(c.github) || c.store == nil && len(c.stored) != 0 {
			t.Fatalf("the collector's counts disagree with the reads the fake GitHub received: %d received, %v counted, %v answered without GitHub", c.received, c.github, c.stored)
		}
	}
	without := columns[0].github
	var b strings.Builder
	fmt.Fprintf(&b, "%d runs created %s..%s in %d repositories\n%-16s %10s %10s %10s %10s %10s\n", len(w.byID), from.Format(time.DateOnly), end.Format(time.DateOnly), len(w.repos), "purpose", "without", "state", "answered", "records", "answered")
	for _, purpose := range slices.Sorted(maps.Keys(without)) {
		fmt.Fprintf(&b, "%-16s %10d", purpose, without[purpose])
		for _, c := range columns[1:] {
			if c.github[purpose]+c.stored[purpose] != without[purpose] {
				t.Errorf("%s: %d GitHub requests and %d answers from the history, %d requests without it", purpose, c.github[purpose], c.stored[purpose], without[purpose])
			}
			fmt.Fprintf(&b, " %10d %10d", c.github[purpose], c.stored[purpose])
		}
		b.WriteByte('\n')
	}
	fmt.Fprintf(&b, "%-16s %10d", "total", columns[0].received)
	for _, c := range columns[1:] {
		fmt.Fprintf(&b, " %10d %10d", c.received, sumCounts(c.stored))
	}
	t.Log("GitHub requests by purpose, and the reads the history answered, without it, with -actions-state, and with -actions-state and -actions-records:\n" + b.String())
	if state, all := sumCounts(columns[1].stored), sumCounts(columns[2].stored); state == 0 || all <= state || w.fromRecords == 0 {
		t.Errorf("the history answered %d reads of the recorded world, and %d with its records; the fake GitHub sent %d objects of the records", state, all, w.fromRecords)
	}
}
