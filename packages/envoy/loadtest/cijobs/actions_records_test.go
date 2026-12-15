package cijobs

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// pagedReply answers as synthReply does, but orders and pages each list as GitHub does: runs
// newest first, a run's jobs attempt by attempt, and per_page records of the list on each page
// under the whole list's total_count. A run list keeps the world's order among runs created in
// one second, as GitHub keeps an order of its own there. A job names its run's run_url, as
// GitHub's jobs do.
func pagedReply(world []synthRepo) func(string) Answer {
	return func(call string) Answer {
		a := synthReply(world, call)
		u, _ := url.Parse("/" + call)
		key := ""
		switch {
		case strings.HasSuffix(u.Path, "/actions/runs"):
			key = "workflow_runs"
		case strings.HasSuffix(u.Path, "/jobs"):
			key = "jobs"
		}
		var body map[string]json.RawMessage
		var rows []json.RawMessage
		if key == "" || a.Status != 200 || json.Unmarshal(a.Body, &body) != nil || json.Unmarshal(body[key], &rows) != nil {
			return a
		}
		order := func(raw json.RawMessage) (created string, attempt int) {
			var r struct {
				Created string `json:"created_at"`
				Attempt int    `json:"run_attempt"`
			}
			_ = json.Unmarshal(raw, &r)
			return r.Created, r.Attempt
		}
		slices.SortStableFunc(rows, func(x, y json.RawMessage) int {
			xCreated, xAttempt := order(x)
			yCreated, yAttempt := order(y)
			if key == "jobs" {
				return cmp.Compare(xAttempt, yAttempt)
			}
			return strings.Compare(yCreated, xCreated)
		})
		if key == "jobs" {
			parts := strings.Split(strings.Trim(u.Path, "/"), "/")
			runURL := fmt.Appendf(nil, `{"run_url":%q,`, "https://api.github.com/repos/"+strings.Join(parts[1:3], "/")+"/actions/runs/"+parts[5])
			for i, row := range rows {
				rows[i] = append(slices.Clip(runURL), row[1:]...)
			}
		}
		return page(u.Query(), key, len(rows), func(i int) []byte { return rows[i] })
	}
}

// historyRun is a run whose records the Actions-history loader keeps: its repository
// (owner/name), id, creation time, attempt count and whether it completed.
type historyRun struct {
	repo      string
	id        int64
	created   string
	attempt   int
	completed bool
}

func openActionsHistory(t *testing.T, state, records string) *ActionsState {
	t.Helper()
	h := openActionsState(t, state)
	if err := h.UseRecords(records); err != nil {
		t.Fatal(err)
	}
	return h
}

func writeTestFile(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

// writeRecords writes the records of runs into dir as the Actions-history loader does from
// reply: each run's own read, the job pages of each attempt that finished and the read of each
// attempt before the latest, under the repository's bare name and the run's creation day. It
// returns the job records of each attempt it wrote, in page order.
func writeRecords(t *testing.T, dir string, reply func(string) Answer, runs []historyRun) map[heldAttempt][]json.RawMessage {
	t.Helper()
	jobs := map[heldAttempt][]json.RawMessage{}
	for _, run := range runs {
		_, name, _ := strings.Cut(run.repo, "/")
		id := strconv.FormatInt(run.id, 10)
		base := filepath.Join(dir, name, run.created[:len(time.DateOnly)])
		call := fmt.Sprintf("repos/%s/actions/runs/%d", run.repo, run.id)
		record := reply(call).Body
		var updated struct {
			At string `json:"updated_at"`
		}
		if err := json.Unmarshal(record, &updated); err != nil {
			t.Fatal(err)
		}
		writeTestFile(t, filepath.Join(base, "runs", id, updated.At+".json"), record)
		finished := run.attempt
		if !run.completed {
			finished--
		}
		for n := 1; n <= finished; n++ {
			var lines []json.RawMessage
			for page := 1; ; page++ {
				var b struct {
					Jobs []json.RawMessage `json:"jobs"`
				}
				if err := json.Unmarshal(reply(fmt.Sprintf("%s/attempts/%d/jobs?page=%d&per_page=100", call, n, page)).Body, &b); err != nil {
					t.Fatal(err)
				}
				lines = append(lines, b.Jobs...)
				if len(b.Jobs) < 100 {
					break
				}
			}
			jobs[heldAttempt{run.id, n}] = lines
			var file []byte
			for _, line := range lines {
				file = append(append(file, line...), '\n')
			}
			writeTestFile(t, filepath.Join(base, "jobs", id, strconv.Itoa(n)+".jsonl"), file)
		}
		for n := 1; n < run.attempt; n++ {
			writeTestFile(t, filepath.Join(base, "attempts", id, strconv.Itoa(n)+".json"), reply(fmt.Sprintf("%s/attempts/%d", call, n)).Body)
		}
	}
	return jobs
}

// writeActionsHistory writes owner's repositories of world as the Actions-history loader leaves
// them after a listing at the window's end: the cache directory, whose span starts on the
// discovery's first day, and the records directory. The loader keeps a job file for each day from
// there to the window's end, so a day none of world's runs fills holds a run of another
// repository that ran no job, as actionsStateWithJobDays fills them.
func writeActionsHistory(t *testing.T, world []synthRepo, owner string) (state, records string) {
	t.Helper()
	state, records = t.TempDir(), t.TempDir()
	end := time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC).Unix()
	var runs []historyRun
	var listed, rows strings.Builder
	for _, repo := range world {
		repoOwner, name, _ := strings.Cut(repo.name, "/")
		if repoOwner != owner {
			continue
		}
		fmt.Fprintf(&listed, "%s\t1790467200\t%d\n", name, end)
		for _, run := range repo.runs {
			runs = append(runs, historyRun{repo.name, run.id, run.created, int(run.attempt), run.status == "completed"})
			fmt.Fprintf(&rows, "%s\t%d\t1001\t.github/workflows/ci.yaml\t%s\t%s\t%s\t%s\t%d\t%s\tpush%s\n", name, run.id, run.status, run.created, run.updated, run.conclusion, run.attempt, run.sha, strings.Repeat("\t", 8))
		}
	}
	jobs := writeRecords(t, records, pagedReply(world), runs)
	days := map[string]*bytes.Buffer{}
	for _, run := range runs {
		day := run.created[:len(time.DateOnly)]
		if days[day] == nil {
			days[day] = &bytes.Buffer{}
		}
		for n := 1; ; n++ {
			lines, ok := jobs[heldAttempt{run.id, n}]
			if !ok {
				break
			}
			if len(lines) == 0 {
				fmt.Fprintf(days[day], "%d\t%d\t-\tnone\n", run.id, n)
			}
			for _, line := range lines {
				var job struct {
					ID         int64  `json:"id"`
					Status     string `json:"status"`
					Name       string `json:"name"`
					Started    string `json:"started_at"`
					Completed  string `json:"completed_at"`
					Conclusion string `json:"conclusion"`
				}
				if err := json.Unmarshal(line, &job); err != nil {
					t.Fatal(err)
				}
				fmt.Fprintf(days[day], "%d\t%d\t%d\t%s\t%s\t%s\tubuntu-24.04\trunner-0001\trunner-group-0001\t%s\t%s\n", run.id, n, job.ID, job.Status, job.Started, job.Completed, job.Conclusion, job.Name)
			}
		}
	}
	first, last := time.Date(2026, 9, 27, 0, 0, 0, 0, time.UTC), time.Unix(end, 0).UTC().AddDate(0, 0, -1)
	for day, id := first, int64(900000); !day.After(last); day = day.AddDate(0, 0, 1) {
		name := day.Format(time.DateOnly)
		if days[name] != nil && days[name].Len() > 0 {
			continue
		}
		id++
		rows.WriteString(runRow("repo-other", id, day.Add(12*time.Hour).Format(time.RFC3339), "success", 1))
		days[name] = bytes.NewBufferString(fmt.Sprintf("%d\t1\t-\tnone\n", id))
	}
	writeTestFile(t, filepath.Join(state, "owner"), []byte(owner+"\n"))
	writeTestFile(t, filepath.Join(state, "listed.tsv"), []byte(listed.String()))
	writeTestFile(t, filepath.Join(state, "runs.tsv"), []byte(rows.String()))
	for day, lines := range days {
		writeTestFile(t, filepath.Join(state, "jobs", day+".tsv"), lines.Bytes())
	}
	return state, records
}

func editTSV(t *testing.T, dir, name string, edit func(cols []string)) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		t.Fatal(err)
	}
	var out []byte
	for line := range strings.Lines(string(raw)) {
		cols := strings.Split(strings.TrimSuffix(line, "\n"), "\t")
		edit(cols)
		out = append(out, strings.Join(cols, "\t")+"\n"...)
	}
	writeTestFile(t, filepath.Join(dir, name), out)
}

func stamp(t time.Time) string { return t.UTC().Format(time.RFC3339) }

// coveredWorld is one repository whose run list spans two pages and whose runs exercise every
// Actions read: a run with a job, a run with none, a run of 150 jobs over two pages, and a run of
// three attempts whose second ran no job; and one repository without a run.
func coveredWorld() []synthRepo {
	start := time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC)
	var runs []synthRun
	for i := range 120 {
		created := start.Add(time.Duration(i) * time.Minute)
		run := synthRun{id: int64(4000 + i), attempt: 1, created: stamp(created), started: stamp(created.Add(10 * time.Second)), updated: stamp(created.Add(5 * time.Minute)), status: "completed", sha: "sha-4000"}
		if i%2 == 0 {
			run.jobs = []synthJob{{int64(40000 + i), 1, stamp(created.Add(time.Second)), stamp(created.Add(20 * time.Second)), stamp(created.Add(4 * time.Minute)), "success"}}
		}
		runs = append(runs, run)
	}
	wide := synthRun{id: 302, attempt: 1, created: "2026-12-04T08:00:00Z", started: "2026-12-04T08:00:10Z", updated: "2026-12-04T09:00:00Z", status: "completed", sha: "sha-302"}
	for i := range 150 {
		wide.jobs = append(wide.jobs, synthJob{int64(50000 + i), 1, "2026-12-04T08:00:05Z", "2026-12-04T08:01:00Z", "2026-12-04T08:30:00Z", "success"})
	}
	rerun := synthRun{id: 301, attempt: 3, created: "2026-12-05T10:00:00Z", started: "2026-12-05T12:00:00Z", updated: "2026-12-05T12:30:00Z", status: "completed", sha: "sha-301",
		jobs: []synthJob{
			{3011, 1, "2026-12-05T10:00:05Z", "2026-12-05T10:01:00Z", "2026-12-05T10:20:00Z", "failure"},
			{3012, 1, "2026-12-05T10:00:05Z", "2026-12-05T10:01:00Z", "2026-12-05T10:02:00Z", "success"},
			{3013, 3, "2026-12-05T12:00:05Z", "2026-12-05T12:01:00Z", "2026-12-05T12:20:00Z", "success"},
		},
		attempts: map[int]synthAttempt{1: {"2026-12-05T10:00:01Z", "2026-12-05T10:30:00Z", "completed"}, 2: {"2026-12-05T11:00:00Z", "2026-12-05T11:00:05Z", "completed"}}}
	return []synthRepo{{name: "owner-a/repo-0001", runs: append(runs, wide, rerun)}, {name: "owner-a/repo-0003"}}
}

// actionsReads is each Actions read a collection sent to GitHub, sorted.
func actionsReads(r *actionsStateRig) []string {
	var reads []string
	for _, call := range r.engineRig.calls {
		if strings.Contains(call, "/actions/") {
			reads = append(reads, call)
		}
	}
	slices.Sort(reads)
	return reads
}

func runListOf(repo string) func(string) bool {
	return func(call string) bool { return strings.HasPrefix(call, "repos/"+repo+"/actions/runs?") }
}

func jobsOf(run int64) func(string) bool {
	return func(call string) bool { return strings.Contains(call, fmt.Sprintf("/actions/runs/%d/jobs?", run)) }
}

func attemptOf(run int64, attempt int) func(string) bool {
	return func(call string) bool {
		return strings.HasSuffix(call, fmt.Sprintf("/actions/runs/%d/attempts/%d", run, attempt))
	}
}

func anyOf(reads ...func(string) bool) func(string) bool {
	return func(call string) bool {
		return slices.ContainsFunc(reads, func(read func(string) bool) bool { return read(call) })
	}
}

// earlierAttemptRead matches the read of one earlier attempt of a run, which GitHub answers.
func earlierAttemptRead(call string) bool {
	parts := strings.Split(call, "/")
	return len(parts) == 8 && parts[3] == "actions" && parts[4] == "runs" && parts[6] == "attempts"
}

// runListWithRuns matches a run list of world whose range holds a run, which GitHub answers.
func runListWithRuns(world []synthRepo) func(string) bool {
	return func(call string) bool {
		u, err := url.Parse("/" + call)
		if err != nil || !strings.HasSuffix(u.Path, "/actions/runs") {
			return false
		}
		bounds := strings.Split(u.Query().Get("created"), "..")
		if len(bounds) != 2 {
			return false
		}
		from, err1 := time.Parse(time.RFC3339, bounds[0])
		to, err2 := time.Parse(time.RFC3339, bounds[1])
		parts := strings.Split(strings.Trim(u.Path, "/"), "/")
		if err1 != nil || err2 != nil || len(parts) < 3 {
			return false
		}
		for _, repo := range world {
			if repo.name != parts[1]+"/"+parts[2] {
				continue
			}
			for _, run := range repo.runs {
				if created, err := time.Parse(time.RFC3339, run.created); err == nil && !created.Before(from) && !created.After(to) {
					return true
				}
			}
		}
		return false
	}
}

// assertReachGitHub collects world without the Actions history and through it, and holds the
// second to send GitHub exactly the Actions reads of the first that reach matches, that list a
// range holding a run or that read an earlier attempt, to answer every other from the history, and
// to the same results.
func assertReachGitHub(t *testing.T, world []synthRepo, state, records string, reach func(string) bool) (github, stored *actionsStateRig) {
	t.Helper()
	github = actionsStateCollection(t, world, "owner-a", nil)
	stored = actionsStateCollection(t, world, "owner-a", openActionsHistory(t, state, records))
	listsRuns := runListWithRuns(world)
	var fromHistory, reached []string
	named := 0
	for _, call := range actionsReads(github) {
		switch {
		case reach != nil && reach(call):
			reached = append(reached, call)
			named++
		case listsRuns(call) || earlierAttemptRead(call):
			reached = append(reached, call)
		default:
			fromHistory = append(fromHistory, call)
		}
	}
	if reach != nil && named == 0 {
		t.Fatal("the collection made none of the reads the case leaves to GitHub")
	}
	if got := actionsReads(stored); !slices.Equal(got, reached) {
		t.Fatalf("Actions reads that reached GitHub through the history:\n  %s\nwant\n  %s", strings.Join(got, "\n  "), strings.Join(reached, "\n  "))
	}
	assertServed(t, github, stored, fromHistory)
	assertSameResults(t, github, stored)
	return github, stored
}

func TestActionsRecordsAnswerEveryJobsReadOfACoveredWindow(t *testing.T) {
	t.Parallel()
	world := coveredWorld()
	state, records := writeActionsHistory(t, world, "owner-a")
	// Attempts the cache held before it kept records have a no-job line and no records.
	for _, run := range []string{"4001", "4003"} {
		if err := os.Remove(filepath.Join(records, "repo-0001", "2026-12-03", "jobs", run, "1.jsonl")); err != nil {
			t.Fatal(err)
		}
	}
	github, _ := assertReachGitHub(t, world, state, records, nil)
	reads := actionsReads(github)
	for name, read := range map[string]func(string) bool{
		"a jobs list's second page":     func(c string) bool { return jobsOf(302)(c) && strings.Contains(c, "&page=2&") },
		"an attempt's empty jobs list":  func(c string) bool { return strings.Contains(c, "/actions/runs/301/attempts/2/jobs?") },
		"a held attempt's jobs list":    func(c string) bool { return strings.Contains(c, "/actions/runs/4001/attempts/1/jobs?") },
		"an earlier attempt's read":     attemptOf(301, 2),
		"an empty run list":             runListOf("owner-a/repo-0003"),
		"a run list that holds its run": func(c string) bool { return runListWithRuns(world)(c) },
	} {
		if !slices.ContainsFunc(reads, read) {
			t.Errorf("the collection made no read of %s, so the case does not cover it", name)
		}
	}
}

// missingWorld holds a run of two attempts with jobs (201), a run with a job (202) and one
// without (203), a second repository's run (211) and a repository without a run.
func missingWorld() []synthRepo {
	return []synthRepo{
		{name: "owner-a/repo-0001", runs: []synthRun{
			{id: 201, attempt: 2, created: "2026-12-02T10:00:00Z", started: "2026-12-02T11:00:00Z", updated: "2026-12-02T11:30:00Z", status: "completed", sha: "sha-201",
				jobs: []synthJob{
					{2011, 1, "2026-12-02T10:00:05Z", "2026-12-02T10:01:00Z", "2026-12-02T10:20:00Z", "failure"},
					{2012, 2, "2026-12-02T11:00:05Z", "2026-12-02T11:01:00Z", "2026-12-02T11:20:00Z", "success"},
				},
				attempts: map[int]synthAttempt{1: {"2026-12-02T10:00:01Z", "2026-12-02T10:30:00Z", "completed"}}},
			{id: 202, attempt: 1, created: "2026-12-03T10:00:00Z", started: "2026-12-03T10:00:01Z", updated: "2026-12-03T10:10:00Z", status: "completed", sha: "sha-202",
				jobs: []synthJob{{2021, 1, "2026-12-03T10:00:05Z", "2026-12-03T10:01:00Z", "2026-12-03T10:09:00Z", "success"}}},
			{id: 203, attempt: 1, created: "2026-12-04T10:00:00Z", started: "2026-12-04T10:00:01Z", updated: "2026-12-04T10:00:05Z", status: "completed", sha: "sha-203"},
		}},
		{name: "owner-a/repo-0002", runs: []synthRun{
			{id: 211, attempt: 1, created: "2026-12-05T10:00:00Z", started: "2026-12-05T10:00:01Z", updated: "2026-12-05T10:10:00Z", status: "completed", sha: "sha-211",
				jobs: []synthJob{{2111, 1, "2026-12-05T10:00:05Z", "2026-12-05T10:01:00Z", "2026-12-05T10:09:00Z", "success"}}},
		}},
		{name: "owner-a/repo-0003"},
	}
}

func TestActionsRecordsLeaveEachMissingPieceToGitHub(t *testing.T) {
	t.Parallel()
	repo := "owner-a/repo-0001"
	remove := func(path ...string) func(*testing.T, string, string) {
		return func(t *testing.T, _, records string) {
			if err := os.RemoveAll(filepath.Join(append([]string{records}, path...)...)); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, row := range []struct {
		name  string
		world func([]synthRepo) []synthRepo
		cut   func(t *testing.T, state, records string)
		reach func(string) bool
	}{
		{name: "an attempt without its jobs object", cut: remove("repo-0001", "2026-12-02", "jobs", "201", "2.jsonl"), reach: jobsOf(201)},
		{name: "a jobs object shorter than its job lines", cut: func(t *testing.T, _, records string) {
			writeTestFile(t, filepath.Join(records, "repo-0001", "2026-12-02", "jobs", "201", "1.jsonl"), nil)
		}, reach: jobsOf(201)},
		// How filter=all lists an attempt's job that names another attempt is not known.
		{name: "an attempt's job that names another attempt", cut: func(t *testing.T, _, records string) {
			path := filepath.Join(records, "repo-0001", "2026-12-02", "jobs", "201", "2.jsonl")
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if moved := bytes.Replace(raw, []byte(`"run_attempt":2`), []byte(`"run_attempt":1`), 1); !bytes.Equal(moved, raw) {
				writeTestFile(t, path, moved)
				return
			}
			t.Fatalf("%s holds no job of attempt 2: %s", path, raw)
		}, reach: jobsOf(201)},
		{name: "a range past the span", cut: func(t *testing.T, state, _ string) {
			editTSV(t, state, "listed.tsv", func(cols []string) {
				if cols[0] == "repo-0003" {
					cols[2] = strconv.FormatInt(time.Date(2026, 12, 5, 0, 0, 0, 0, time.UTC).Unix(), 10)
				}
			})
		}, reach: runListOf("owner-a/repo-0003")},
		// A day with no job file breaks the run of days the loader keeps, so the span starts after
		// it and every run list of the discovery range goes to GitHub; the jobs and attempt reads,
		// which the records hold whole, do not.
		{name: "a day with no job file before the runs", cut: func(t *testing.T, state, _ string) {
			if err := os.Remove(filepath.Join(state, "jobs", "2026-12-01.tsv")); err != nil {
				t.Fatal(err)
			}
		}, reach: anyOf(runListOf(repo), runListOf("owner-a/repo-0002"), runListOf("owner-a/repo-0003"))},
		// Approval gives a run held for it its next attempt; the run's jobs read goes to GitHub as
		// without the records.
		{name: "a run held for approval", world: func(w []synthRepo) []synthRepo {
			w[0].runs = append(w[0].runs, synthRun{id: 205, attempt: 1, created: "2026-12-06T12:00:00Z", started: "2026-12-06T12:00:00Z", updated: "2026-12-06T12:00:05Z", status: "completed", conclusion: "action_required", sha: "sha-205"})
			return w
		}, reach: jobsOf(205)},
		// A run still going changes after the history's listing, and its current attempt has no
		// jobs object.
		{name: "a run still going", world: func(w []synthRepo) []synthRepo {
			w[0].runs = append(w[0].runs, synthRun{id: 204, attempt: 2, created: "2026-12-06T10:00:00Z", started: "2026-12-06T11:00:00Z", updated: "2026-12-06T11:05:00Z", status: "in_progress", sha: "sha-204",
				jobs: []synthJob{
					{2041, 1, "2026-12-06T10:00:05Z", "2026-12-06T10:01:00Z", "2026-12-06T10:20:00Z", "failure"},
					{2042, 2, "2026-12-06T11:00:05Z", "2026-12-06T11:01:00Z", "", ""},
				},
				attempts: map[int]synthAttempt{1: {"2026-12-06T10:00:01Z", "2026-12-06T10:30:00Z", "completed"}}})
			return w
		}, reach: jobsOf(204)},
		{name: "a record directory of another owner", cut: func(t *testing.T, _, records string) {
			other := missingWorld()
			for i := range other {
				other[i].name = strings.Replace(other[i].name, "owner-a/", "owner-b/", 1)
				for j := range other[i].runs {
					other[i].runs[j].id += 1000
					for k := range other[i].runs[j].jobs {
						other[i].runs[j].jobs[k].id += 10000
					}
				}
			}
			_, theirs := writeActionsHistory(t, other, "owner-b")
			if err := os.RemoveAll(records); err != nil {
				t.Fatal(err)
			}
			copyTree(t, theirs, records)
		}, reach: anyOf(runListOf(repo), runListOf("owner-a/repo-0002"), jobsOf(201), jobsOf(202), jobsOf(211), attemptOf(201, 1))},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			world := missingWorld()
			if row.world != nil {
				world = row.world(world)
			}
			state, records := writeActionsHistory(t, world, "owner-a")
			if row.cut != nil {
				row.cut(t, state, records)
			}
			assertReachGitHub(t, world, state, records, row.reach)
		})
	}
}

// rerunWorlds are one repository of 1,001 runs created a minute apart from 2026-12-01T00:00Z,
// before and after its first run, 7000, which ran one job, is re-run inside the window, at
// 2026-12-06T10:00Z, with one job more. A thousand runs and more make discovery split its range,
// and a minute apart no two of them share a second.
func rerunWorlds() (before, after []synthRepo) {
	start := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	var runs []synthRun
	for i := range 1001 {
		created := start.Add(time.Duration(i) * time.Minute)
		runs = append(runs, synthRun{id: int64(7000 + i), attempt: 1, created: stamp(created), started: stamp(created.Add(10 * time.Second)), updated: stamp(created.Add(5 * time.Minute)), status: "completed", sha: "sha-7000"})
	}
	runs[0].jobs = []synthJob{{70000, 1, "2026-12-01T00:00:05Z", "2026-12-01T00:00:10Z", "2026-12-01T00:04:00Z", "success"}}
	rerun := slices.Clone(runs)
	rerun[0].attempt, rerun[0].started, rerun[0].updated = 2, "2026-12-06T10:00:00Z", "2026-12-06T10:30:00Z"
	rerun[0].jobs = append(slices.Clone(runs[0].jobs), synthJob{70001, 2, "2026-12-06T10:00:05Z", "2026-12-06T10:00:10Z", "2026-12-06T10:20:00Z", "success"})
	rerun[0].attempts = map[int]synthAttempt{1: {"2026-12-01T00:00:10Z", "2026-12-01T00:05:00Z", "completed"}}
	return []synthRepo{{name: "owner-a/repo-0001", runs: runs}}, []synthRepo{{name: "owner-a/repo-0001", runs: rerun}}
}

// The loader reads a completed run again only while it lies inside its listing's overlap, so the
// history can hold run 7000 as it was before its re-run under a listing that ends at the window's
// end. A collection through that history counts the re-run as GitHub does; one through a history
// written after the re-run does too.
func TestActionsRecordsCountARunReRunAfterTheLoaderLastReadIt(t *testing.T) {
	t.Parallel()
	before, after := rerunWorlds()
	for name, written := range map[string][]synthRepo{"a history from before the re-run": before, "a history from after it": after} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			state, records := writeActionsHistory(t, written, "owner-a")
			github := actionsStateCollection(t, after, "owner-a", nil)
			stored := actionsStateCollection(t, after, "owner-a", openActionsHistory(t, state, records))
			assertSameResults(t, github, stored)
		})
	}
}

// A loader run that wrote a later attempt's records and did not save its cache leaves records of
// an attempt runs.tsv's line does not reach. When GitHub lists run 202 at that attempt, held for a
// maintainer's approval, runs.tsv's conclusion, which keeps such a run's jobs read on GitHub, is
// the earlier attempt's, so the jobs read goes to GitHub though the records hold each attempt.
func TestActionsRecordsLeaveAJobsReadOfAnAttemptRunsTSVDoesNotReachToGitHub(t *testing.T) {
	t.Parallel()
	state, records := writeActionsHistory(t, missingWorld(), "owner-a")
	world := missingWorld()
	run := &world[0].runs[1]
	run.attempt, run.started, run.updated, run.conclusion = 2, "2026-12-04T09:00:00Z", "2026-12-04T09:00:05Z", "action_required"
	run.attempts = map[int]synthAttempt{1: {"2026-12-03T10:00:01Z", "2026-12-03T10:10:00Z", "completed"}}
	writeRecords(t, records, pagedReply(world), []historyRun{{"owner-a/repo-0001", 202, run.created, 2, true}})
	if _, err := os.Stat(filepath.Join(records, "repo-0001", "2026-12-03", "jobs", "202", "2.jsonl")); err != nil {
		t.Fatalf("the records hold no jobs object of the attempt runs.tsv does not reach: %v", err)
	}
	assertReachGitHub(t, world, state, records, jobsOf(202))
}

// GitHub fills an attempt record's pull_requests, and its repository's description, when it
// answers the read, so a record the loader kept while a pull request was open differs from GitHub's
// answer once it closes. Run 201's attempt 1 record names a pull request GitHub's answer no longer
// names: the earlier attempt's read goes to GitHub, and the results are GitHub's.
func TestActionsRecordsLeaveAnEarlierAttemptReadToGitHub(t *testing.T) {
	t.Parallel()
	world := missingWorld()
	state, records := writeActionsHistory(t, world, "owner-a")
	path := filepath.Join(records, "repo-0001", "2026-12-02", "attempts", "201", "1.json")
	raw, err := os.ReadFile(path)
	if err != nil || !bytes.HasPrefix(raw, []byte("{")) {
		t.Fatalf("attempt 1 of run 201 has no record object: %v %s", err, raw)
	}
	writeTestFile(t, path, append([]byte(`{"pull_requests":[{"number":7}],`), raw[1:]...))
	assertReachGitHub(t, world, state, records, attemptOf(201, 1))
}

// A record file is read whole, so one larger than any attempt's jobs could make is refused by name
// before it is read: here run 202's one job, repeated past the bound.
func TestActionsRecordsRefuseARecordFileLargerThanTheBound(t *testing.T) {
	t.Parallel()
	state, records := writeActionsHistory(t, missingWorld(), "owner-a")
	path := filepath.Join(records, "repo-0001", "2026-12-03", "jobs", "202", "1.jsonl")
	line, err := os.ReadFile(path)
	if err != nil || len(line) == 0 {
		t.Fatalf("run 202's jobs object: %v %q", err, line)
	}
	writeTestFile(t, path, bytes.Repeat(line, maxRecordFile/len(line)+1))
	_, _, err = openActionsHistory(t, state, records).answer("owner-a/repo-0001", Request{Purpose: "jobs", RunID: 202, Page: 1}, 1)
	if err == nil || !strings.Contains(err.Error(), path) || !strings.Contains(err.Error(), strconv.Itoa(maxRecordFile)) {
		t.Fatalf("answer = %v, want a refusal naming %s and the bound", err, path)
	}
}

func TestActionsRecordsBuildAListOnceForAllItsPages(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name        string
		read, other Request
		attempts    int
		key         string
		total, rest int
	}{
		{"a jobs list", Request{Purpose: "jobs", RunID: 302}, Request{Purpose: "jobs", RunID: 4000}, 1, "jobs", 150, 50},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			state, records := writeActionsHistory(t, coveredWorld(), "owner-a")
			h := openActionsHistory(t, state, records)
			q := row.read
			q.Page = 1
			if _, held, err := h.answer("owner-a/repo-0001", q, row.attempts); !held || err != nil {
				t.Fatalf("the history did not answer page 1: %v", err)
			}
			// Without the files, a later page can come only from the list page 1 built.
			if err := os.RemoveAll(records); err != nil {
				t.Fatal(err)
			}
			q.Page = 2
			a, held, err := h.answer("owner-a/repo-0001", q, row.attempts)
			var body map[string]json.RawMessage
			var rows []json.RawMessage
			if !held || err != nil || json.Unmarshal(a.Body, &body) != nil || json.Unmarshal(body[row.key], &rows) != nil || string(body["total_count"]) != strconv.Itoa(row.total) || len(rows) != row.rest {
				t.Fatalf("page 2: held %t, %v, %d of %s records, want %d of %d", held, err, len(rows), body["total_count"], row.rest, row.total)
			}
			other := row.other
			other.Page = 1
			if _, held, err := h.answer("owner-a/repo-0001", other, row.attempts); held || err != nil {
				t.Fatalf("the history answered another list from the list it built: held %t, %v", held, err)
			}
		})
	}
}

func TestActionsRecordsRefuseARecordOutsideTheFormat(t *testing.T) {
	t.Parallel()
	jobs := Request{Purpose: "jobs", RunID: 202, Page: 1}
	replace := func(content []byte) func(*testing.T, string, []byte) []byte {
		return func(*testing.T, string, []byte) []byte { return content }
	}
	swap := func(old, new string) func(*testing.T, string, []byte) []byte {
		return func(t *testing.T, _ string, raw []byte) []byte {
			if !bytes.Contains(raw, []byte(old)) {
				t.Fatalf("the record holds no %s: %s", old, raw)
			}
			return bytes.ReplaceAll(raw, []byte(old), []byte(new))
		}
	}
	for _, row := range []struct {
		name, path string
		edit       func(t *testing.T, records string, raw []byte) []byte
		q          Request
		attempts   int
	}{
		{"a job record cut short", "repo-0001/2026-12-03/jobs/202/1.jsonl", replace([]byte("{\"id\":2021,\n")), jobs, 1},
		{"a job record of another repository's run", "repo-0001/2026-12-03/jobs/202/1.jsonl", swap("/repos/owner-a/repo-0001/actions/runs/202", "/repos/owner-a/repo-0002/actions/runs/202"), jobs, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			state, records := writeActionsHistory(t, missingWorld(), "owner-a")
			path := filepath.Join(records, row.path)
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			writeTestFile(t, path, row.edit(t, records, raw))
			_, _, err = openActionsHistory(t, state, records).answer("owner-a/repo-0001", row.q, row.attempts)
			if err == nil || !strings.Contains(err.Error(), path) {
				t.Fatalf("answer = %v, want a refusal naming %s", err, path)
			}
		})
	}
}
