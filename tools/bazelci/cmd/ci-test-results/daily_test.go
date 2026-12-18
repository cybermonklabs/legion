package main

import (
	"archive/zip"
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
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

// producedFrom is the producer's start that the collect tests read with: days 3 to 6 before the
// cutoff are before it.
var producedFrom = cutoff.Add(-3 * 24 * time.Hour)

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

// add lists an artifact of the run, its archive holding files (none where files is nil), and its
// digest the archive's.
func (f *fakeGitHub) add(id int64, name string, run int64, created time.Time, fork bool, files map[string][]byte) gh.Artifact {
	a := gh.Artifact{ID: id, Name: name, CreatedAt: created, ExpiresAt: created.Add(90 * 24 * time.Hour)}
	a.WorkflowRun.ID, a.WorkflowRun.RepositoryID, a.WorkflowRun.HeadRepositoryID = run, 7, 7
	a.WorkflowRun.HeadSHA, a.WorkflowRun.HeadBranch = f.runs[run].HeadSHA, f.runs[run].HeadBranch
	if fork {
		a.WorkflowRun.HeadRepositoryID = 8
	}
	var data []byte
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
		data = buf.Bytes()
	}
	sum := sha256.Sum256(data)
	f.zips[id], a.SizeInBytes, a.Digest = data, int64(len(data)), "sha256:"+hex.EncodeToString(sum[:])
	f.artifacts = append(f.artifacts, a)
	return a
}

// report lists run's report ci-results-<attempt>, published at created, holding rows as rows of
// that attempt with a source for each of their leg artifacts, and lists each leg, with no
// archive, an hour before, unless the fake lists it already.
func (f *fakeGitHub) report(id int64, attempt int, run int64, created time.Time, rows ...sourceRow) gh.Artifact {
	for _, r := range rows {
		if !slices.ContainsFunc(f.artifacts, func(a gh.Artifact) bool { return a.ID == r.Artifact.ID }) {
			f.add(r.Artifact.ID, r.Artifact.Name, run, created.Add(-time.Hour), false, nil)
		}
	}
	return f.add(id, reportPrefix+strconv.Itoa(attempt), run, created, false, reportFiles(f.t, f.runs[run], attempt, rows...))
}

// downloads are the archive downloads the server answered, in order.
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

// identity is the run identity a report of run's attempt names.
func identity(run gh.Run, attempt int) runIdentity {
	return runIdentity{ID: run.ID, Attempt: attempt, Repository: repo, HeadRepository: repo, HeadSHA: run.HeadSHA, HeadBranch: run.HeadBranch, Event: run.Event, Workflow: workflowCI}
}

// reportFiles is the archive of a report of run's attempt that holds rows, each of that attempt,
// and declares a source for each leg artifact of theirs, with its job and invocations.
func reportFiles(t *testing.T, run gh.Run, attempt int, rows ...sourceRow) map[string][]byte {
	t.Helper()
	id := identity(run, attempt)
	report := resultReport{Schema: reportSchema, Run: id, Sources: []reportSource{}, Unread: []unreadSource{}}
	var buf bytes.Buffer
	for _, r := range rows {
		r.Run = id
		json.NewEncoder(&buf).Encode(r)
		i := slices.IndexFunc(report.Sources, func(s reportSource) bool { return s.Artifact.ID == r.Artifact.ID })
		if i < 0 {
			report.Sources = append(report.Sources, reportSource{Artifact: r.Artifact, Job: r.Job})
			i = len(report.Sources) - 1
		}
		if !slices.ContainsFunc(report.Sources[i].Invocations, func(v invocationIdentity) bool { return v.UUID == r.Invocation.UUID && v.Run == r.Invocation.Run }) {
			report.Sources[i].Invocations = append(report.Sources[i].Invocations, r.Invocation)
		}
	}
	data, err := json.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	return map[string][]byte{reportFile: data, rowsFile: buf.Bytes()}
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
	co := newCollector(client, repo, t.TempDir())
	co.producer = producedFrom
	if _, err := co.collect(ctx, collectionRecord{Until: cutoff}, runs, out); err != nil {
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

func newest(c collection) loadedInterval { return byStamp(c)[stamp(cutoff)] }

func sourceIDs(iv loadedInterval) []string {
	var ids []string
	for _, s := range iv.Catalog.Sources {
		ids = append(ids, s.ID)
	}
	return ids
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
	f.report(501, 1, 1, cutoff.Add(-14*time.Hour), mk("//:t", keyA, "FAILED", 1), mk("//:t", keyA, "PASSED", 1, served))
	f.report(502, 1, 2, cutoff.Add(-2*day-13*time.Hour), mk("//:t", keyA, "PASSED", 2), mk("//:t", keyA, "PASSED", 2, served, func(r *sourceRow) { r.Result.Shard = 2 }))
	f.add(503, "ci-results-1", 3, cutoff.Add(-12*time.Hour), true, reportFiles(t, f.runs[3], 1, mk("//:t", keyA, "PASSED", 3)))
	f.add(504, "ci-results-1", 4, cutoff.Add(30*time.Minute), false, reportFiles(t, f.runs[4], 1))
	f.add(704, "bazel-bep-test-arm64-1", 4, cutoff.Add(-5*time.Minute), false, nil)
	f.add(705, "bazel-bep-test-arm64-1", 5, cutoff.Add(-12*time.Hour), false, nil)
	f.add(707, "bazel-bep-test-arm64-1", 7, cutoff.Add(-10*time.Hour), false, nil)
	f.add(601, earlierName, 8, cutoff.Add(-day+90*time.Minute), false, dailyFiles(t, cutoff.Add(-day), mk("//:u", keyB, "PASSED", 8, at(1))))
	c, rec, _ := collectInto(t, context.Background(), client, nil)
	if !slices.Equal(rec.Own, []string{stamp(cutoff), stamp(cutoff.Add(-2 * day))}) || !slices.Equal(c.Commits, []string{onMain}) || len(c.Intervals) != readingDays || rec.Complete {
		t.Fatalf("own %v, commits %v, %d intervals, complete %v; want the new interval and the one of two days before read, main's commit, seven intervals and incomplete",
			rec.Own, c.Commits, len(c.Intervals), rec.Complete)
	}
	if faults := collectionFaults(c, rec); len(faults) != 0 {
		t.Fatalf("the collection's faults: %v", faults)
	}
	got := byStamp(c)
	iv := got[stamp(cutoff)]
	if len(iv.Rows) != 2 || iv.Rows[0].Report == nil || iv.Rows[0].Report.ID != 501 || !iv.Rows[0].Artifact.CreatedAt.Equal(cutoff.Add(-15*time.Hour)) || iv.Record.Complete {
		t.Errorf("the new interval: %d rows, complete %v; want run 1's failure and its key row from report 501, aged by their leg, and incomplete", len(iv.Rows), iv.Record.Complete)
	}
	if want := []string{"run:1", "run:4", "run:5", "run:7", "report:501", "leg:705"}; !slices.Equal(sourceIDs(iv), want) {
		t.Errorf("the new interval's catalog %v, want %v: not the fork's report 503, not run 4's leg, whose report came after it", sourceIDs(iv), want)
	}
	if len(iv.Record.Unread) != 1 || iv.Record.Unread[0].Source != "leg:705" || iv.Record.Unread[0].Final {
		t.Errorf("unread %+v, want run 5's leg, which it could not read yet", iv.Record.Unread)
	}
	if prior := got[stamp(cutoff.Add(-day))]; len(prior.Rows) != 1 || prior.Rows[0].Target != "//:u" || prior.Record.Origin != 8 {
		t.Errorf("the interval a day before: %+v, want the earlier reading's one row, from its run 8", prior.Record)
	}
	if read := got[stamp(cutoff.Add(-2*day))]; len(read.Rows) != 2 || !read.Record.Complete {
		t.Errorf("the interval of two days before: %d rows, complete %v; want run 2's executed pass and its served row, a pull request's", len(read.Rows), read.Record.Complete)
	}
	for k := 3; k < readingDays; k++ {
		if iv := got[stamp(cutoff.Add(-time.Duration(k)*day))]; !iv.Record.BeforeProducer || len(iv.Rows) != 0 {
			t.Errorf("the interval of %d days before: %+v, want one before the producer", k, iv.Record)
		}
	}
	a := analyzeCollection(c, dailyWindow)
	if len(a.Flaky.Tests) != 1 || len(a.Confirmed.Entries) != 0 || a.Complete {
		t.Errorf("analysis: tests %+v, entries %+v, complete %v; want //:t named, no entry (no head is a commit of main) and incomplete", a.Flaky.Tests, a.Confirmed.Entries, a.Complete)
	}
}

func TestAPullRequestsServedRowBindsMainsKey(t *testing.T) {
	t.Parallel()
	f, client := newFake(t)
	f.runs[1] = ghRun(1, "merge_group", "gh-readonly-queue/main/pr-1", offMain, "failure", cutoff.Add(-15*time.Hour))
	f.runs[2] = ghRun(2, "merge_group", "gh-readonly-queue/main/pr-2", offMain, "success", cutoff.Add(-14*time.Hour))
	f.runs[3] = ghRun(3, "pull_request", "feature", onMain, "success", cutoff.Add(-13*time.Hour))
	f.report(501, 1, 1, cutoff.Add(-14*time.Hour), mk("//:t", keyA, "FAILED", 1))
	f.report(502, 1, 2, cutoff.Add(-13*time.Hour), mk("//:t", keyA, "PASSED", 2))
	f.report(503, 1, 3, cutoff.Add(-12*time.Hour), mk("//:t", keyA, "PASSED", 3, served))
	c, _, _ := collectInto(t, context.Background(), client, nil)
	a := analyzeCollection(c, dailyWindow)
	if len(a.Confirmed.Entries) != 1 || a.Confirmed.Entries[0].KeyRow.RunID != 3 {
		t.Errorf("entries %+v, want //:t confirmed, its key bound to main by the pull request's served row", a.Confirmed.Entries)
	}
}

func TestARepublishedLegKeepsItsOwnAge(t *testing.T) {
	t.Parallel()
	f, client := newFake(t)
	f.runs[1] = ghRun(1, "merge_group", "gh-readonly-queue/main/pr-1", offMain, "failure", cutoff.Add(-31*time.Hour))
	f.runs[1] = func(r gh.Run) gh.Run { r.RunAttempt = 2; return r }(f.runs[1])
	f.runs[2] = ghRun(2, "merge_group", "gh-readonly-queue/main/pr-2", offMain, "success", cutoff.Add(-3*time.Hour))
	failed := mk("//:t", keyA, "FAILED", 1)
	f.add(failed.Artifact.ID, failed.Artifact.Name, 1, cutoff.Add(-30*time.Hour), false, nil)
	f.report(501, 1, 1, cutoff.Add(-29*time.Hour), failed)
	// Attempt 2 re-ran another leg; its merge holds the failed leg of attempt 1 again.
	f.report(502, 2, 1, cutoff.Add(-2*time.Hour), failed)
	f.report(503, 1, 2, cutoff.Add(-2*time.Hour), mk("//:t", keyA, "PASSED", 2))
	c, _, _ := collectInto(t, context.Background(), client, nil)
	if got := named(analyzeCollection(c, dailyWindow)); len(got) != 0 {
		t.Errorf("named %v, want nothing: the failure's leg was published 30 hours before the cutoff, whatever report holds it", got)
	}
}

func TestAReportIsHeldToGitHubsAPIAndItsSourceInventory(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		plant func(f *fakeGitHub, files map[string][]byte)
		want  string
	}{
		"another-event": {func(f *fakeGitHub, files map[string][]byte) {
			rewrite(f.t, files, func(r *resultReport) { r.Run.Event = "workflow_dispatch" })
		}, "GitHub's API names run 1"},
		"rows-and-no-source": {func(f *fakeGitHub, files map[string][]byte) {
			rewrite(f.t, files, func(r *resultReport) { r.Sources = []reportSource{} })
		}, "declares no source"},
		"a-row-of-an-undeclared-leg": {func(f *fakeGitHub, files map[string][]byte) {
			rewrite(f.t, files, func(r *resultReport) { r.Sources[0].Artifact.ID = 99 })
		}, "is not an artifact of its run"},
		"another-digest": {func(f *fakeGitHub, files map[string][]byte) {
			rewrite(f.t, files, func(r *resultReport) { r.Sources[0].Artifact.Digest = "sha256:" + strings.Repeat("0", 64) })
		}, "in GitHub's API"},
		"another-job": {func(f *fakeGitHub, files map[string][]byte) {
			rewrite(f.t, files, func(r *resultReport) { r.Sources[0].Job.Token = "test-arm64-9" })
		}, "its source declares"},
		"an-undeclared-invocation": {func(f *fakeGitHub, files map[string][]byte) {
			rewrite(f.t, files, func(r *resultReport) { r.Sources[0].Invocations[0].UUID = "another" })
		}, "which its source"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f, client := newFake(t)
			f.runs[1] = ghRun(1, "merge_group", "gh-readonly-queue/main/pr-1", offMain, "failure", cutoff.Add(-15*time.Hour))
			row := mk("//:t", keyA, "FAILED", 1)
			f.add(row.Artifact.ID, row.Artifact.Name, 1, cutoff.Add(-15*time.Hour), false, nil)
			files := reportFiles(t, f.runs[1], 1, row)
			c.plant(f, files)
			f.add(501, "ci-results-1", 1, cutoff.Add(-14*time.Hour), false, files)
			col, _, _ := collectInto(t, context.Background(), client, nil)
			iv := newest(col)
			if len(iv.Record.Reports) != 0 || len(iv.Record.Superseded) != 1 || !strings.Contains(iv.Record.Superseded[0].Reason, c.want) ||
				!slices.Contains(sourceIDs(iv), "leg:11") || len(iv.Rows) != 0 || iv.Record.Complete {
				t.Errorf("reports %v, superseded %+v, catalog %v, %d rows; want the report set aside naming %q, its leg 11 read from its original, and the interval incomplete",
					iv.Record.Reports, iv.Record.Superseded, sourceIDs(iv), len(iv.Rows), c.want)
			}
		})
	}
	// A leg published before the report that the report does not declare is read from its original.
	f, client := newFake(t)
	f.runs[1] = ghRun(1, "merge_group", "gh-readonly-queue/main/pr-1", offMain, "failure", cutoff.Add(-15*time.Hour))
	f.add(12, "bazel-bep-test-arm64-2", 1, cutoff.Add(-15*time.Hour), false, nil)
	f.report(501, 1, 1, cutoff.Add(-14*time.Hour), mk("//:t", keyA, "FAILED", 1))
	iv := newest(func() collection { c, _, _ := collectInto(t, context.Background(), client, nil); return c }())
	if len(iv.Record.Reports) != 1 || !slices.Contains(sourceIDs(iv), "leg:12") || iv.Record.Complete {
		t.Errorf("reports %v, catalog %v; want report 501 read and its undeclared leg 12 cataloged to read", iv.Record.Reports, sourceIDs(iv))
	}
}

// rewrite changes the report.json of a report's files.
func rewrite(t *testing.T, files map[string][]byte, change func(*resultReport)) {
	t.Helper()
	var r resultReport
	if err := json.Unmarshal(files[reportFile], &r); err != nil {
		t.Fatal(err)
	}
	change(&r)
	data, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	files[reportFile] = data
}

func TestALaterAttemptsReportIsFoundInItsRunsArtifacts(t *testing.T) {
	t.Parallel()
	f, client := newFake(t)
	f.runs[1] = ghRun(1, "merge_group", "gh-readonly-queue/main/pr-1", offMain, "failure", cutoff.Add(-30*time.Hour))
	f.runs[1] = func(r gh.Run) gh.Run { r.RunAttempt = 6; return r }(f.runs[1])
	failed := mk("//:t", keyA, "FAILED", 1, func(r *sourceRow) { r.Run.Attempt = 6 })
	f.report(506, 6, 1, cutoff.Add(-2*time.Hour), failed)
	iv := newest(func() collection { c, _, _ := collectInto(t, context.Background(), client, nil); return c }())
	if len(iv.Record.Reports) != 1 || iv.Record.Reports[0].ID != 506 || len(iv.Rows) != 1 {
		t.Errorf("reports %v, %d rows; want attempt 6's report and its row", iv.Record.Reports, len(iv.Rows))
	}
}

func TestARunReRunWithoutItsFirstLegsIsFound(t *testing.T) {
	t.Parallel()
	f, client := newFake(t)
	f.runs[1] = ghRun(1, "merge_group", "gh-readonly-queue/main/pr-1", offMain, "failure", cutoff.Add(-22*time.Hour))
	f.runs[1] = func(r gh.Run) gh.Run { r.RunAttempt = 2; return r }(f.runs[1])
	f.report(501, 1, 1, cutoff.Add(-20*time.Hour), mk("//:t", keyA, "FAILED", 1))
	// Attempt 2 re-ran leg 2 alone and its merge published no report.
	f.add(13, "bazel-bep-test-arm64-2", 1, cutoff.Add(-2*time.Hour), false, nil)
	iv := newest(func() collection { c, _, _ := collectInto(t, context.Background(), client, nil); return c }())
	if !slices.Contains(sourceIDs(iv), "leg:13") || iv.Record.Complete {
		t.Errorf("catalog %v; want attempt 2's leg 13 cataloged to read from its original", sourceIDs(iv))
	}
}

func TestARunWithoutItsReportIsReadFromItsLegArtifactsWhateverItsAge(t *testing.T) {
	t.Parallel()
	f, client := newFake(t)
	legs, _ := legsFixture(t)
	// Run 6 was made 30 days before the cutoff; its re-run published a leg in the interval.
	f.runs[6] = ghRun(6, "pull_request", "feature", offMain, "cancelled", cutoff.Add(-30*24*time.Hour))
	f.runs[9] = ghRun(9, "merge_group", "gh-readonly-queue/main/pr-9", offMain, "failure", cutoff.Add(-9*time.Hour))
	f.runs[10] = ghRun(10, "merge_group", "gh-readonly-queue/main/pr-10", offMain, "failure", cutoff.Add(-8*time.Hour))
	f.add(706, "bazel-bep-test-arm64-1", 6, cutoff.Add(-10*time.Hour), false, treeFiles(t, filepath.Join(legs, "bazel-bep-test-arm64-1"), ""))
	f.add(709, "bazel-bep-test-arm64-1", 9, cutoff.Add(-8*time.Hour), false, treeFiles(t, filepath.Join(legs, "bazel-bep-test-arm64-1"), ""))
	corrupt := reportFiles(t, f.runs[9], 1)
	corrupt[reportFile] = []byte(`{"schema": 1, "extra": true}`)
	f.add(509, "ci-results-1", 9, cutoff.Add(-7*time.Hour), false, corrupt)
	// Run 10's leg holds build events and no compact log: made without the producer.
	f.add(710, "bazel-bep-test-x86_64-2", 10, cutoff.Add(-7*time.Hour), false, treeFiles(t, filepath.Join(legs, "bazel-bep-test-x86_64-2"), ""))
	c, rec, _ := collectInto(t, context.Background(), client, nil)
	iv := newest(c)
	if faults := collectionFaults(c, rec); len(faults) != 0 {
		t.Fatalf("the collection's faults: %v", faults)
	}
	runs := map[int64]int{}
	for _, r := range iv.Rows {
		if r.Report != nil || r.Target != "//:flaky_test" {
			t.Errorf("a row %+v, want only flaky_test read from leg artifacts", r)
		}
		runs[r.Run.ID]++
	}
	if runs[6] != 2 || runs[9] != 2 || !iv.Record.Complete {
		t.Errorf("rows by run %v, complete %v, unread %+v; want both attempts of flaky_test from run 6's leg and from run 9's, whose report is corrupt",
			runs, iv.Record.Complete, iv.Record.Unread)
	}
	if len(iv.Record.Superseded) != 1 || iv.Record.Superseded[0].Artifact.ID != 509 {
		t.Errorf("superseded %+v, want report 509 set aside for its leg", iv.Record.Superseded)
	}
	if !slices.ContainsFunc(iv.Record.Runs, func(r resolvedRun) bool {
		return r.Run == 10 && strings.Contains(r.Outcome, "made without the producer")
	}) {
		t.Errorf("runs %+v, want run 10's leg resolved as made without the producer", iv.Record.Runs)
	}
	a := analyzeCollection(c, dailyWindow)
	if len(a.Flaky.Tests) != 1 || a.Flaky.Tests[0].Target != "//:flaky_test" || a.Flaky.Tests[0].InputKey != goldenFlaky {
		t.Errorf("tests %+v, want flaky_test at its key", a.Flaky.Tests)
	}
}

func TestADownloadWhoseDigestDiffersIsUnread(t *testing.T) {
	t.Parallel()
	f, client := newFake(t)
	f.runs[1] = ghRun(1, "merge_group", "gh-readonly-queue/main/pr-1", offMain, "failure", cutoff.Add(-15*time.Hour))
	f.report(501, 1, 1, cutoff.Add(-14*time.Hour), mk("//:t", keyA, "FAILED", 1))
	i := slices.IndexFunc(f.artifacts, func(a gh.Artifact) bool { return a.ID == 501 })
	f.artifacts[i].Digest = "sha256:" + strings.Repeat("0", 64)
	iv := newest(func() collection { c, _, _ := collectInto(t, context.Background(), client, nil); return c }())
	if len(iv.Rows) != 0 || len(iv.Record.Unread) != 1 || iv.Record.Unread[0].Source != "report:501" || !strings.Contains(iv.Record.Unread[0].Reason, "SHA-256") {
		t.Errorf("%d rows, unread %+v; want report 501 unread, naming its SHA-256", len(iv.Rows), iv.Record.Unread)
	}
}

func TestAReadingCutAtItsDeadlinePublishesItsProgressAndTheNextReadsOnlyWhatItLeft(t *testing.T) {
	t.Parallel()
	f, client := newFake(t)
	for id := int64(1); id <= 3; id++ {
		f.runs[id] = ghRun(id, "merge_group", "gh-readonly-queue/main/pr-1", offMain, "failure", cutoff.Add(-20*time.Hour))
		f.report(500+id, 1, id, cutoff.Add(-time.Duration(20-id)*time.Hour), mk("//:t", keyA, "FAILED", id))
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	// The deadline passes while report 502 downloads: its download fails, and 503 is never asked.
	f.onZip = func(id int64) bool {
		if id == 502 {
			cancel()
			return true
		}
		return false
	}
	c, rec, out := collectInto(t, ctx, client, nil)
	iv := newest(c)
	if rec.Complete || iv.Record.Complete || len(iv.Record.Reports) != 1 || iv.Record.Reports[0].ID != 501 {
		t.Fatalf("a cut reading: complete %v, reports %+v; want report 501 read, and incomplete", rec.Complete, iv.Record.Reports)
	}
	var left []string
	for _, u := range iv.Record.Unread {
		if !u.Final && strings.HasPrefix(u.Source, "report:") {
			left = append(left, u.Source)
		}
	}
	if slices.Sort(left); !slices.Equal(left, []string{"report:502", "report:503"}) {
		t.Errorf("unread %+v, want reports 502 and 503 named unread", iv.Record.Unread)
	}
	// The next reading of the same cutoff finds that progress as an earlier reading's artifact.
	f.runs[40] = ghRun(40, "workflow_dispatch", "main", onMain, "failure", cutoff.Add(2*time.Hour))
	f.add(640, earlierName, 40, cutoff.Add(3*time.Hour), false, treeFiles(t, out, collectionDir+"/"))
	f.onZip = nil
	before := len(f.downloads())
	c, rec, _ = collectInto(t, context.Background(), client, nil)
	iv = newest(c)
	reread := f.downloads()[before:]
	slices.Sort(reread)
	if !slices.Equal(reread, []int64{502, 503, 640}) || !iv.Record.Complete || len(iv.Rows) != 3 {
		t.Errorf("the next reading downloaded %v, complete %v, %d rows; want the earlier reading and reports 502 and 503 alone, then all three rows", reread, iv.Record.Complete, len(iv.Rows))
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
	f.report(501, 1, 1, cutoff.Add(-40*24*time.Hour), mk("//:t", keyA, "FAILED", 1), retry)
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
	out := assembled(t)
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
	f.report(501, 1, 1, cutoff.Add(-14*time.Hour), mk("//:t", keyA, "FAILED", 1))
	f.report(502, 1, 2, cutoff.Add(-13*time.Hour), mk("//:t", keyA, "PASSED", 2))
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
	iv := newest(c)
	if rec.Complete || iv.Catalog.Discovery || !slices.ContainsFunc(iv.Record.Unread, func(u unreadSource) bool { return u.Source == discoverySource }) {
		t.Errorf("a recording without a listing's page: complete %v, discovery %v, unread %+v; want discovery stopped and the reading incomplete", rec.Complete, iv.Catalog.Discovery, iv.Record.Unread)
	}
}

func TestAMergedReportIsReadOnePartPerLeg(t *testing.T) {
	t.Parallel()
	f, client := newFake(t)
	f.runs[1] = ghRun(1, "merge_group", "gh-readonly-queue/main/pr-1", offMain, "failure", cutoff.Add(-15*time.Hour))
	f.runs[1] = func(r gh.Run) gh.Run { r.RunAttempt = 2; return r }(f.runs[1])
	otherLeg := func(r *sourceRow) {
		r.Artifact.ID, r.Artifact.Name, r.Invocation.UUID, r.Job.Token = 12, "bazel-bep-test-arm64-2", "uuid-leg-2", "test-arm64-2"
	}
	failed, passed := mk("//:t", keyA, "FAILED", 1), mk("//:t", keyA, "PASSED", 1, otherLeg)
	f.report(501, 1, 1, cutoff.Add(-14*time.Hour-30*time.Minute), failed)
	f.add(12, "bazel-bep-test-arm64-2", 1, cutoff.Add(-14*time.Hour-10*time.Minute), false, nil)
	// Attempt 2's merge holds the leg it ran again and the leg it kept from attempt 1.
	merged := map[string][]byte{}
	for leg, files := range map[string]map[string][]byte{
		"ci-rows-test-arm64-1/": reportFiles(t, f.runs[1], 1, failed),
		"ci-rows-test-arm64-2/": reportFiles(t, f.runs[1], 2, func(r sourceRow) sourceRow { r.Run.Attempt = 2; return r }(passed)),
	} {
		for name, data := range files {
			merged[leg+name] = data
		}
	}
	f.add(502, "ci-results-2", 1, cutoff.Add(-14*time.Hour), false, merged)
	c, rec, _ := collectInto(t, context.Background(), client, nil)
	if iv := newest(c); len(iv.Rows) != 3 || !iv.Record.Complete || len(collectionFaults(c, rec)) != 0 {
		t.Errorf("the merged report: %d rows, complete %v, unread %+v, faults %v; want both reports' rows", len(iv.Rows), iv.Record.Complete, iv.Record.Unread, collectionFaults(c, rec))
	}
	if a := analyzeCollection(c, dailyWindow); len(a.Flaky.Tests) != 1 || a.Flaky.Tests[0].Failures != 1 {
		t.Errorf("tests %+v, want //:t named from its two legs, its failure counted once", a.Flaky.Tests)
	}
}
