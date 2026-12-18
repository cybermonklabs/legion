package main

import (
	"archive/zip"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"io/fs"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	gh "github.com/sjawhar/legion/tools/bazelci/github"
)

// fakeGitHub answers the reads collect makes: the repository's artifacts by name, an artifact's
// archive, a run, one of its attempts and its jobs, a run's artifacts and the commits of main.
// onZip, when set, sees each archive download first, and answers a server fault in its place
// where it returns true.
type fakeGitHub struct {
	t         *testing.T
	mu        sync.Mutex
	artifacts []gh.Artifact
	zips      map[int64][]byte
	runs      map[int64]gh.Run
	commits   []string
	requests  []string
	onZip     func(id int64) bool
}

func (f *fakeGitHub) add(id int64, name string, run int64, created time.Time, fork bool, files map[string][]byte) {
	a := gh.Artifact{ID: id, Name: name, CreatedAt: created, ExpiresAt: created.Add(90 * 24 * time.Hour), Digest: "sha256:" + strings.Repeat("d", 64)}
	a.WorkflowRun.ID, a.WorkflowRun.RepositoryID, a.WorkflowRun.HeadRepositoryID = run, 7, 7
	a.WorkflowRun.HeadSHA, a.WorkflowRun.HeadBranch = f.runs[run].HeadSHA, f.runs[run].HeadBranch
	if fork {
		a.WorkflowRun.HeadRepositoryID = 8
	}
	if files != nil {
		var buf bytes.Buffer
		w := zip.NewWriter(&buf)
		for _, name := range slices.Sorted(maps.Keys(files)) {
			fw, err := w.Create(name)
			if err != nil {
				f.t.Fatal(err)
			}
			fw.Write(files[name])
		}
		if err := w.Close(); err != nil {
			f.t.Fatal(err)
		}
		f.zips[id] = buf.Bytes()
		a.SizeInBytes = int64(buf.Len())
	}
	f.artifacts = append(f.artifacts, a)
}

// zips are the archive downloads the server answered, in order.
func (f *fakeGitHub) downloads() []int64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	var ids []int64
	for _, r := range f.requests {
		if rest, ok := strings.CutPrefix(r, "/repos/o/r/actions/artifacts/"); ok {
			id, _ := strconv.ParseInt(strings.TrimSuffix(strings.Split(rest, "?")[0], "/zip"), 10, 64)
			ids = append(ids, id)
		}
	}
	return ids
}

func (f *fakeGitHub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.requests = append(f.requests, r.URL.Path+"?"+r.URL.RawQuery)
	f.mu.Unlock()
	q := r.URL.Query()
	path := strings.TrimPrefix(r.URL.Path, "/repos/o/r")
	page, _ := strconv.Atoi(q.Get("page"))
	size, _ := strconv.Atoi(q.Get("per_page"))
	if page == 0 {
		page = 1
	}
	if size == 0 {
		size = 30
	}
	paged := func(list []gh.Artifact) {
		slices.SortFunc(list, func(a, b gh.Artifact) int { return cmp.Or(b.CreatedAt.Compare(a.CreatedAt), cmp.Compare(b.ID, a.ID)) })
		lo, hi := min((page-1)*size, len(list)), min(page*size, len(list))
		json.NewEncoder(w).Encode(map[string]any{"total_count": len(list), "artifacts": list[lo:hi]})
	}
	parts := strings.Split(strings.Trim(path, "/"), "/")
	switch {
	case path == "/actions/artifacts":
		var list []gh.Artifact
		for _, a := range f.artifacts {
			if a.Name == q.Get("name") {
				list = append(list, a)
			}
		}
		paged(list)
	case len(parts) == 4 && parts[1] == "artifacts" && parts[3] == "zip":
		id, _ := strconv.ParseInt(parts[2], 10, 64)
		if f.onZip != nil && f.onZip(id) {
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
			return
		}
		w.Write(f.zips[id])
	case len(parts) >= 3 && parts[1] == "runs":
		id, _ := strconv.ParseInt(parts[2], 10, 64)
		run, ok := f.runs[id]
		if !ok {
			http.NotFound(w, r)
			return
		}
		switch {
		case len(parts) == 3, len(parts) == 5 && parts[3] == "attempts":
			json.NewEncoder(w).Encode(run)
		case len(parts) == 4 && parts[3] == "artifacts":
			var list []gh.Artifact
			for _, a := range f.artifacts {
				if a.WorkflowRun.ID == id {
					list = append(list, a)
				}
			}
			paged(list)
		case len(parts) == 6 && parts[5] == "jobs":
			json.NewEncoder(w).Encode(map[string]any{"total_count": 0, "jobs": []gh.Job{}})
		default:
			f.t.Errorf("an unexpected request %s", r.URL)
			http.NotFound(w, r)
		}
	case path == "/commits":
		var list []map[string]string
		if page == 1 {
			for _, sha := range f.commits {
				list = append(list, map[string]string{"sha": sha})
			}
		}
		json.NewEncoder(w).Encode(list)
	default:
		f.t.Errorf("an unexpected request %s", r.URL)
		http.NotFound(w, r)
	}
}

func ghRun(id int64, event, branch, head, conclusion string, created time.Time) gh.Run {
	return gh.Run{ID: id, RunAttempt: 1, Path: workflowCI, Event: event, HeadBranch: branch, HeadSHA: head, Status: "completed", Conclusion: conclusion, CreatedAt: created,
		Repository: gh.Repository{ID: 7, FullName: repo}, HeadRepository: &gh.Repository{ID: 7, FullName: repo}}
}

// reportFiles is the archive of a run's ci-results-1 report that holds rows.
func reportFiles(t *testing.T, run gh.Run, rows ...sourceRow) map[string][]byte {
	t.Helper()
	id := runIdentity{ID: run.ID, Attempt: 1, Repository: repo, HeadRepository: repo, HeadSHA: run.HeadSHA, HeadBranch: run.HeadBranch, Event: run.Event, Workflow: workflowCI}
	var buf bytes.Buffer
	for _, r := range rows {
		r.Run = id
		json.NewEncoder(&buf).Encode(r)
	}
	report, err := json.Marshal(resultReport{Schema: reportSchema, Run: id, Sources: []reportSource{}, Unread: []unreadSource{}})
	if err != nil {
		t.Fatal(err)
	}
	return map[string][]byte{reportFile: report, rowsFile: buf.Bytes(), "metadata.json": []byte("{}")}
}

// treeFiles are the regular files under dir, each named prefix and its path under dir.
func treeFiles(t *testing.T, dir, prefix string) map[string][]byte {
	t.Helper()
	files := map[string][]byte{}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return err
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, p)
		files[prefix+filepath.ToSlash(rel)] = data
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

// dailyFiles is the archive of an earlier reading on main that holds one complete interval, whose
// rows its one report published an hour before the interval's end.
func dailyFiles(t *testing.T, until time.Time, rows ...sourceRow) map[string][]byte {
	t.Helper()
	iv := newInterval(repo, until.Add(-24*time.Hour), until)
	iv.Catalog.Discovery = true
	a := gh.Artifact{ID: 900, Name: "ci-results-1", CreatedAt: until.Add(-time.Hour)}
	id := identityOf(a)
	iv.Catalog.add(catalogSource{ID: sourceID(kindReport, a.ID), Kind: kindReport, Run: 8, Attempt: 1, Artifact: &a})
	iv.Record.Reports = append(iv.Record.Reports, id)
	for _, r := range rows {
		r.Report = &id
		iv.Rows = append(iv.Rows, r)
	}
	dir := t.TempDir()
	if err := writeInterval(dir, &iv); err != nil {
		t.Fatal(err)
	}
	files := treeFiles(t, dir, collectionDir+"/"+intervalsDir+"/"+stamp(until)+"/")
	files["reading/"+flakyFile] = []byte("{}")
	return files
}

func newFake(t *testing.T) (*fakeGitHub, *gh.Client) {
	t.Helper()
	f := &fakeGitHub{t: t, zips: map[int64][]byte{}, runs: map[int64]gh.Run{}, commits: []string{onMain}}
	server := httptest.NewServer(f)
	t.Cleanup(server.Close)
	return f, gh.NewClient(server.URL, "o/r", "")
}

func collectInto(t *testing.T, ctx context.Context, client *gh.Client, runs []int64) (collection, collectionRecord, string) {
	t.Helper()
	out := t.TempDir()
	if _, err := newCollector(client, repo, t.TempDir()).collect(ctx, collectionRecord{Until: cutoff}, runs, out); err != nil {
		t.Fatal(err)
	}
	c, rec, err := loadCollection(out)
	if err != nil {
		t.Fatal(err)
	}
	return c, rec, out
}

func byStamp(c collection) map[string]loadedInterval {
	m := map[string]loadedInterval{}
	for _, iv := range c.Intervals {
		m[stamp(iv.Record.Until)] = iv
	}
	return m
}

func TestCollectReadsTheNewIntervalTakesEarlierOutputsAndNamesWhatItCouldNotRead(t *testing.T) {
	t.Parallel()
	f, client := newFake(t)
	day := 24 * time.Hour
	f.runs[1] = ghRun(1, "merge_group", "gh-readonly-queue/main/pr-1", offMain, "failure", cutoff.Add(-15*time.Hour))
	f.runs[2] = ghRun(2, "pull_request", "feature", offMain, "success", cutoff.Add(-2*day-14*time.Hour))
	f.runs[3] = ghRun(3, "pull_request", "feature", offMain, "success", cutoff.Add(-13*time.Hour))
	f.runs[4] = ghRun(4, "merge_group", "gh-readonly-queue/main/pr-4", offMain, "success", cutoff.Add(-time.Hour))
	f.runs[5] = ghRun(5, "merge_group", "gh-readonly-queue/main/pr-5", offMain, "failure", cutoff.Add(-12*time.Hour))
	f.runs[7] = ghRun(7, "workflow_dispatch", "scratch/x", offMain, "failure", cutoff.Add(-10*time.Hour))
	f.runs[8] = ghRun(8, "schedule", "main", onMain, "success", cutoff.Add(-day-5*time.Hour))
	failed := mk("//:t", keyA, "FAILED", 1)
	servedKey := mk("//:t", keyA, "PASSED", 1, served)
	prServed := mk("//:t", keyA, "PASSED", 2, served)
	passed := mk("//:t", keyA, "PASSED", 2)
	f.add(501, "ci-results-1", 1, cutoff.Add(-14*time.Hour), false, reportFiles(t, f.runs[1], failed, servedKey))
	f.add(502, "ci-results-1", 2, cutoff.Add(-2*day-13*time.Hour), false, reportFiles(t, f.runs[2], passed, prServed))
	f.add(503, "ci-results-1", 3, cutoff.Add(-12*time.Hour), true, reportFiles(t, f.runs[3], mk("//:t", keyA, "PASSED", 3)))
	f.add(504, "ci-results-1", 4, cutoff.Add(30*time.Minute), false, reportFiles(t, f.runs[4]))
	for _, leg := range []struct {
		run     int64
		created time.Duration
	}{{1, -15 * time.Hour}, {4, -5 * time.Minute}, {5, -12 * time.Hour}, {7, -10 * time.Hour}} {
		f.add(700+leg.run, "bazel-bep-test-arm64-1", leg.run, cutoff.Add(leg.created), false, nil)
	}
	f.add(601, earlierName, 8, cutoff.Add(-day+90*time.Minute), false, dailyFiles(t, cutoff.Add(-day), mk("//:u", keyB, "PASSED", 8, at(1))))
	c, rec, _ := collectInto(t, context.Background(), client, nil)
	if !slices.Equal(rec.Own, []string{stamp(cutoff), stamp(cutoff.Add(-2 * day))}) || !slices.Equal(c.Commits, []string{onMain}) || len(c.Intervals) != readingDays || rec.Complete {
		t.Fatalf("own %v, commits %v, %d intervals, complete %v; want the new interval and the one of three days before read, main's commit, seven intervals and incomplete",
			rec.Own, c.Commits, len(c.Intervals), rec.Complete)
	}
	if faults := collectionFaults(c, rec); len(faults) != 0 {
		t.Fatalf("the collection's faults: %v", faults)
	}
	got := byStamp(c)
	newest := got[stamp(cutoff)]
	if len(newest.Rows) != 2 || newest.Rows[0].Report == nil || newest.Rows[0].Report.ID != 501 || newest.Record.Complete {
		t.Errorf("the new interval: %d rows, complete %v; want run 1's failure and its key row, from report 501, and incomplete", len(newest.Rows), newest.Record.Complete)
	}
	var sources []string
	for _, s := range newest.Catalog.Sources {
		sources = append(sources, s.ID)
	}
	if want := []string{"report:501", "run:5", "run:7", "leg:705"}; !slices.Equal(sources, want) {
		t.Errorf("the new interval's catalog %v, want %v: not the fork's report 503, not run 4, whose report came after its leg", sources, want)
	}
	if len(newest.Record.Unread) != 1 || newest.Record.Unread[0].Source != "leg:705" || newest.Record.Unread[0].Final {
		t.Errorf("unread %+v, want run 5's leg, which it could not read yet", newest.Record.Unread)
	}
	if len(newest.Record.Runs) != 2 || !strings.Contains(newest.Record.Runs[1].Outcome, "not of the reading's population") {
		t.Errorf("runs %+v, want run 5 read from its legs and run 7 outside the population", newest.Record.Runs)
	}
	if prior := got[stamp(cutoff.Add(-day))]; len(prior.Rows) != 1 || prior.Rows[0].Target != "//:u" || prior.Record.Origin != 8 {
		t.Errorf("the interval a day before: %+v, want the earlier reading's one row, from its run 8", prior.Record)
	}
	if recovered := got[stamp(cutoff.Add(-2*day))]; len(recovered.Rows) != 1 || !recovered.Rows[0].Executed() || !recovered.Record.Complete {
		t.Errorf("the recovered interval: %+v, want run 2's executed pass alone, and not its served pull-request row", recovered.Rows)
	}
	for k := 3; k < readingDays; k++ {
		if iv := got[stamp(cutoff.Add(-time.Duration(k)*day))]; !iv.Record.BeforeProducer || len(iv.Rows) != 0 {
			t.Errorf("the interval of %d days before: %+v, want one before the first report", k, iv.Record)
		}
	}
	a := analyzeCollection(c, dailyWindow)
	if len(a.Flaky.Tests) != 1 || len(a.Confirmed.Entries) != 0 || a.Complete {
		t.Errorf("analysis: tests %+v, entries %+v, complete %v; want //:t named, no entry (run 1's head is no commit of main) and incomplete", a.Flaky.Tests, a.Confirmed.Entries, a.Complete)
	}
}

func TestARunWithoutItsReportIsReadFromItsLegArtifacts(t *testing.T) {
	t.Parallel()
	f, client := newFake(t)
	legs, _ := legsFixture(t)
	f.runs[1] = ghRun(1, "merge_group", "gh-readonly-queue/main/pr-1", offMain, "success", cutoff.Add(-30*time.Hour))
	f.runs[6] = ghRun(6, "pull_request", "feature", offMain, "cancelled", cutoff.Add(-11*time.Hour))
	f.runs[9] = ghRun(9, "merge_group", "gh-readonly-queue/main/pr-9", offMain, "failure", cutoff.Add(-9*time.Hour))
	f.add(501, "ci-results-1", 1, cutoff.Add(-29*time.Hour), false, reportFiles(t, f.runs[1]))
	f.add(706, "bazel-bep-test-arm64-1", 6, cutoff.Add(-10*time.Hour), false, treeFiles(t, filepath.Join(legs, "bazel-bep-test-arm64-1"), ""))
	f.add(709, "bazel-bep-test-arm64-1", 9, cutoff.Add(-8*time.Hour), false, treeFiles(t, filepath.Join(legs, "bazel-bep-test-arm64-1"), ""))
	corrupt := reportFiles(t, f.runs[9])
	corrupt[reportFile] = []byte(`{"schema": 1, "extra": true}`)
	f.add(509, "ci-results-1", 9, cutoff.Add(-7*time.Hour), false, corrupt)
	c, rec, _ := collectInto(t, context.Background(), client, nil)
	newest := byStamp(c)[stamp(cutoff)]
	if faults := collectionFaults(c, rec); len(faults) != 0 {
		t.Fatalf("the collection's faults: %v", faults)
	}
	runs := map[int64]int{}
	for _, r := range newest.Rows {
		if r.Report != nil || r.Target != "//:flaky_test" {
			t.Errorf("a row %+v, want only flaky_test read from leg artifacts", r)
		}
		runs[r.Run.ID]++
	}
	if runs[6] != 2 || runs[9] != 2 || !newest.Record.Complete {
		t.Errorf("rows by run %v, complete %v; want both attempts of flaky_test from the cancelled run 6's leg and from run 9's, whose report is corrupt", runs, newest.Record.Complete)
	}
	corruptUnread := slices.IndexFunc(newest.Record.Unread, func(u unreadSource) bool { return u.Source == "report:509" })
	if corruptUnread < 0 || !newest.Record.Unread[corruptUnread].Final || !strings.Contains(newest.Record.Unread[corruptUnread].Reason, "originals") {
		t.Errorf("unread %+v, want report 509 named, its legs read in its place", newest.Record.Unread)
	}
	a := analyzeCollection(c, dailyWindow)
	if len(a.Flaky.Tests) != 1 || a.Flaky.Tests[0].Target != "//:flaky_test" || a.Flaky.Tests[0].InputKey != goldenFlaky {
		t.Errorf("tests %+v, want flaky_test at its key", a.Flaky.Tests)
	}
}

func TestAReadingCutAtItsDeadlinePublishesItsProgressAndTheNextReadsOnlyWhatItLeft(t *testing.T) {
	t.Parallel()
	f, client := newFake(t)
	for id := int64(1); id <= 3; id++ {
		f.runs[id] = ghRun(id, "merge_group", "gh-readonly-queue/main/pr-1", offMain, "failure", cutoff.Add(-20*time.Hour))
		f.add(500+id, "ci-results-1", id, cutoff.Add(-time.Duration(20-id)*time.Hour), false, reportFiles(t, f.runs[id], mk("//:t", keyA, "FAILED", id)))
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	// The deadline passes while report 502 downloads: its download fails, and 501 is never asked.
	f.onZip = func(id int64) bool {
		if id == 502 {
			cancel()
			return true
		}
		return false
	}
	c, rec, out := collectInto(t, ctx, client, nil)
	newest := byStamp(c)[stamp(cutoff)]
	if rec.Complete || newest.Record.Complete || len(newest.Record.Reports) != 1 || newest.Record.Reports[0].ID != 503 {
		t.Fatalf("a cut reading: complete %v, reports %+v; want report 503 read, and incomplete", rec.Complete, newest.Record.Reports)
	}
	var left []string
	for _, u := range newest.Record.Unread {
		if !u.Final && strings.HasPrefix(u.Source, "report:") {
			left = append(left, u.Source)
		}
	}
	if slices.Sort(left); !slices.Equal(left, []string{"report:501", "report:502"}) {
		t.Errorf("unread %+v, want reports 501 and 502 named unread", newest.Record.Unread)
	}
	// The next reading of the same cutoff finds that progress as an earlier reading's artifact.
	f.runs[40] = ghRun(40, "workflow_dispatch", "main", onMain, "failure", cutoff.Add(2*time.Hour))
	f.add(640, earlierName, 40, cutoff.Add(3*time.Hour), false, treeFiles(t, out, collectionDir+"/"))
	f.onZip = nil
	before := len(f.downloads())
	c, rec, _ = collectInto(t, context.Background(), client, nil)
	newest = byStamp(c)[stamp(cutoff)]
	reread := f.downloads()[before:]
	slices.Sort(reread)
	if !slices.Equal(reread, []int64{501, 502, 640}) || !newest.Record.Complete || len(newest.Rows) != 3 {
		t.Errorf("the next reading downloaded %v, complete %v, %d rows; want the earlier reading and reports 501 and 502 alone, then all three rows", reread, newest.Record.Complete, len(newest.Rows))
	}
	if faults := collectionFaults(c, rec); len(faults) != 0 {
		t.Errorf("the resumed collection's faults: %v", faults)
	}
}

func TestAReRunAttemptCollectsNothing(t *testing.T) {
	t.Setenv("GITHUB_REPOSITORY", repo)
	t.Setenv("GITHUB_RUN_ID", "40")
	t.Setenv("GITHUB_RUN_ATTEMPT", "2")
	t.Setenv("GITHUB_API_URL", "http://127.0.0.1:1")
	out := t.TempDir()
	status, err := collectCommand(context.Background(), []string{"--until", cutoff.Format(time.RFC3339), "--out", out})
	if status != 1 || err != nil {
		t.Fatalf("collect of attempt 2: status %d, %v; want 1", status, err)
	}
	_, rec, err := loadCollection(out)
	if err != nil {
		t.Fatal(err)
	}
	if rec.Complete || len(rec.Problems) != 1 || !strings.Contains(rec.Problems[0], "dispatch .github/workflows/ci-test-daily.yaml on main") {
		t.Errorf("collection %+v, want an incomplete refusal naming a new dispatch", rec)
	}
}

func TestCollectOfNamedRunsReadsTheirReportsAlone(t *testing.T) {
	t.Parallel()
	f, client := newFake(t)
	f.runs[1] = ghRun(1, "workflow_dispatch", "scratch/drill", offMain, "failure", cutoff.Add(-40*24*time.Hour))
	retry := mk("//:t", keyA, "PASSED", 1, func(r *sourceRow) { r.Result.Attempt = 2 })
	f.add(501, "ci-results-1", 1, cutoff.Add(-40*24*time.Hour), false, reportFiles(t, f.runs[1], mk("//:t", keyA, "FAILED", 1), retry))
	c, rec, _ := collectInto(t, context.Background(), client, []int64{1})
	if !c.Diagnostic || len(c.Intervals) != 1 || len(c.Intervals[0].Rows) != 2 || !slices.Equal(rec.Own, []string{stamp(cutoff)}) {
		t.Fatalf("a diagnosis: %+v, want run 1's two rows in one interval", c)
	}
	if a := analyzeCollection(c, dailyWindow); len(a.Flaky.Tests) != 1 || !a.Complete {
		t.Errorf("a diagnosis: tests %+v, problems %v; want //:t named and the diagnosis complete", a.Flaky.Tests, a.Problems)
	}
}

func TestAssembleMakesACollectionOfReportsOffline(t *testing.T) {
	t.Parallel()
	legs, meta := legsFixture(t)
	report := t.TempDir()
	if err := writeReport(legs, meta, report); err != nil {
		t.Fatal(err)
	}
	out := t.TempDir()
	if err := assemble(cutoff, repo, []string{onMain}, []publishedReport{{dir: report, published: cutoff.Add(-time.Hour)}}, out); err != nil {
		t.Fatal(err)
	}
	c, rec, err := loadCollection(out)
	if err != nil {
		t.Fatal(err)
	}
	if faults := collectionFaults(c, rec); len(faults) != 0 {
		t.Fatalf("the assembled collection's faults: %v", faults)
	}
	a := analyzeCollection(c, dailyWindow)
	if len(a.Flaky.Tests) != 1 || a.Flaky.Tests[0].Target != "//:flaky_test" || a.Flaky.Tests[0].InputKey != goldenFlaky {
		t.Errorf("the legs' fixture: tests %+v, want flaky_test named at its key", a.Flaky.Tests)
	}
}

func TestCollectReadsRecordedAnswersAsItReadsGitHub(t *testing.T) {
	t.Parallel()
	f := &fakeGitHub{t: t, zips: map[int64][]byte{}, runs: map[int64]gh.Run{}, commits: []string{onMain}}
	recorded := t.TempDir()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		answer := httptest.NewRecorder()
		f.ServeHTTP(answer, r)
		path := r.URL.EscapedPath()
		if r.URL.RawQuery != "" {
			path += "?" + r.URL.RawQuery
		}
		if answer.Code == http.StatusOK {
			if err := os.WriteFile(gh.ReplayName(recorded, path), answer.Body.Bytes(), 0o644); err != nil {
				t.Error(err)
			}
		}
		w.WriteHeader(answer.Code)
		w.Write(answer.Body.Bytes())
	}))
	t.Cleanup(server.Close)
	f.runs[1] = ghRun(1, "merge_group", "gh-readonly-queue/main/pr-1", offMain, "failure", cutoff.Add(-15*time.Hour))
	f.runs[2] = ghRun(2, "merge_group", "gh-readonly-queue/main/pr-2", offMain, "success", cutoff.Add(-14*time.Hour))
	f.add(501, "ci-results-1", 1, cutoff.Add(-14*time.Hour), false, reportFiles(t, f.runs[1], mk("//:t", keyA, "FAILED", 1)))
	f.add(502, "ci-results-1", 2, cutoff.Add(-13*time.Hour), false, reportFiles(t, f.runs[2], mk("//:t", keyA, "PASSED", 2)))
	_, _, live := collectInto(t, context.Background(), gh.NewClient(server.URL, "o/r", ""), nil)
	_, rec, replayed := collectInto(t, context.Background(), gh.NewReplayClient(recorded, "o/r"), nil)
	read := func(dir string) []byte {
		data, err := os.ReadFile(filepath.Join(dir, intervalsDir, stamp(cutoff), rowsFile))
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	if !rec.Complete || !bytes.Equal(read(live), read(replayed)) {
		t.Errorf("the replayed reading: complete %v; want it complete and its rows the live reading's", rec.Complete)
	}
	// A recording that lacks a page of a listing stops discovery: the reading is incomplete.
	if err := os.Remove(gh.ReplayName(recorded, "/repos/o/r/actions/artifacts?name=ci-results-2&per_page=100&page=1")); err != nil {
		t.Fatal(err)
	}
	c, rec, _ := collectInto(t, context.Background(), gh.NewReplayClient(recorded, "o/r"), nil)
	newest := byStamp(c)[stamp(cutoff)]
	if rec.Complete || newest.Catalog.Discovery || !slices.ContainsFunc(newest.Record.Unread, func(u unreadSource) bool { return u.Source == discoverySource }) {
		t.Errorf("a recording without a listing's page: complete %v, discovery %v, unread %+v; want discovery stopped and the reading incomplete", rec.Complete, newest.Catalog.Discovery, newest.Record.Unread)
	}
}

func TestAMergedReportIsReadOnePartPerLeg(t *testing.T) {
	t.Parallel()
	f, client := newFake(t)
	f.runs[1] = ghRun(1, "merge_group", "gh-readonly-queue/main/pr-1", offMain, "failure", cutoff.Add(-15*time.Hour))
	merged := map[string][]byte{}
	// Attempt 2's merge holds the leg that attempt 2 ran again and the leg it kept from attempt 1.
	otherLeg := func(r *sourceRow) {
		r.Artifact.ID, r.Artifact.Name, r.Invocation.UUID, r.Job.Token = 12, "bazel-bep-test-arm64-2", "uuid-leg-2", "test-arm64-2"
	}
	for leg, row := range map[string]sourceRow{"ci-rows-test-arm64-1/": mk("//:t", keyA, "FAILED", 1), "ci-rows-test-arm64-2/": mk("//:t", keyA, "PASSED", 1, otherLeg)} {
		for name, data := range reportFiles(t, f.runs[1], row) {
			merged[leg+name] = data
		}
	}
	f.add(501, "ci-results-1", 1, cutoff.Add(-14*time.Hour-30*time.Minute), false, reportFiles(t, f.runs[1]))
	f.add(502, "ci-results-2", 1, cutoff.Add(-14*time.Hour), false, merged)
	c, rec, _ := collectInto(t, context.Background(), client, nil)
	if newest := byStamp(c)[stamp(cutoff)]; len(newest.Rows) != 2 || !newest.Record.Complete || len(collectionFaults(c, rec)) != 0 {
		t.Errorf("the merged report: %d rows, complete %v, faults %v; want both legs' rows", len(newest.Rows), newest.Record.Complete, collectionFaults(c, rec))
	}
	if a := analyzeCollection(c, dailyWindow); len(a.Flaky.Tests) != 1 {
		t.Errorf("tests %+v, want //:t named from its two legs", a.Flaky.Tests)
	}
}
