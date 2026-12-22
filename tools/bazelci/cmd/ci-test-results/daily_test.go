package main

import (
	"archive/zip"
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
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
	"github.com/sjawhar/legion/tools/bazelci/results"
)

// producedFrom is the producer's start that the collect tests read with: days 3 to 6 before the
// cutoff are before it.
var producedFrom = cutoff.Add(-3 * 24 * time.Hour)

// fakeGitHub answers the reads collect makes: the repository's artifacts by name, an artifact's
// archive, a run, its artifacts, the jobs of all its attempts or of one, and the commits of main.
// It lists artifacts by id, newest first, as GitHub does. jobs holds each job by the id of the leg
// artifact it uploaded, which a later attempt may have replaced. onZip, when set, sees each archive
// download first, and answers a server fault in its place where it returns true; onList sees each
// listing by name, and answers 404 where it returns true. listExtra and jobsExtra add to the count
// of a name's listing and of a run's jobs, as a list cut short gives.
type fakeGitHub struct {
	t         *testing.T
	mu        sync.Mutex
	artifacts []gh.Artifact
	jobs      map[int64]gh.Job
	zips      map[int64][]byte
	runs      map[int64]gh.Run
	commits   []string
	requests  []string
	onZip     func(id int64) bool
	onList    func(name string) bool
	listExtra map[string]int
	jobsExtra map[int64]int
}

func newFakeGitHub(t *testing.T) *fakeGitHub {
	return &fakeGitHub{t: t, jobs: map[int64]gh.Job{}, zips: map[int64][]byte{}, runs: map[int64]gh.Run{}, commits: []string{onMain},
		listExtra: map[string]int{}, jobsExtra: map[int64]int{}}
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

// job lists the leg job of the run's attempt that uploads bazel-bep-<token> (key names it), whose
// ordinary step ended as ordinary says, on its runner from ten minutes before at to a minute after.
func (f *fakeGitHub) job(key int64, token string, run int64, attempt int, ordinary string, at time.Time) gh.Job {
	j := gh.Job{ID: 5000 + key, RunID: run, RunAttempt: attempt, HeadSHA: f.runs[run].HeadSHA, Name: jobName(token), Status: "completed", Conclusion: "failure",
		StartedAt: at.Add(-10 * time.Minute), CompletedAt: at.Add(time.Minute), RunnerName: fmt.Sprintf("runner-%d", key), Labels: []string{"ubuntu-24.04-arm"},
		Steps: []gh.Step{{Number: 1, Name: "Set up job", Status: "completed", Conclusion: "success"}, {Number: 2, Name: ordinaryStep, Status: "completed", Conclusion: ordinary}}}
	f.jobs[key] = j
	return j
}

// leg lists the leg artifact as add does, and the job of the run's attempt that uploaded it.
func (f *fakeGitHub) leg(id int64, name string, run int64, attempt int, created time.Time, files map[string][]byte) gh.Artifact {
	f.job(id, strings.TrimPrefix(name, legPrefix), run, attempt, "failure", created)
	return f.add(id, name, run, created, false, files)
}

// replace takes the artifact out of its run's listing, as a later attempt's artifact of its name
// does; the job that uploaded it stays.
func (f *fakeGitHub) replace(id int64) {
	f.artifacts = slices.DeleteFunc(f.artifacts, func(a gh.Artifact) bool { return a.ID == id })
}

// report lists run's report ci-results-<attempt>, published at created, holding rows as rows of
// that attempt, and lists each of their legs the fake has no job of yet, with no archive, an hour
// before, as that attempt's.
func (f *fakeGitHub) report(id int64, attempt int, run int64, created time.Time, rows ...sourceRow) gh.Artifact {
	for _, r := range rows {
		if _, ok := f.jobs[r.Artifact.ID]; !ok {
			f.leg(r.Artifact.ID, r.Artifact.Name, run, attempt, created.Add(-time.Hour), nil)
		}
	}
	return f.add(id, reportPrefix+strconv.Itoa(attempt), run, created, false, f.reportFiles(f.runs[run], attempt, rows...))
}

// reportFiles is the archive of a report of run's attempt that holds rows, each of that attempt,
// naming its leg as the fake lists it and the job the fake lists for its leg, and declares a source
// for each leg artifact of theirs, with its job and invocations.
func (f *fakeGitHub) reportFiles(run gh.Run, attempt int, rows ...sourceRow) map[string][]byte {
	f.t.Helper()
	id := identity(run, attempt)
	report := resultReport{Schema: reportSchema, Run: id, Sources: []reportSource{}, Unread: []unreadSource{}}
	var buf bytes.Buffer
	for _, r := range rows {
		r.Run = id
		if i := slices.IndexFunc(f.artifacts, func(a gh.Artifact) bool { return a.ID == r.Artifact.ID }); i >= 0 {
			r.Artifact = identityOf(f.artifacts[i])
		}
		if j, ok := f.jobs[r.Artifact.ID]; ok {
			r.Job = jobIdentity{Token: strings.TrimPrefix(r.Artifact.Name, legPrefix), ID: j.ID, Name: j.Name, RunnerName: j.RunnerName, Labels: j.Labels}
		}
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
		f.t.Fatal(err)
	}
	return map[string][]byte{reportFile: data, rowsFile: buf.Bytes()}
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
	w.Header().Set("X-RateLimit-Limit", "1000")
	w.Header().Set("X-RateLimit-Remaining", strconv.Itoa(1000-len(f.requests)))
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
	paged := func(list []gh.Artifact, extra int) {
		slices.SortFunc(list, func(a, b gh.Artifact) int { return cmp.Compare(b.ID, a.ID) })
		lo, hi := min((page-1)*size, len(list)), min(page*size, len(list))
		json.NewEncoder(w).Encode(map[string]any{"total_count": len(list) + extra, "artifacts": list[lo:hi]})
	}
	jobs := func(run int64, attempt int) {
		var list []gh.Job
		for _, j := range f.jobs {
			if j.RunID == run && (attempt == 0 || j.RunAttempt == attempt) {
				list = append(list, j)
			}
		}
		slices.SortFunc(list, func(a, b gh.Job) int { return cmp.Compare(a.ID, b.ID) })
		lo, hi := min((page-1)*size, len(list)), min(page*size, len(list))
		json.NewEncoder(w).Encode(map[string]any{"total_count": len(list) + f.jobsExtra[run], "jobs": list[lo:hi]})
	}
	parts := strings.Split(strings.Trim(path, "/"), "/")
	switch {
	case path == "/actions/artifacts":
		if f.onList != nil && f.onList(q.Get("name")) {
			http.NotFound(w, r)
			return
		}
		var list []gh.Artifact
		for _, a := range f.artifacts {
			if a.Name == q.Get("name") {
				list = append(list, a)
			}
		}
		paged(list, f.listExtra[q.Get("name")])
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
			paged(list, 0)
		case len(parts) == 4 && parts[3] == "jobs" && q.Get("filter") == "all":
			jobs(id, 0)
		case len(parts) == 6 && parts[5] == "jobs":
			attempt, _ := strconv.Atoi(parts[4])
			jobs(id, attempt)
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

// attempts is the run at its attempt n.
func attempts(run gh.Run, n int) gh.Run {
	run.RunAttempt = n
	return run
}

// identity is the run identity a report of run's attempt names.
func identity(run gh.Run, attempt int) runIdentity {
	return runIdentity{ID: run.ID, Attempt: attempt, Repository: repo, HeadRepository: repo, HeadSHA: run.HeadSHA, HeadBranch: run.HeadBranch, Event: run.Event, Workflow: workflowCI}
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

// legFiles is the archive of the legs fixture's leg artifact of that name.
func legFiles(t *testing.T, legs, name string) map[string][]byte {
	return treeFiles(t, filepath.Join(legs, name), "")
}

// dailyFiles is the archive of an earlier reading on main that holds one complete interval, whose
// rows its one report published an hour before the interval's end.
func dailyFiles(t *testing.T, until time.Time, rows ...sourceRow) map[string][]byte {
	t.Helper()
	iv := newInterval(repo, until.Add(-24*time.Hour), until)
	iv.Catalog.Discovery = true
	a := gh.Artifact{ID: 900, Name: "ci-results-1", CreatedAt: until.Add(-time.Hour)}
	id := identityOf(a)
	iv.Catalog.add(catalogSource{ID: sourceID(kindReport, a.ID), Kind: kindReport, Run: 8, Attempt: 1, Artifact: new(observeArtifact(&a))})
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
	f := newFakeGitHub(t)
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

func newestOf(t *testing.T, client *gh.Client) loadedInterval {
	t.Helper()
	c, rec, _ := collectInto(t, context.Background(), client, nil)
	if faults := collectionFaults(c, rec); len(faults) != 0 {
		t.Fatalf("the collection's faults: %v", faults)
	}
	return newest(c)
}

func sourceIDs(iv loadedInterval) []string {
	var ids []string
	for _, s := range iv.Catalog.Sources {
		ids = append(ids, s.ID)
	}
	return ids
}

// unreadIDs are the catalog sources the interval names unread, sorted.
func unreadIDs(iv loadedInterval) []string {
	var ids []string
	for _, u := range iv.Record.Unread {
		if u.Source != "" {
			ids = append(ids, u.Source)
		}
	}
	slices.Sort(ids)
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
	f.add(503, "ci-results-1", 3, cutoff.Add(-12*time.Hour), true, f.reportFiles(f.runs[3], 1, mk("//:t", keyA, "PASSED", 3)))
	// Run 4's leg came five minutes before the cutoff, and its report half an hour after it.
	f.leg(704, "bazel-bep-test-arm64-1", 4, 1, cutoff.Add(-5*time.Minute), nil)
	f.add(504, "ci-results-1", 4, cutoff.Add(30*time.Minute), false, f.reportFiles(f.runs[4], 1, mk("//:t", keyA, "PASSED", 4, func(r *sourceRow) { r.Artifact.ID = 704 })))
	f.leg(705, "bazel-bep-test-arm64-1", 5, 1, cutoff.Add(-12*time.Hour), nil)
	f.leg(707, "bazel-bep-test-arm64-1", 7, 1, cutoff.Add(-10*time.Hour), nil)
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
	// Discovery catalogs each source as a listing gives it, by id, newest first, with its run: not
	// the fork's report 503, nor run 4's report 504, published after the cutoff. Run 7's leg is
	// cataloged and not read: its run is outside the reading's population.
	if want := []string{"run:7", "leg:707", "run:5", "leg:705", "run:4", "leg:704", "run:1", "leg:11", "report:501"}; !slices.Equal(sourceIDs(iv), want) {
		t.Errorf("the new interval's catalog %v, want %v", sourceIDs(iv), want)
	}
	if want := []string{"leg:704", "leg:705"}; !slices.Equal(unreadIDs(iv), want) || slices.ContainsFunc(iv.Record.Unread, func(u unreadSource) bool { return u.Final }) {
		t.Errorf("unread %+v, want %v, which it could not read yet", iv.Record.Unread, want)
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

// legReport is the archive of the report the run's attempt publishes of its legs ids, as the
// producer makes it from their directories under legs, with the jobs the fake lists for them.
func (f *fakeGitHub) legReport(run gh.Run, attempt int, legs string, ids ...int64) map[string][]byte {
	f.t.Helper()
	meta := reportMetadata{Run: identity(run, attempt)}
	for _, id := range ids {
		meta.Artifacts = append(meta.Artifacts, f.artifacts[slices.IndexFunc(f.artifacts, func(a gh.Artifact) bool { return a.ID == id })])
		meta.Jobs = append(meta.Jobs, f.jobs[id])
	}
	report, rows, err := buildReport(legs, meta)
	if err != nil {
		f.t.Fatal(err)
	}
	data, err := json.Marshal(report)
	if err != nil {
		f.t.Fatal(err)
	}
	var buf bytes.Buffer
	for _, r := range rows {
		json.NewEncoder(&buf).Encode(r)
	}
	return map[string][]byte{reportFile: data, rowsFile: buf.Bytes()}
}

// A report published after midnight carries its rows into its own day's collection, while its leg
// is read from its original in the day the leg was published. The 7-day join keeps one copy of
// each row, aged by its leg.
func TestALateReportCarriesItsRowsIntoItsOwnDayAndTheJoinKeepsOneCopy(t *testing.T) {
	t.Parallel()
	f, client := newFake(t)
	legs, _ := legsFixture(t)
	midnight := cutoff.Add(-24 * time.Hour)
	f.runs[1] = ghRun(1, "merge_group", "gh-readonly-queue/main/pr-1", offMain, "failure", midnight.Add(-time.Hour))
	f.leg(11, "bazel-bep-test-arm64-1", 1, 1, midnight.Add(-5*time.Minute), legFiles(t, legs, "bazel-bep-test-arm64-1"))
	f.add(501, "ci-results-1", 1, midnight.Add(30*time.Minute), false, f.legReport(f.runs[1], 1, legs, 11))
	c, rec, _ := collectInto(t, context.Background(), client, nil)
	if faults := collectionFaults(c, rec); len(faults) != 0 || !rec.Complete {
		t.Fatalf("complete %v, faults %v; want a whole, complete collection", rec.Complete, faults)
	}
	got := byStamp(c)
	before, after := got[stamp(midnight)], got[stamp(cutoff)]
	if want := []string{"run:1", "leg:11"}; !slices.Equal(sourceIDs(before), want) || len(before.Rows) != 2 || slices.ContainsFunc(before.Rows, func(r sourceRow) bool { return r.Report != nil }) {
		t.Errorf("the day of the leg: catalog %v, %d rows; want %v and flaky_test's two attempts from the leg's original", sourceIDs(before), len(before.Rows), want)
	}
	if want := []string{"run:1", "report:501"}; !slices.Equal(sourceIDs(after), want) || len(after.Rows) != 2 ||
		slices.ContainsFunc(after.Rows, func(r sourceRow) bool { return r.Report == nil || !published(r).Equal(midnight.Add(-5*time.Minute)) }) {
		t.Errorf("the day of the report: catalog %v, %d rows; want %v and the same two rows from report 501, aged by their leg", sourceIDs(after), len(after.Rows), want)
	}
	a := analyzeCollection(c, window{hours: 48, days: readingDays})
	if len(a.Flaky.Tests) != 1 || a.Flaky.Tests[0].Target != "//:flaky_test" || a.Flaky.Tests[0].Failures != 1 || a.Flaky.Tests[0].Passes != 1 {
		t.Errorf("tests %+v, want flaky_test named once, from one copy of its failure and its pass", a.Flaky.Tests)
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
	f.runs[1] = attempts(ghRun(1, "merge_group", "gh-readonly-queue/main/pr-1", offMain, "failure", cutoff.Add(-31*time.Hour)), 2)
	f.runs[2] = ghRun(2, "merge_group", "gh-readonly-queue/main/pr-2", offMain, "success", cutoff.Add(-3*time.Hour))
	failed := mk("//:t", keyA, "FAILED", 1)
	f.leg(failed.Artifact.ID, failed.Artifact.Name, 1, 1, cutoff.Add(-30*time.Hour), nil)
	f.report(501, 1, 1, cutoff.Add(-29*time.Hour), failed)
	// Attempt 2 re-ran another leg; its merge holds attempt 1's part with the failed leg again.
	f.add(502, "ci-results-2", 1, cutoff.Add(-2*time.Hour), false, f.reportFiles(f.runs[1], 1, failed))
	f.report(503, 1, 2, cutoff.Add(-2*time.Hour), mk("//:t", keyA, "PASSED", 2))
	c, _, _ := collectInto(t, context.Background(), client, nil)
	if iv := newest(c); !slices.Equal(unreadIDs(iv), nil) || !slices.ContainsFunc(iv.Rows, func(r sourceRow) bool { return r.Report != nil && r.Report.ID == 502 }) {
		t.Fatalf("reports %v, unread %+v; want report 502 read", iv.Record.Reports, iv.Record.Unread)
	}
	if got := named(analyzeCollection(c, dailyWindow)); len(got) != 0 {
		t.Errorf("named %v, want nothing: the failure's leg was published 30 hours before the cutoff, whatever report holds it", got)
	}
}

// rewriteRows changes each row of a report's files.
func rewriteRows(t *testing.T, files map[string][]byte, change func(*sourceRow)) {
	t.Helper()
	rows, err := decodeRows(bytes.NewReader(files[rowsFile]))
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	for _, r := range rows {
		change(&r)
		json.NewEncoder(&buf).Encode(r)
	}
	files[rowsFile] = buf.Bytes()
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
		"the-token-of-another-leg": {func(f *fakeGitHub, files map[string][]byte) {
			rewrite(f.t, files, func(r *resultReport) { r.Sources[0].Job.Token = "test-arm64-9" })
			rewriteRows(f.t, files, func(r *sourceRow) { r.Job.Token = "test-arm64-9" })
		}, "its name gives"},
		"both-job-declarations": {func(f *fakeGitHub, files map[string][]byte) {
			rewrite(f.t, files, func(r *resultReport) { r.Sources[0].Job.ID = 999 })
			rewriteRows(f.t, files, func(r *sourceRow) { r.Job.ID = 999 })
		}, "GitHub's API does not name"},
		"the-job-of-another-attempt": {func(f *fakeGitHub, files map[string][]byte) {
			j := f.job(12, "test-arm64-1", 1, 2, "failure", cutoff.Add(-2*time.Hour))
			rewrite(f.t, files, func(r *resultReport) { r.Sources[0].Job.ID = j.ID })
			rewriteRows(f.t, files, func(r *sourceRow) { r.Job.ID = j.ID })
		}, "GitHub's API does not name"},
		"another-job-in-a-row": {func(f *fakeGitHub, files map[string][]byte) {
			rewriteRows(f.t, files, func(r *sourceRow) { r.Job.RunnerName = "elsewhere" })
		}, "its source declares"},
		"an-undeclared-invocation": {func(f *fakeGitHub, files map[string][]byte) {
			rewrite(f.t, files, func(r *resultReport) { r.Sources[0].Invocations[0].UUID = "another" })
		}, "which its source"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f, client := newFake(t)
			f.runs[1] = attempts(ghRun(1, "merge_group", "gh-readonly-queue/main/pr-1", offMain, "failure", cutoff.Add(-15*time.Hour)), 2)
			row := mk("//:t", keyA, "FAILED", 1)
			f.leg(row.Artifact.ID, row.Artifact.Name, 1, 1, cutoff.Add(-15*time.Hour), nil)
			files := f.reportFiles(f.runs[1], 1, row)
			c.plant(f, files)
			f.add(501, "ci-results-1", 1, cutoff.Add(-14*time.Hour), false, files)
			iv := newestOf(t, client)
			if len(iv.Record.Reports) != 0 || len(iv.Record.Superseded) != 1 || !strings.Contains(iv.Record.Superseded[0].Reason, c.want) ||
				!slices.Contains(sourceIDs(iv), "leg:11") || len(iv.Rows) != 0 || iv.Record.Complete {
				t.Errorf("reports %v, superseded %+v, catalog %v, %d rows; want the report set aside naming %q, its leg 11 read from its original, and the interval incomplete",
					iv.Record.Reports, iv.Record.Superseded, sourceIDs(iv), len(iv.Rows), c.want)
			}
		})
	}
	// The control: the same report unchanged is read, and its leg with it.
	f, client := newFake(t)
	f.runs[1] = ghRun(1, "merge_group", "gh-readonly-queue/main/pr-1", offMain, "failure", cutoff.Add(-15*time.Hour))
	f.report(501, 1, 1, cutoff.Add(-14*time.Hour), mk("//:t", keyA, "FAILED", 1))
	iv := newestOf(t, client)
	if len(iv.Record.Reports) != 1 || len(iv.Rows) != 1 || iv.Rows[0].Job.ID != f.jobs[11].ID || iv.Rows[0].Job.RunnerName != f.jobs[11].RunnerName || !iv.Record.Complete {
		t.Errorf("reports %v, rows %+v, unread %+v; want report 501 read, its row with its job as GitHub's API names it", iv.Record.Reports, iv.Rows, iv.Record.Unread)
	}
	// A leg published before the report that the report does not declare is read from its original.
	f, client = newFake(t)
	f.runs[1] = ghRun(1, "merge_group", "gh-readonly-queue/main/pr-1", offMain, "failure", cutoff.Add(-15*time.Hour))
	f.leg(12, "bazel-bep-test-arm64-2", 1, 1, cutoff.Add(-15*time.Hour), nil)
	f.report(501, 1, 1, cutoff.Add(-14*time.Hour), mk("//:t", keyA, "FAILED", 1))
	iv = newestOf(t, client)
	if len(iv.Record.Reports) != 1 || !slices.Contains(sourceIDs(iv), "leg:12") || iv.Record.Complete {
		t.Errorf("reports %v, catalog %v; want report 501 read and its undeclared leg 12 cataloged to read", iv.Record.Reports, sourceIDs(iv))
	}
}

// A late report of any attempt GitHub allows is the day's only source of its run, whose leg came the
// day before: discovery lists ci-results-1 to ci-results-51 by name, and finds it. A run of a later
// attempt than GitHub's limit of 50 re-runs allows fails closed.
func TestAReportOfAnyAttemptGitHubAllowsIsFound(t *testing.T) {
	t.Parallel()
	midnight := cutoff.Add(-24 * time.Hour)
	for _, attempt := range []int{6, 51} {
		f, client := newFake(t)
		f.runs[1] = attempts(ghRun(1, "merge_group", "gh-readonly-queue/main/pr-1", offMain, "failure", midnight.Add(-time.Hour)), attempt)
		f.leg(11, "bazel-bep-test-arm64-1", 1, attempt, midnight.Add(-10*time.Minute), nil)
		f.report(500+int64(attempt), attempt, 1, cutoff.Add(-2*time.Hour), mk("//:t", keyA, "FAILED", 1))
		iv := newestOf(t, client)
		if want := []string{"run:1", fmt.Sprintf("report:%d", 500+attempt)}; !slices.Equal(sourceIDs(iv), want) || len(iv.Rows) != 1 || iv.Rows[0].Run.Attempt != attempt || !iv.Record.Complete {
			t.Errorf("attempt %d: catalog %v, %d rows, unread %+v; want %v, its row, and the day complete", attempt, sourceIDs(iv), len(iv.Rows), iv.Record.Unread, want)
		}
	}
	f, client := newFake(t)
	f.runs[1] = attempts(ghRun(1, "merge_group", "gh-readonly-queue/main/pr-1", offMain, "failure", cutoff.Add(-3*time.Hour)), 52)
	f.leg(11, "bazel-bep-test-arm64-1", 1, 52, cutoff.Add(-2*time.Hour), nil)
	iv := newestOf(t, client)
	run := slices.IndexFunc(iv.Record.Unread, func(u unreadSource) bool { return u.Source == "run:1" })
	if iv.Record.Complete || run < 0 || !iv.Record.Unread[run].Final || !strings.Contains(iv.Record.Unread[run].Reason, "run_attempt 52 is above 51") ||
		!slices.Equal(unreadIDs(iv), []string{"leg:11", "run:1"}) {
		t.Errorf("attempt 52: complete %v, unread %+v; want run 1 unread for good, naming its attempt, with its leg", iv.Record.Complete, iv.Record.Unread)
	}
}

func TestARunReRunWithoutItsFirstLegsIsFound(t *testing.T) {
	t.Parallel()
	f, client := newFake(t)
	f.runs[1] = attempts(ghRun(1, "merge_group", "gh-readonly-queue/main/pr-1", offMain, "failure", cutoff.Add(-22*time.Hour)), 2)
	f.report(501, 1, 1, cutoff.Add(-20*time.Hour), mk("//:t", keyA, "FAILED", 1))
	// Attempt 2 ran leg 2 alone and its merge published no report.
	f.leg(13, "bazel-bep-test-arm64-2", 1, 2, cutoff.Add(-2*time.Hour), nil)
	iv := newestOf(t, client)
	if !slices.Contains(sourceIDs(iv), "leg:13") || iv.Record.Complete {
		t.Errorf("catalog %v; want attempt 2's leg 13 cataloged to read from its original", sourceIDs(iv))
	}
}

// A leg that a re-run did not run again keeps its attempt and its job when it is read from its
// original. A leg job whose artifact a later attempt replaced, and that no report holds, is unread
// for good; one whose tests never ran (its setup failed, and a re-run ran it again) is owed nothing.
func TestALegKeptFromAnEarlierAttemptIsReadAsThatAttempts(t *testing.T) {
	t.Parallel()
	for name, leg2 := range map[string]string{"its-tests-never-ran": "skipped", "replaced": "failure"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f, client := newFake(t)
			legs, _ := legsFixture(t)
			f.runs[1] = attempts(ghRun(1, "merge_group", "gh-readonly-queue/main/pr-1", offMain, "failure", cutoff.Add(-20*time.Hour)), 2)
			f.leg(11, "bazel-bep-test-arm64-1", 1, 1, cutoff.Add(-19*time.Hour), legFiles(t, legs, "bazel-bep-test-arm64-1"))
			f.job(12, "test-arm64-2", 1, 1, leg2, cutoff.Add(-19*time.Hour))
			f.leg(13, "bazel-bep-test-arm64-2", 1, 2, cutoff.Add(-10*time.Hour), legFiles(t, legs, "bazel-bep-test-arm64-2"))
			iv := newestOf(t, client)
			for _, r := range iv.Rows {
				if want := map[int64]int{11: 1, 13: 2}[r.Artifact.ID]; r.Run.Attempt != want || r.Job.ID != f.jobs[r.Artifact.ID].ID {
					t.Errorf("a row of leg %d: attempt %d, job %d; want attempt %d and job %d", r.Artifact.ID, r.Run.Attempt, r.Job.ID, want, f.jobs[r.Artifact.ID].ID)
				}
			}
			lost := slices.ContainsFunc(iv.Record.Unread, func(u unreadSource) bool {
				return u.Final && u.Attempt == 1 && strings.Contains(u.Reason, fmt.Sprintf("job %d, test-arm64 (2) of attempt 1", f.jobs[12].ID))
			})
			if want := name == "replaced"; len(iv.Rows) == 0 || lost != want || iv.Record.Complete == want {
				t.Errorf("%d rows, unread %+v, complete %v; want attempt 1's leg 2 job named unread: %v", len(iv.Rows), iv.Record.Unread, iv.Record.Complete, want)
			}
		})
	}
}

// A corrupt report of two legs, one of which a later attempt replaced: the leg left is read from its
// original, and the replaced one, which nothing holds now, leaves the day incomplete.
func TestACorruptReportWhoseLegALaterAttemptReplacedLeavesTheDayIncomplete(t *testing.T) {
	t.Parallel()
	f, client := newFake(t)
	legs, _ := legsFixture(t)
	f.runs[1] = attempts(ghRun(1, "merge_group", "gh-readonly-queue/main/pr-1", offMain, "failure", cutoff.Add(-20*time.Hour)), 2)
	f.leg(11, "bazel-bep-test-arm64-1", 1, 1, cutoff.Add(-19*time.Hour), legFiles(t, legs, "bazel-bep-test-arm64-1"))
	f.leg(12, "bazel-bep-test-arm64-2", 1, 1, cutoff.Add(-19*time.Hour), legFiles(t, legs, "bazel-bep-test-arm64-2"))
	corrupt := f.reportFiles(f.runs[1], 1, mk("//:t", keyA, "FAILED", 1),
		mk("//:t", keyA, "PASSED", 1, func(r *sourceRow) { r.Artifact.ID, r.Artifact.Name = 12, "bazel-bep-test-arm64-2" }))
	corrupt[reportFile] = []byte(`{"schema": 1, "extra": true}`)
	f.add(501, "ci-results-1", 1, cutoff.Add(-18*time.Hour), false, corrupt)
	f.replace(11)
	f.leg(13, "bazel-bep-test-arm64-1", 1, 2, cutoff.Add(-10*time.Hour), legFiles(t, legs, "bazel-bep-test-arm64-1"))
	iv := newestOf(t, client)
	if len(iv.Record.Superseded) != 1 || iv.Record.Superseded[0].Artifact.ID != 501 || !slices.Contains(sourceIDs(iv), "leg:12") || !slices.Contains(sourceIDs(iv), "leg:13") {
		t.Errorf("superseded %+v, catalog %v; want report 501 set aside, and legs 12 and 13 read from their originals", iv.Record.Superseded, sourceIDs(iv))
	}
	lost := slices.ContainsFunc(iv.Record.Unread, func(u unreadSource) bool {
		return u.Final && u.Attempt == 1 && strings.Contains(u.Reason, fmt.Sprintf("job %d, test-arm64 (1) of attempt 1", f.jobs[11].ID))
	})
	if !lost || iv.Record.Complete {
		t.Errorf("unread %+v, complete %v; want attempt 1's leg 1 job named unread, and the interval incomplete", iv.Record.Unread, iv.Record.Complete)
	}
}

func TestARunWithoutItsReportIsReadFromItsLegArtifactsWhateverItsAge(t *testing.T) {
	t.Parallel()
	f, client := newFake(t)
	legs, _ := legsFixture(t)
	// Run 6 was made 30 days before the cutoff; its re-run published a leg in the interval.
	f.runs[6] = ghRun(6, "pull_request", "feature", offMain, "cancelled", cutoff.Add(-30*24*time.Hour))
	f.runs[9] = ghRun(9, "merge_group", "gh-readonly-queue/main/pr-9", offMain, "failure", cutoff.Add(-9*time.Hour))
	f.leg(706, "bazel-bep-test-arm64-1", 6, 1, cutoff.Add(-10*time.Hour), legFiles(t, legs, "bazel-bep-test-arm64-1"))
	f.leg(709, "bazel-bep-test-arm64-1", 9, 1, cutoff.Add(-8*time.Hour), legFiles(t, legs, "bazel-bep-test-arm64-1"))
	corrupt := f.reportFiles(f.runs[9], 1)
	corrupt[reportFile] = []byte(`{"schema": 1, "extra": true}`)
	f.add(509, "ci-results-1", 9, cutoff.Add(-7*time.Hour), false, corrupt)
	iv := newestOf(t, client)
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
}

// A leg whose every invocation left build events and no compact execution log is no proof the
// leg owed nothing: each such invocation is unread, and the day incomplete.
func TestALegWithNoCompactLogLeavesTheDayIncomplete(t *testing.T) {
	t.Parallel()
	f, client := newFake(t)
	legs, _ := legsFixture(t)
	f.runs[10] = ghRun(10, "merge_group", "gh-readonly-queue/main/pr-10", offMain, "failure", cutoff.Add(-8*time.Hour))
	f.leg(710, "bazel-bep-test-x86_64-2", 10, 1, cutoff.Add(-7*time.Hour), legFiles(t, legs, "bazel-bep-test-x86_64-2"))
	iv := newestOf(t, client)
	if len(iv.Record.Unread) != 1 || iv.Record.Unread[0].Artifact.ID != 710 || !iv.Record.Unread[0].Final ||
		!strings.Contains(iv.Record.Unread[0].Reason, results.CompactFile) || iv.Record.Complete || len(iv.Rows) != 0 {
		t.Errorf("unread %+v, complete %v, %d rows; want leg 710's invocation unread for its missing %s, and the interval incomplete",
			iv.Record.Unread, iv.Record.Complete, len(iv.Rows), results.CompactFile)
	}
}

func TestADownloadWhoseDigestDiffersIsUnread(t *testing.T) {
	t.Parallel()
	f, client := newFake(t)
	f.runs[1] = ghRun(1, "merge_group", "gh-readonly-queue/main/pr-1", offMain, "failure", cutoff.Add(-15*time.Hour))
	f.report(501, 1, 1, cutoff.Add(-14*time.Hour), mk("//:t", keyA, "FAILED", 1))
	i := slices.IndexFunc(f.artifacts, func(a gh.Artifact) bool { return a.ID == 501 })
	f.artifacts[i].Digest = "sha256:" + strings.Repeat("0", 64)
	iv := newestOf(t, client)
	report := slices.IndexFunc(iv.Record.Unread, func(u unreadSource) bool { return u.Source == "report:501" })
	if len(iv.Rows) != 0 || !slices.Equal(unreadIDs(iv), []string{"leg:11", "report:501", "run:1"}) || !strings.Contains(iv.Record.Unread[report].Reason, "SHA-256") {
		t.Errorf("%d rows, unread %+v; want report 501 unread, naming its SHA-256, its leg 11, which no report read holds, and its run, whose owed legs wait for the report", len(iv.Rows), iv.Record.Unread)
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
	// Discovery lists run 3's sources first. The deadline passes while report 502 downloads: its
	// download fails, and nothing after it is read: report 501, the legs no report read holds, and
	// each run's owed legs.
	f.onZip = func(id int64) bool {
		if id == 502 {
			cancel()
			return true
		}
		return false
	}
	c, rec, out := collectInto(t, ctx, client, nil)
	iv := newest(c)
	if rec.Complete || iv.Record.Complete || len(iv.Record.Reports) != 1 || iv.Record.Reports[0].ID != 503 {
		t.Fatalf("a cut reading: complete %v, reports %+v; want report 503 read, and incomplete", rec.Complete, iv.Record.Reports)
	}
	if want := []string{"leg:11", "leg:21", "report:501", "report:502", "run:1", "run:2", "run:3"}; !slices.Equal(unreadIDs(iv), want) ||
		slices.ContainsFunc(iv.Record.Unread, func(u unreadSource) bool { return u.Final }) {
		t.Errorf("unread %+v, want %v named unread, none for good", iv.Record.Unread, want)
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
	if !slices.Equal(reread, []int64{501, 502, 640}) || !iv.Record.Complete || len(iv.Rows) != 3 {
		t.Errorf("the next reading downloaded %v, complete %v, %d rows; want the earlier reading and reports 501 and 502 alone, then all three rows", reread, iv.Record.Complete, len(iv.Rows))
	}
	if faults := collectionFaults(c, rec); len(faults) != 0 {
		t.Errorf("the resumed collection's faults: %v", faults)
	}
}

// Discovery catalogs each source as its listing finds it: a listing refused after the first keeps
// the sources found before it, which the reading reads, and leaves discovery, and so the day,
// unfinished.
func TestDiscoveryKeepsTheSourcesItFoundBeforeAListingFails(t *testing.T) {
	t.Parallel()
	f, client := newFake(t)
	legs, _ := legsFixture(t)
	f.runs[1] = ghRun(1, "merge_group", "gh-readonly-queue/main/pr-1", offMain, "failure", cutoff.Add(-15*time.Hour))
	f.leg(11, "bazel-bep-test-arm64-1", 1, 1, cutoff.Add(-15*time.Hour), legFiles(t, legs, "bazel-bep-test-arm64-1"))
	f.onList = func(name string) bool { return name == "bazel-bep-test-arm64-2" }
	iv := newestOf(t, client)
	if want := []string{"run:1", "leg:11"}; !slices.Equal(sourceIDs(iv), want) || len(iv.Record.Legs) != 1 || len(iv.Rows) != 2 {
		t.Errorf("catalog %v, legs %v, %d rows; want %v, and the leg's two rows read", sourceIDs(iv), iv.Record.Legs, len(iv.Rows), want)
	}
	if iv.Catalog.Discovery || iv.Record.Complete || !slices.ContainsFunc(iv.Record.Unread, func(u unreadSource) bool { return u.Source == discoverySource }) {
		t.Errorf("discovery %v, complete %v, unread %+v; want discovery stopped and named, and the interval incomplete", iv.Catalog.Discovery, iv.Record.Complete, iv.Record.Unread)
	}
}

// Rows name no path of the reading's own: two readings of the same answers write the same bytes,
// and a leg read from its original gives the rows its report would hold.
func TestRowsAreTheSameBytesWhereverTheyAreRead(t *testing.T) {
	t.Parallel()
	f, client := newFake(t)
	legs, meta := legsFixture(t)
	f.runs[77] = ghRun(77, "merge_group", "gh-readonly-queue/main/pr-1", reportHead, "failure", cutoff.Add(-3*time.Hour))
	for i, name := range []string{"bazel-bep-test-arm64-1", "bazel-bep-test-arm64-2", "bazel-bep-test-x86_64-1"} {
		f.leg(int64(101+i), name, 77, 1, cutoff.Add(-2*time.Hour), legFiles(t, legs, name))
	}
	read := func() []byte {
		_, _, out := collectInto(t, context.Background(), client, nil)
		data, err := os.ReadFile(filepath.Join(out, intervalsDir, stamp(cutoff), rowsFile))
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	first, second := read(), read()
	if !bytes.Equal(first, second) {
		t.Errorf("two readings of the same answers wrote different rows:\n%s\n%s", first, second)
	}
	collected, err := decodeRows(bytes.NewReader(first))
	if err != nil {
		t.Fatal(err)
	}
	meta.Artifacts = slices.DeleteFunc(meta.Artifacts, func(a gh.Artifact) bool { return a.ID > 103 })
	_, reported, err := buildReport(legs, meta)
	if err != nil {
		t.Fatal(err)
	}
	reported = slices.DeleteFunc(reported, func(r sourceRow) bool { return !kept(r) })
	rowsOf := func(rows []sourceRow) []string {
		var out []string
		for _, r := range rows {
			data, err := json.Marshal(r.Row)
			if err != nil {
				t.Fatal(err)
			}
			out = append(out, r.Artifact.Name+" "+r.Invocation.Run+" "+string(data))
		}
		slices.Sort(out)
		return out
	}
	if got, want := rowsOf(collected), rowsOf(reported); len(got) == 0 || !slices.Equal(got, want) {
		t.Errorf("rows read from the legs' originals:\n%s\nwant the rows of a report of them made elsewhere:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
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
	f := newFakeGitHub(t)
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
	f.runs[1] = attempts(ghRun(1, "merge_group", "gh-readonly-queue/main/pr-1", offMain, "failure", cutoff.Add(-15*time.Hour)), 2)
	otherLeg := func(r *sourceRow) {
		r.Artifact.ID, r.Artifact.Name, r.Invocation.UUID = 12, "bazel-bep-test-arm64-2", "uuid-leg-2"
	}
	failed, passed := mk("//:t", keyA, "FAILED", 1), mk("//:t", keyA, "PASSED", 1, otherLeg)
	f.report(501, 1, 1, cutoff.Add(-14*time.Hour-30*time.Minute), failed)
	f.leg(12, "bazel-bep-test-arm64-2", 1, 2, cutoff.Add(-14*time.Hour-10*time.Minute), nil)
	// Attempt 2's merge holds the leg it ran again and the leg it kept from attempt 1.
	merged := map[string][]byte{}
	for leg, files := range map[string]map[string][]byte{
		"ci-rows-test-arm64-1/": f.reportFiles(f.runs[1], 1, failed),
		"ci-rows-test-arm64-2/": f.reportFiles(f.runs[1], 2, passed),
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

// A run whose job list ends short of what GitHub counts is unread, with its sources: which legs it
// owes is unknown.
func TestAShortJobListLeavesTheRunUnread(t *testing.T) {
	t.Parallel()
	for _, extra := range []int{0, 1} {
		f, client := newFake(t)
		f.runs[1] = ghRun(1, "merge_group", "gh-readonly-queue/main/pr-1", offMain, "failure", cutoff.Add(-15*time.Hour))
		f.report(501, 1, 1, cutoff.Add(-14*time.Hour), mk("//:t", keyA, "FAILED", 1))
		f.jobsExtra[1] = extra
		iv := newestOf(t, client)
		run := slices.IndexFunc(iv.Record.Unread, func(u unreadSource) bool { return u.Source == "run:1" })
		switch {
		case extra == 0 && (len(iv.Rows) != 1 || !iv.Record.Complete):
			t.Errorf("a whole job list: %d rows, unread %+v; want the report's row and the day complete", len(iv.Rows), iv.Record.Unread)
		case extra > 0 && (len(iv.Rows) != 0 || iv.Record.Complete || !slices.Equal(unreadIDs(iv), []string{"leg:11", "report:501", "run:1"}) ||
			!strings.Contains(iv.Record.Unread[run].Reason, "ended at 1 distinct of the 2")):
			t.Errorf("a job list of 1 where GitHub counts 2: %d rows, unread %+v; want run 1 unread, naming its list, with its sources", len(iv.Rows), iv.Record.Unread)
		}
	}
}

// A leg job that ran steps under names the reader does not know owes its leg, so the day fails
// closed; one whose ordinary step GitHub lists as skipped, or that started no step, owes none.
func TestALegJobWhoseStepsTheReaderDoesNotKnowOwesItsLeg(t *testing.T) {
	t.Parallel()
	setUp := gh.Step{Number: 1, Name: "Set up job", Status: "completed", Conclusion: "success"}
	for name, steps := range map[string][]gh.Step{
		"unknown steps":    {setUp, {Number: 2, Name: "Run the leg's tests", Status: "completed", Conclusion: "failure"}},
		"ordinary skipped": {setUp, {Number: 2, Name: ordinaryStep, Status: "completed", Conclusion: "skipped"}},
		"no step started":  nil,
	} {
		f, client := newFake(t)
		f.runs[1] = ghRun(1, "merge_group", "gh-readonly-queue/main/pr-1", offMain, "failure", cutoff.Add(-15*time.Hour))
		f.report(501, 1, 1, cutoff.Add(-14*time.Hour), mk("//:t", keyA, "FAILED", 1))
		j := f.job(12, "test-arm64-2", 1, 1, "failure", cutoff.Add(-14*time.Hour))
		j.Steps = steps
		f.jobs[12] = j
		iv := newestOf(t, client)
		owed := name == "unknown steps"
		lost := slices.ContainsFunc(iv.Record.Unread, func(u unreadSource) bool {
			return u.Final && strings.Contains(u.Reason, fmt.Sprintf("job %d, test-arm64 (2) of attempt 1, owes a leg", j.ID))
		})
		if lost != owed || iv.Record.Complete == owed {
			t.Errorf("%s: unread %+v, complete %v; want the job owed and unread: %v", name, iv.Record.Unread, iv.Record.Complete, owed)
		}
	}
}

// A name listing that ends short of what GitHub counts stops discovery: the day is incomplete.
func TestANameListingShortOfWhatGitHubCountsLeavesTheDayIncomplete(t *testing.T) {
	t.Parallel()
	f, client := newFake(t)
	f.runs[1] = ghRun(1, "merge_group", "gh-readonly-queue/main/pr-1", offMain, "failure", cutoff.Add(-15*time.Hour))
	f.report(501, 1, 1, cutoff.Add(-14*time.Hour), mk("//:t", keyA, "FAILED", 1))
	f.listExtra["bazel-bep-test-x86_64-3"] = 1
	iv := newestOf(t, client)
	if iv.Catalog.Discovery || iv.Record.Complete || !slices.ContainsFunc(iv.Record.Unread, func(u unreadSource) bool {
		return u.Source == discoverySource && strings.Contains(u.Reason, "bazel-bep-test-x86_64-3") && strings.Contains(u.Reason, "ended at 0 distinct of the 1")
	}) {
		t.Errorf("discovery %v, complete %v, unread %+v; want discovery stopped, naming the short list", iv.Catalog.Discovery, iv.Record.Complete, iv.Record.Unread)
	}
}

// GitHub lists by id, so a report of the day can sit on the page after a page that reaches before
// the day's start: discovery reads on until a whole page is older than the start by
// github.ListingMargin, and finds it. A day whose listings gave an artifact more than
// github.ListingDisorderLimit newer than one on an earlier page is incomplete.
func TestAReportOfTheDayAfterAPageOlderThanItsStartIsFound(t *testing.T) {
	t.Parallel()
	since := cutoff.Add(-24 * time.Hour)
	for name, c := range map[string]struct {
		late     time.Duration
		complete bool
	}{
		"3 hours newer":                   {2 * time.Hour, true},
		"3 hours and half a second newer": {2*time.Hour + 500*time.Millisecond, false},
		"4 hours newer":                   {3 * time.Hour, false},
	} {
		f, client := newFake(t)
		// Page 1 of ci-results-1: 100 reports of a fork's runs, an hour before the day, listed before
		// report 501 for their higher ids.
		for i := range int64(100) {
			f.add(9000+i, "ci-results-1", 9, since.Add(-time.Hour), true, nil)
		}
		f.runs[1] = ghRun(1, "merge_group", "gh-readonly-queue/main/pr-1", offMain, "failure", since)
		f.report(501, 1, 1, since.Add(c.late), mk("//:t", keyA, "FAILED", 1))
		iv := newestOf(t, client)
		disorder := time.Duration(iv.Record.ListingDisorderSeconds) * time.Second
		switch want := (c.late + time.Hour + time.Second - 1).Truncate(time.Second); {
		case disorder != want:
			t.Errorf("%s: listing disorder %s, want %s, rounded up to whole seconds", name, disorder, want)
		case c.complete && (!slices.Contains(sourceIDs(iv), "report:501") || len(iv.Rows) != 1 || !iv.Record.Complete):
			t.Errorf("%s: catalog %v, %d rows, unread %+v; want report 501 found on page 2 and read, and the day complete", name, sourceIDs(iv), len(iv.Rows), iv.Record.Unread)
		case !c.complete && (iv.Record.Complete || iv.Catalog.Discovery || !slices.ContainsFunc(iv.Record.Unread, func(u unreadSource) bool {
			return u.Source == discoverySource && strings.Contains(u.Reason, fmt.Sprintf("%s newer", c.late+time.Hour))
		})):
			t.Errorf("%s: discovery %v, complete %v, unread %+v; want discovery unfinished, naming the disorder", name, iv.Catalog.Discovery, iv.Record.Complete, iv.Record.Unread)
		}
	}
}

// A run whose only report of a replaced leg the reading cannot read yet is not settled: when the
// report's download fails, or a listing fails before discovery reaches the report's name, the
// run's owed legs wait, unread and not for good, for the reading that reads the report, which
// settles the run complete.
func TestARunWaitsToSettleUntilItsReportsAreRead(t *testing.T) {
	t.Parallel()
	for name, block := range map[string]func(f *fakeGitHub){
		"the report's download fails":     func(f *fakeGitHub) { f.onZip = func(id int64) bool { return id == 501 } },
		"the report's listing is refused": func(f *fakeGitHub) { f.onList = func(name string) bool { return name == "ci-results-1" } },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f, client := newFake(t)
			legs, _ := legsFixture(t)
			f.runs[1] = attempts(ghRun(1, "merge_group", "gh-readonly-queue/main/pr-1", offMain, "failure", cutoff.Add(-21*time.Hour)), 2)
			f.leg(11, "bazel-bep-test-arm64-1", 1, 1, cutoff.Add(-20*time.Hour), nil)
			f.report(501, 1, 1, cutoff.Add(-19*time.Hour), mk("//:t", keyA, "FAILED", 1))
			f.replace(11)
			f.leg(13, "bazel-bep-test-arm64-1", 1, 2, cutoff.Add(-10*time.Hour), legFiles(t, legs, "bazel-bep-test-arm64-1"))
			block(f)
			c, _, out := collectInto(t, context.Background(), client, nil)
			iv := newest(c)
			if !slices.Contains(unreadIDs(iv), "run:1") || slices.ContainsFunc(iv.Record.Unread, func(u unreadSource) bool { return u.Final }) {
				t.Fatalf("unread %+v; want run 1 unread, and nothing unread for good", iv.Record.Unread)
			}
			f.runs[40] = ghRun(40, "workflow_dispatch", "main", onMain, "failure", cutoff.Add(2*time.Hour))
			f.add(640, earlierName, 40, cutoff.Add(3*time.Hour), false, treeFiles(t, out, collectionDir+"/"))
			f.onZip, f.onList = nil, nil
			c, rec, _ := collectInto(t, context.Background(), client, nil)
			if iv := newest(c); !iv.Record.Complete || len(iv.Record.Reports) != 1 || len(collectionFaults(c, rec)) != 0 {
				t.Errorf("the next reading: complete %v, reports %v, unread %+v, faults %v; want report 501 read, holding the replaced leg, and the day complete",
					iv.Record.Complete, iv.Record.Reports, iv.Record.Unread, collectionFaults(c, rec))
			}
		})
	}
}

// A leg counts as held only by a report the interval read: a held entry of any other report is a
// fault, and holds nothing.
func TestALegIsHeldOnlyByAReportTheIntervalRead(t *testing.T) {
	t.Parallel()
	iv := newInterval(repo, cutoff.Add(-24*time.Hour), cutoff)
	iv.Catalog.Discovery = true
	leg := gh.Artifact{ID: 11, Name: "bazel-bep-test-arm64-1", Digest: emptyDigest, CreatedAt: cutoff.Add(-time.Hour)}
	iv.Catalog.add(catalogSource{ID: sourceID(kindLeg, 11), Kind: kindLeg, Run: 1, Artifact: new(observeArtifact(&leg))})
	iv.Record.Held = append(iv.Record.Held, heldSource{Report: 501, Artifact: identityOf(leg), Job: 5011})
	dir := t.TempDir()
	if err := writeInterval(dir, &iv); err != nil {
		t.Fatal(err)
	}
	loaded, err := loadInterval(dir)
	if err != nil {
		t.Fatal(err)
	}
	faults := strings.Join(loaded.faults(), "; ")
	if loaded.holds(leg) || !strings.Contains(faults, "leg 11 is held by report 501, which it did not read") || !strings.Contains(faults, "leg:11 is neither read nor unread") {
		t.Errorf("holds %v, faults %q; want leg 11 unheld, and a fault naming the report it did not read", loaded.holds(leg), faults)
	}
}

// A pull request's run names its branch: the interval's rows keep it as the run's ref, and its
// catalog, which keeps each report and leg artifact, does not.
func TestTheCatalogNamesNoBranchOfTheRunsItFound(t *testing.T) {
	t.Parallel()
	const branch = "legion/ACME-1.secret-branch"
	f, client := newFake(t)
	f.runs[1] = ghRun(1, "pull_request", branch, offMain, "failure", cutoff.Add(-15*time.Hour))
	report := f.report(501, 1, 1, cutoff.Add(-14*time.Hour), mk("//:t", keyA, "FAILED", 1))
	c, _, out := collectInto(t, context.Background(), client, nil)
	iv := newest(c)
	if len(iv.Rows) != 1 || iv.Rows[0].Run.HeadBranch != branch {
		t.Fatalf("the interval's rows %+v, want run 1's one row with its ref %s", iv.Rows, branch)
	}
	catalog, err := os.ReadFile(filepath.Join(out, intervalsDir, stamp(cutoff), catalogFile))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(catalog, []byte("ACME-1")) {
		t.Errorf("catalog.json holds the run's branch:\n%s", catalog)
	}
	i := slices.IndexFunc(iv.Catalog.Sources, func(s catalogSource) bool { return s.ID == "report:501" })
	if i < 0 {
		t.Fatalf("the catalog %v, want report:501", sourceIDs(iv))
	}
	a := iv.Catalog.Sources[i].Artifact
	if a.ID != 501 || a.Name != report.Name || a.SizeInBytes != report.SizeInBytes || a.Expired || !a.CreatedAt.Equal(report.CreatedAt) || !a.ExpiresAt.Equal(report.ExpiresAt) ||
		a.Digest != report.Digest || a.WorkflowRun.ID != 1 || a.WorkflowRun.HeadSHA != offMain || a.WorkflowRun.RepositoryID != 7 || a.WorkflowRun.HeadRepositoryID != 7 {
		t.Errorf("the catalog's report:501 %+v, want the artifact as the fake listed it, %+v", *a, report)
	}
}

// readDay runs the daily job's two steps on the fake's day, collect and then a strict analyze, as
// ci-test-daily.yaml does, and returns the new interval and the job's upload: the collection under
// collection/ and the reading under reading/.
func readDay(t *testing.T, client *gh.Client) (loadedInterval, map[string][]byte) {
	t.Helper()
	c, rec, out := collectInto(t, context.Background(), client, nil)
	reading := t.TempDir()
	if code, err := analyzeCommand([]string{"--input", out, "--cutoff", cutoff.Format(time.RFC3339), "--out", reading}); code != 0 || !rec.Complete {
		t.Errorf("analyze exit %d, %v; collection complete %v; want a complete reading", code, err, rec.Complete)
	}
	upload := treeFiles(t, out, collectionDir+"/")
	maps.Copy(upload, treeFiles(t, reading, "reading/"))
	return newest(c), upload
}

// holding names the files of upload that hold s, sorted.
func holding(upload map[string][]byte, s string) []string {
	var names []string
	for name, data := range upload {
		if bytes.Contains(data, []byte(s)) {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return names
}

// The merge bot's staging runs are pushes of automation/merge-bot/<staging>/<n>: the reading reads
// them, and their executions count at their key as a merge group's do. Only the row and its
// witness keep the run's ref.
func TestAStagingPushIsReadAndItsExecutionsCountAtTheirKey(t *testing.T) {
	t.Parallel()
	const staging = "automation/merge-bot/019404f0-0000-7000-8000-000000000001/1"
	f, client := newFake(t)
	f.runs[1] = ghRun(1, "push", staging, offMain, "failure", cutoff.Add(-15*time.Hour))
	f.runs[2] = ghRun(2, "merge_group", "gh-readonly-queue/main/pr-2", offMain, "success", cutoff.Add(-14*time.Hour))
	f.runs[3] = ghRun(3, "schedule", "main", onMain, "success", cutoff.Add(-13*time.Hour))
	f.report(501, 1, 1, cutoff.Add(-14*time.Hour), mk("//:t", keyA, "FAILED", 1))
	f.report(502, 1, 2, cutoff.Add(-13*time.Hour), mk("//:t", keyA, "PASSED", 2))
	f.report(503, 1, 3, cutoff.Add(-12*time.Hour), mk("//:t", keyA, "PASSED", 3, served))
	iv, upload := readDay(t, client)
	read := slices.ContainsFunc(iv.Rows, func(r sourceRow) bool {
		return r.Run.ID == 1 && r.Run.Event == "push" && r.Run.HeadBranch == staging && r.Failed()
	})
	if !read || slices.ContainsFunc(iv.Record.Runs, func(r resolvedRun) bool { return r.Excluded }) {
		t.Fatalf("rows %+v, runs %+v; want the staging run 1's failure read with its ref, and no run excluded", iv.Rows, iv.Record.Runs)
	}
	var flaky flakyOutput
	if err := json.Unmarshal(upload["reading/"+flakyFile], &flaky); err != nil {
		t.Fatal(err)
	}
	if len(flaky.Tests) != 1 || flaky.Tests[0].Target != "//:t" || !slices.Equal(flaky.Tests[0].Failed, []string{runLink(repo, 1, 1)}) {
		t.Errorf("flaky tests %+v, want //:t, failed in the staging run 1", flaky.Tests)
	}
	var confirmed confirmedOutput
	if err := json.Unmarshal(upload["reading/"+confirmedFile], &confirmed); err != nil {
		t.Fatal(err)
	}
	if e := confirmed.Entries; len(e) != 1 || len(e[0].Failed) != 1 || e[0].Failed[0].RunID != 1 || e[0].Failed[0].Event != "push" || e[0].KeyRow.RunID != 3 {
		t.Errorf("entries %+v, want //:t confirmed at main's key, which run 3 binds, with the staging run 1 its failed witness", e)
	}
	if got, want := holding(upload, staging), []string{collectionDir + "/" + intervalsDir + "/" + stamp(cutoff) + "/" + rowsFile, "reading/" + confirmedFile}; !slices.Equal(got, want) {
		t.Errorf("the files that hold the run's ref %v, want its row's and its witness's alone, %v", got, want)
	}
}

// ci.yaml runs on a push of the merge bot's branches alone: a push run of any other branch, main
// included, is outside the reading's population, and no file the job uploads names its branch. A
// branch that holds automation/merge-bot/ past its start is another branch.
func TestAPushOfAnyOtherBranchIsNotRead(t *testing.T) {
	t.Parallel()
	const branch, lookalike = "legion/ACME-2.secret-branch", "legion/automation/merge-bot/x"
	f, client := newFake(t)
	f.runs[1] = ghRun(1, "push", "main", onMain, "failure", cutoff.Add(-15*time.Hour))
	f.runs[2] = ghRun(2, "push", branch, offMain, "failure", cutoff.Add(-14*time.Hour))
	f.runs[3] = ghRun(3, "push", lookalike, offMain, "failure", cutoff.Add(-13*time.Hour))
	f.report(501, 1, 1, cutoff.Add(-14*time.Hour), mk("//:t", keyA, "FAILED", 1))
	f.report(502, 1, 2, cutoff.Add(-13*time.Hour), mk("//:t", keyA, "FAILED", 2))
	f.report(503, 1, 3, cutoff.Add(-12*time.Hour), mk("//:t", keyA, "FAILED", 3))
	iv, upload := readDay(t, client)
	excluded := slices.DeleteFunc(slices.Clone(iv.Record.Runs), func(r resolvedRun) bool { return !r.Excluded })
	if len(iv.Rows) != 0 || len(iv.Record.Reports) != 0 || len(excluded) != 3 || len(f.downloads()) != 0 {
		t.Errorf("rows %+v, reports %+v, runs %+v, downloads %v; want the three runs excluded and nothing of them read", iv.Rows, iv.Record.Reports, iv.Record.Runs, f.downloads())
	}
	for _, b := range []string{"ACME-2", lookalike} {
		if got := holding(upload, b); len(got) != 0 {
			t.Errorf("%v hold the push's branch %s", got, b)
		}
	}
}

// A staging push whose head GitHub's run names in another repository is a fork's: the run's own
// repository check excludes it, though its artifacts list it as this repository's.
func TestAStagingPushFromAForkIsNotRead(t *testing.T) {
	t.Parallel()
	const staging = "automation/merge-bot/019404f0-0000-7000-8000-000000000002/1"
	f, client := newFake(t)
	run := ghRun(1, "push", staging, offMain, "failure", cutoff.Add(-15*time.Hour))
	run.HeadRepository = &gh.Repository{ID: 8, FullName: "someone/legion"}
	f.runs[1] = run
	f.report(501, 1, 1, cutoff.Add(-14*time.Hour), mk("//:t", keyA, "FAILED", 1))
	iv, upload := readDay(t, client)
	if len(iv.Rows) != 0 || len(iv.Record.Reports) != 0 || len(iv.Record.Runs) != 1 || !iv.Record.Runs[0].Excluded || len(f.downloads()) != 0 {
		t.Errorf("rows %+v, reports %+v, runs %+v, downloads %v; want the fork's run excluded and nothing of it read", iv.Rows, iv.Record.Reports, iv.Record.Runs, f.downloads())
	}
	if got := holding(upload, staging); len(got) != 0 {
		t.Errorf("%v hold the push's branch", got)
	}
}

// A staging push's report whose branch GitHub's API contradicts is set aside with its reason, and
// the reason, which interval.json and the reading's manifest keep, names neither branch.
func TestAReportSetAsideForAnotherBranchNamesNeitherBranch(t *testing.T) {
	t.Parallel()
	const staging, reported = "automation/merge-bot/019404f0-0000-7000-8000-000000000003/1", "legion/ACME-3.report-branch"
	f, client := newFake(t)
	f.runs[1] = ghRun(1, "push", staging, offMain, "failure", cutoff.Add(-15*time.Hour))
	files := f.reportFiles(f.runs[1], 1)
	rewrite(t, files, func(r *resultReport) { r.Run.HeadBranch = reported })
	f.add(501, "ci-results-1", 1, cutoff.Add(-14*time.Hour), false, files)
	iv, upload := readDay(t, client)
	if len(iv.Record.Reports) != 0 || len(iv.Record.Superseded) != 1 || iv.Record.Superseded[0].Artifact.ID != 501 ||
		!strings.Contains(iv.Record.Superseded[0].Reason, "GitHub's API names run 1") || len(iv.Record.Runs) != 1 || iv.Record.Runs[0].Excluded {
		t.Errorf("reports %v, superseded %+v, runs %+v; want the admitted run's report 501 set aside, naming what GitHub's API names", iv.Record.Reports, iv.Record.Superseded, iv.Record.Runs)
	}
	for _, branch := range []string{staging, reported} {
		if got := holding(upload, branch); len(got) != 0 {
			t.Errorf("%v hold the branch %s", got, branch)
		}
	}
}

// The reading records its token's hourly limit and what remained of it from GitHub's first
// answer, in collection.json and the reading's manifest.
func TestTheReadingRecordsItsTokensFirstRateHeaders(t *testing.T) {
	t.Parallel()
	_, client := newFake(t)
	_, rec, out := collectInto(t, context.Background(), client, nil)
	if r := rec.FirstRate; r == nil || r.Limit != 1000 || r.Remaining != 999 {
		t.Fatalf("collection.json's first rate %+v; want limit 1,000 and 999 remaining", r)
	}
	reading := t.TempDir()
	if _, err := analyzeCommand([]string{"--incomplete", "--input", out, "--cutoff", cutoff.Format(time.RFC3339), "--out", reading}); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(reading, manifestFile))
	if err != nil {
		t.Fatal(err)
	}
	var m readingManifest
	if err := json.Unmarshal(data, &m); err != nil || m.FirstRate == nil || *m.FirstRate != *rec.FirstRate {
		t.Errorf("manifest's first rate %+v, %v; want collection.json's %+v", m.FirstRate, err, rec.FirstRate)
	}
}
