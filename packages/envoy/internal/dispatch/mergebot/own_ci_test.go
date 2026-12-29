package mergebot_test

import (
	"archive/zip"
	"bytes"
	"cmp"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotgithub"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/githubtest"
)

const (
	ownCIRepo        = "cybermonklabs/legion"
	ownCIHead        = "efa08b8ad04c4e0198b6272d7aa0661c1e44a7bc"
	ownCIBase        = "525291ceabac97d6b71b123098119f4ad7dea733"
	ownCIRun         = 51692048607
	ownCICheckRun    = 159792594854
	ownCIArtifact    = 17813145958
	ownCINumber      = 6800
	ownCIHeadBranch  = "legion/INFRA-7159"
	ownCILowerBranch = "legion/INFRA-7158"
	ownCILowerBase   = "1111111111111111111111111111111111111111"
	ownCIOtherHead   = "2222222222222222222222222222222222222222"
	ownCIFixture     = "testdata/own-ci-run-51692048607"
	// ownCITested is the commit the job tested, GitHub's merge of the head into the base branch;
	// ownCIEventBase is a base commit the event named that comes before ownCIBase.
	ownCITested    = "3333333333333333333333333333333333333333"
	ownCIEventBase = "4444444444444444444444444444444444444444"
	ownCITree      = "5555555555555555555555555555555555555555"
)

var ownCIStart = time.Date(2026, 12, 25, 0, 12, 39, 0, time.UTC)

type ownCIWant int

const (
	ownCIReady ownCIWant = iota
	ownCIUnreadFact
	ownCINotReady
)

type ownCIWorld struct {
	mu         sync.Mutex
	runs       []map[string]any
	jobs       map[string]any
	artifacts  map[int64][]map[string]any
	zips       map[int64][]byte
	gone       map[int64]bool
	latest     map[int64]map[string]any
	mergeBases map[string]string
	// commits is the parents of each commit, by its sha; GitHub answers no commit held as nil.
	commits  map[string][]string
	requests map[string]int
}

func newOwnCIWorld() *ownCIWorld {
	return &ownCIWorld{jobs: map[string]any{}, artifacts: map[int64][]map[string]any{}, zips: map[int64][]byte{}, gone: map[int64]bool{},
		latest: map[int64]map[string]any{}, mergeBases: map[string]string{}, commits: map[string][]string{}, requests: map[string]int{}}
}

func (w *ownCIWorld) count(kind string) int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.requests[kind]
}

func (w *ownCIWorld) serve(t *testing.T) func(http.ResponseWriter, *http.Request) {
	return func(rw http.ResponseWriter, r *http.Request) {
		w.mu.Lock()
		defer w.mu.Unlock()
		prefix := "/repos/" + ownCIRepo
		path := r.URL.Path
		write := func(kind string, value any) {
			w.requests[kind]++
			if err := json.NewEncoder(rw).Encode(value); err != nil {
				t.Error(err)
			}
		}
		switch {
		case path == prefix+"/installation", path == "/app/installations/1":
			_ = json.NewEncoder(rw).Encode(map[string]any{"id": 1, "permissions": map[string]string{"actions": "read", "checks": "read", "contents": "read", "metadata": "read"}})
		case path == "/app/installations/1/access_tokens":
			rw.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(rw).Encode(map[string]any{"token": "ghs_read", "expires_at": time.Now().Add(time.Hour).Format(time.RFC3339)})
		case path == prefix+"/actions/workflows/ci.yaml/runs":
			var listed []map[string]any
			for _, run := range w.runs {
				if run["event"] == r.URL.Query().Get("event") && run["head_sha"] == r.URL.Query().Get("head_sha") {
					listed = append(listed, run)
				}
			}
			write("runs", map[string]any{"total_count": len(listed), "workflow_runs": listed})
		case strings.HasPrefix(path, prefix+"/actions/runs/") && strings.Contains(path, "/attempts/") && strings.HasSuffix(path, "/jobs"):
			key := strings.TrimSuffix(strings.TrimPrefix(path, prefix+"/actions/runs/"), "/jobs")
			jobs, ok := w.jobs[strings.Replace(key, "/attempts/", "/", 1)]
			if !ok {
				t.Errorf("unexpected jobs read %s", path)
				http.NotFound(rw, r)
				return
			}
			write("jobs", jobs)
		case strings.HasPrefix(path, prefix+"/actions/runs/") && strings.HasSuffix(path, "/artifacts"):
			id, _ := strconv.ParseInt(strings.TrimSuffix(strings.TrimPrefix(path, prefix+"/actions/runs/"), "/artifacts"), 10, 64)
			listed := w.artifacts[id]
			write("artifacts", map[string]any{"total_count": len(listed), "artifacts": listed})
		case strings.HasPrefix(path, prefix+"/actions/artifacts/") && strings.HasSuffix(path, "/zip"):
			id, _ := strconv.ParseInt(strings.TrimSuffix(strings.TrimPrefix(path, prefix+"/actions/artifacts/"), "/zip"), 10, 64)
			w.requests["zip"]++
			if w.gone[id] {
				rw.WriteHeader(http.StatusGone)
				return
			}
			rw.Header().Set("Location", githubtest.URL(r, "/storage/"+strconv.FormatInt(id, 10)))
			rw.WriteHeader(http.StatusFound)
		case strings.HasPrefix(path, "/storage/"):
			id, _ := strconv.ParseInt(strings.TrimPrefix(path, "/storage/"), 10, 64)
			rw.Header().Set("Content-Type", "application/zip")
			_, _ = rw.Write(w.zips[id])
		case strings.HasPrefix(path, prefix+"/actions/runs/"):
			id, _ := strconv.ParseInt(strings.TrimPrefix(path, prefix+"/actions/runs/"), 10, 64)
			run, ok := w.latest[id]
			if !ok {
				t.Errorf("unexpected run read %s", path)
				http.NotFound(rw, r)
				return
			}
			write("run", run)
		case strings.HasPrefix(path, prefix+"/compare/"):
			base, ok := w.mergeBases[strings.TrimPrefix(path, prefix+"/compare/")]
			if !ok {
				t.Errorf("unexpected compare %s", path)
				http.NotFound(rw, r)
				return
			}
			write("compare", map[string]any{"status": "ahead", "merge_base_commit": map[string]any{"sha": base}})
		case strings.HasPrefix(path, prefix+"/git/commits/"):
			sha := strings.TrimPrefix(path, prefix+"/git/commits/")
			parents, ok := w.commits[sha]
			switch {
			case !ok:
				t.Errorf("unexpected commit read %s", path)
				http.NotFound(rw, r)
				return
			case parents == nil:
				w.requests["commit"]++
				http.Error(rw, `{"message":"Not Found"}`, http.StatusNotFound)
				return
			}
			listed := []any{}
			for _, parent := range parents {
				listed = append(listed, map[string]any{"sha": parent})
			}
			write("commit", map[string]any{"sha": sha, "tree": map[string]any{"sha": ownCITree}, "parents": listed})
		default:
			t.Errorf("unexpected GitHub request %s %s", r.Method, r.URL)
			http.NotFound(rw, r)
		}
	}
}

func ownCIReads(t *testing.T, w *ownCIWorld) mergebotgithub.Reads {
	t.Helper()
	base := githubtest.Server(t, githubtest.Spec{Handle: w.serve(t)})
	_, pem := githubtest.Key(t)
	client, err := githubapp.New(&auth.AppConfig{ClientID: "Iv1.ownci", PEM: pem}, base)
	if err != nil {
		t.Fatal(err)
	}
	return mergebotgithub.New(client)
}

func ownCIFixtureJSON(t *testing.T, name string) map[string]any {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(ownCIFixture, name))
	if err != nil {
		t.Fatal(err)
	}
	var value map[string]any
	if err := json.Unmarshal(data, &value); err != nil {
		t.Fatal(err)
	}
	return value
}

var ownCIStreamOnce = sync.OnceValues(func() ([]byte, error) {
	file, err := os.Open(filepath.Join(ownCIFixture, "bep-without-named-sets.json.gz"))
	if err != nil {
		return nil, err
	}
	defer file.Close()
	unzipped, err := gzip.NewReader(file)
	if err != nil {
		return nil, err
	}
	return io.ReadAll(unzipped)
})

func ownCIBuildStream(t *testing.T) []byte {
	t.Helper()
	stream, err := ownCIStreamOnce()
	if err != nil {
		t.Fatal(err)
	}
	return bytes.Clone(stream)
}

func withLines(stream []byte, lines ...string) []byte {
	for _, line := range lines {
		stream = append(append(stream, line...), '\n')
	}
	return stream
}

const ownCIBuildSucceeded = `{"id":{"buildFinished":{}},"finished":{"exitCode":{"name":"SUCCESS"}}}`

const cutLine = `{"id":{"progress":{"opaqueCount":99999}},"progress":{"stderr":"[2,800 / 9,144] Compiling`

// ownCIOptions is the optionsParsed event of each Bazel invocation of the job: test-build, test and
// build all take bazel_flags, which name the comparison kind and base.
const ownCIOptions = `{"id":{"optionsParsed":{}},"optionsParsed":{"cmdLine":["--repo_env=LEGION_BASE_SHA=` + ownCIBase + `","--repo_env=LEGION_BASE_KIND=pull-request"]}}`

// The start of the test invocation of ownCITestRun: before the fixture's bazel build started
// (2026-12-25T00:18:39.576Z), as a pull request's job runs them, and after it, as a run that built
// first runs them.
const (
	ownCITestStart      = "2026-12-25T00:14:00Z"
	ownCITestAfterBuild = "2026-12-25T00:40:00Z"
)

// ownCITestRun is a bazel test stream written to its end, which lines close.
func ownCITestRun(lines ...string) []byte {
	return withLines(nil, append([]string{`{"id":{"started":{}},"started":{"uuid":"test","command":"test","startTime":"` + ownCITestStart + `"}}`, ownCIOptions,
		`{"id":{"targetCompleted":{"label":"//packages/envoy/checknames:checknames_test"}},"completed":{"success":true}}`}, lines...)...)
}

// afterBuild is stream, started after the fixture's bazel build.
func afterBuild(stream []byte) []byte {
	return bytes.ReplaceAll(stream, []byte(ownCITestStart), []byte(ownCITestAfterBuild))
}

// ownCITestStream is a bazel test stream that the limit cut after lines.
func ownCITestStream(lines ...string) []byte {
	return append(ownCITestRun(lines...), cutLine...)
}

// ownCITestOutcome is the result and summary of the test of ownCITestRun, of status.
func ownCITestOutcome(status string) []string {
	return []string{
		fmt.Sprintf(`{"id":{"testResult":{"label":"//packages/envoy/checknames:checknames_test","run":1,"shard":1,"attempt":1,"configuration":{"id":"k8"}}},"testResult":{"status":%q}}`, status),
		fmt.Sprintf(`{"id":{"testSummary":{"label":"//packages/envoy/checknames:checknames_test","configuration":{"id":"k8"}}},"testSummary":{"overallStatus":%q}}`, status),
	}
}

// ownCIStopAborted is a target that Bazel aborted with reason when its client cancelled the command.
func ownCIStopAborted(reason string) string {
	return fmt.Sprintf(`{"id":{"targetCompleted":{"label":"//packages/envoy/x:x_test","configuration":{"id":"k8"}}},"aborted":{"reason":%q,"description":"Build was interrupted."}}`, reason)
}

// ownCIInterrupted is Bazel's finish of a command its client cancelled.
const ownCIInterrupted = `{"id":{"buildFinished":{}},"finished":{"exitCode":{"name":"INTERRUPTED","code":8}}}`

// The finished events of a bazel test whose test failed, which found no eligible test (ci.yaml
// passes exit 4), and which stopped on an error of the runner with no target or test failed.
const (
	ownCITestsFailed       = `{"id":{"buildFinished":{}},"finished":{"exitCode":{"name":"TESTS_FAILED","code":3}}}`
	ownCINoTestsFound      = `{"id":{"buildFinished":{}},"finished":{"exitCode":{"name":"NO_TESTS_FOUND","code":4}}}`
	ownCIEnvironmentFailed = `{"id":{"buildFinished":{}},"finished":{"exitCode":{"name":"LOCAL_ENVIRONMENTAL_ERROR","code":36}}}`
)

type ownCIEventRecord struct {
	Number           int
	BaseRef, BaseSHA string
}

// file is the record of the event, as ci.yaml writes it: head_sha is the commit the job tested.
func (e ownCIEventRecord) file() []byte {
	data, _ := json.Marshal(map[string]any{"pull_request": e.Number, "base_ref": e.BaseRef, "base_sha": e.BaseSHA,
		"head_sha": ownCITested, "kind": "pull-request", "base": e.BaseSHA})
	return data
}

// ownCIEndingFiles is each Bazel stream of the job and CI's record of how its command ended.
var ownCIEndingFiles = [][2]string{
	{"test-build.json", "ci-failed-targets-test-build.json"},
	{"bep.json", "ci-failed-targets.json"},
	{"build.json", "ci-failed-targets-build.json"},
}

// ownCIRecordChange alters CI's record of how a Bazel command ended, by the record's file name. A
// nil change leaves the record out of the artifact.
type ownCIRecordChange struct {
	file   string
	change func(record map[string]any)
}

// withEndings is files with CI's record of how each Bazel command of run ("<repo>/<run>/<attempt>/
// <job>") ended, as .github/scripts/ci-build-and-test.sh writes them, where files holds none: the
// command of the stream the deadline stopped timed out, which is the stream with no finished
// event, the latest started of several, or else the last the job writes. The command of each
// other stream exited, and a command with no stream did not start. A test-build is recorded only
// where it left a stream, and the build always, but for a build that let no test start, whose
// stream is bep.json. changes then alter the records.
func withEndings(files map[string][]byte, run string, changes []ownCIRecordChange) map[string][]byte {
	files = maps.Clone(files)
	var unfinished []string
	stopped, base := "", ownCIBase
	for _, f := range slices.Backward(ownCIEndingFiles) {
		if stream, held := files[f[0]]; held {
			stopped = cmp.Or(stopped, f[0])
			base = cmp.Or(ownCIStreamBase(stream), base)
			if !bytes.Contains(stream, []byte(`"finished":{`)) {
				unfinished = append(unfinished, f[0])
			}
		}
	}
	if len(unfinished) > 0 {
		stopped = slices.MaxFunc(unfinished, func(a, b string) int {
			return ownCIStreamStart(files[a]).Compare(ownCIStreamStart(files[b]))
		})
	}
	for _, f := range ownCIEndingFiles {
		if _, given := files[f[1]]; given {
			continue
		}
		stream, held := files[f[0]]
		record := map[string]any{"version": 1, "producer": "github-actions", "run_id": run, "head_sha": ownCITested,
			"base_sha": cmp.Or(ownCIStreamBase(stream), base), "command": nil, "termination": "not_started", "exit_code": nil,
			"events_read": false, "failed_targets": []any{}, "event_file": "missing"}
		if held {
			record["command"], record["termination"], record["exit_code"], record["events_read"], record["event_file"] =
				ownCIStreamCommand(stream), "exited", 0, true, "complete"
		}
		if f[0] == stopped {
			record["termination"], record["exit_code"], record["event_file"] = "timed_out", 124, "incomplete"
		}
		kept := held || f[0] == "bep.json" || f[0] == "build.json" && ownCIStreamCommand(files["bep.json"]) != "build"
		i := slices.IndexFunc(changes, func(c ownCIRecordChange) bool { return c.file == f[1] })
		switch {
		case i >= 0 && changes[i].change == nil, i < 0 && !kept:
			continue
		case i >= 0:
			changes[i].change(record)
		}
		files[f[1]], _ = json.Marshal(record)
	}
	return files
}

// ownCIStreamCommand is the command a Bazel stream started, or "" for no stream.
func ownCIStreamCommand(stream []byte) string {
	_, started, _ := bytes.Cut(stream, []byte(`"started":{`))
	_, command, found := bytes.Cut(started, []byte(`"command":"`))
	if !found {
		return ""
	}
	command, _, _ = bytes.Cut(command, []byte(`"`))
	return string(command)
}

// ownCIStreamStart is the start of the command of a Bazel stream, or zero.
func ownCIStreamStart(stream []byte) time.Time {
	_, start, _ := bytes.Cut(stream, []byte(`"startTime":"`))
	start, _, _ = bytes.Cut(start, []byte(`"`))
	at, _ := time.Parse(time.RFC3339Nano, string(start))
	return at
}

// ownCIStreamBase is the base a Bazel stream's options name, or "".
func ownCIStreamBase(stream []byte) string {
	_, base, _ := bytes.Cut(stream, []byte("--repo_env=LEGION_BASE_SHA="))
	if len(base) < 40 {
		return ""
	}
	return string(base[:40])
}

func ownCIArtifactZip(t *testing.T, files map[string][]byte) []byte {
	t.Helper()
	oom, err := os.ReadFile(filepath.Join(ownCIFixture, "oom-kills.json"))
	if err != nil {
		t.Fatal(err)
	}
	files = maps.Clone(files)
	files["oom-kills.json"] = oom
	var out bytes.Buffer
	z := zip.NewWriter(&out)
	for name, data := range files {
		f, err := z.CreateHeader(&zip.FileHeader{Name: name, Method: zip.Store})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

// timeout is a run of ci whose job failed in its step Build and test, with an artifact that holds
// files and CI's record of how each Bazel command ended (withEndings, which changes alter). Where
// base is set, the commit the job tested is GitHub's merge of the head into base, and the event's
// base_sha (ownCIEventRecord) is base.
func (w *ownCIWorld) timeout(t *testing.T, run map[string]any, files map[string][]byte, base string, changes ...ownCIRecordChange) {
	t.Helper()
	id := int64(run["id"].(float64))
	attempt := int(run["run_attempt"].(float64))
	head := run["head_sha"].(string)
	jobs := ownCIFixtureJSON(t, "jobs-attempt-1.json")
	for _, job := range jobs["jobs"].([]any) {
		job := job.(map[string]any)
		job["head_sha"], job["run_attempt"] = head, attempt
	}
	w.runs = append(w.runs, run)
	w.latest[id] = run
	w.jobs[fmt.Sprintf("%d/%d", id, attempt)] = jobs
	zipped := ownCIArtifactZip(t, withEndings(files, fmt.Sprintf("%s/%d/%d/ci", ownCIRepo, id, attempt), changes))
	artifact := ownCIFixtureJSON(t, "artifacts.json")["artifacts"].([]any)[0].(map[string]any)
	artifactID := int64(ownCIArtifact)
	if id != ownCIRun {
		artifactID = id + 9
		artifact["id"] = artifactID
		artifact["workflow_run"].(map[string]any)["id"] = id
		artifact["workflow_run"].(map[string]any)["head_sha"] = head
	}
	artifact["size_in_bytes"] = len(zipped)
	artifact["digest"] = fmt.Sprintf("sha256:%x", sha256.Sum256(zipped))
	w.artifacts[id] = []map[string]any{artifact}
	w.zips[artifactID] = zipped
	if base != "" {
		w.commits[ownCITested] = []string{base, head}
		w.mergeBases[base+"..."+base] = base
	}
}

func mustRead(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func fixtureRun(t *testing.T) map[string]any {
	t.Helper()
	return ownCIFixtureJSON(t, "run.json")
}

func ownCIRunOf(id int64, attempt int, head, branch, status, conclusion string, created time.Time, numbers ...int) map[string]any {
	prs := []any{}
	for _, n := range numbers {
		prs = append(prs, map[string]any{"number": n})
	}
	run := map[string]any{"id": float64(id), "run_attempt": float64(attempt), "head_sha": head, "head_branch": branch, "event": "pull_request",
		"path": ".github/workflows/ci.yaml", "status": status, "created_at": created.Format(time.RFC3339),
		"run_started_at": created.Add(time.Duration(attempt-1) * time.Hour).Format(time.RFC3339), "updated_at": created.Add(30 * time.Minute).Format(time.RFC3339),
		"pull_requests": prs}
	if conclusion != "" {
		run["conclusion"] = conclusion
	}
	return run
}

func ciJobs(attempt int, head, conclusion string, checkRun int64, steps ...[2]string) map[string]any {
	listed := []any{}
	for _, step := range steps {
		listed = append(listed, map[string]any{"name": step[0], "status": "completed", "conclusion": step[1]})
	}
	return map[string]any{"total_count": 1, "jobs": []any{map[string]any{
		"name": "ci", "run_attempt": attempt, "head_sha": head, "status": "completed", "conclusion": conclusion,
		"check_run_url": fmt.Sprintf("https://api.github.com/repos/%s/check-runs/%d", ownCIRepo, checkRun), "steps": listed,
	}}}
}

var (
	passedSteps     = [][2]string{{"Set up job", "success"}, {"Build and test", "success"}, {"Collect test reports", "success"}, {"Complete job", "success"}}
	otherStepFailed = [][2]string{{"Set up job", "success"}, {"Check test inventory against the comparison base", "failure"}, {"Build and test", "skipped"}, {"Complete job", "success"}}
	onlyBuildFailed = [][2]string{{"Set up job", "success"}, {"Build and test", "failure"}, {"Collect test reports", "success"}, {"Complete job", "success"}}
)

func (w *ownCIWorld) finished(run map[string]any, jobs map[string]any) {
	id := int64(run["id"].(float64))
	w.runs = append(w.runs, run)
	w.latest[id] = run
	w.jobs[fmt.Sprintf("%d/%d", id, int(run["run_attempt"].(float64)))] = jobs
}

func ownCIPullRequest(number int, head, headRef, baseRef string) mergewindow.PullRequest {
	return mergewindow.PullRequest{Number: number, Head: head, FactsHead: head, ChecksHead: head, HeadRef: headRef, BaseRef: baseRef,
		Approvals: []mergewindow.Approval{{Reviewer: "alice", Commit: head}}, PassedChecks: []string{"private-names"}, SuccessfulChecks: []string{"private-names"},
		Mergeable: mergewindow.MergeableYes, Rank: mergewindow.DeliveryRank{Known: true}}
}

func TestOwnCILateDraftRuns(t *testing.T) {
	t.Parallel()
	const (
		head     = "a835b906c371dc09916b3f6b4e1afe173a394d26"
		number   = 15188
		realRun  = 52336673749
		draftRun = 52336976012
	)
	realCreated := time.Date(2026, 12, 28, 16, 26, 46, 0, time.UTC)
	draftCreated := time.Date(2026, 12, 28, 16, 28, 27, 0, time.UTC)
	run := func(id int64, attempt int, status, conclusion string, created time.Time) map[string]any {
		return ownCIRunOf(id, attempt, head, "draft-run-test", status, conclusion, created, number)
	}
	addDraft := func(t *testing.T, w *ownCIWorld, id int64, editJobs func(map[string]any)) map[string]any {
		t.Helper()
		var jobs map[string]any
		path := "testdata/own-ci-run-52336976012/jobs-attempt-1.json"
		if err := json.Unmarshal(mustRead(t, path), &jobs); err != nil {
			t.Fatal(err)
		}
		listed := run(id, 1, "completed", "skipped", draftCreated)
		if editJobs != nil {
			editJobs(jobs)
		}
		w.finished(listed, jobs)
		return listed
	}
	passed := mergebot.OwnCI{State: mergebot.OwnCIPassed, Run: realRun}
	draftOnly := mergebot.OwnCI{State: mergebot.OwnCINotPassed, Run: draftRun, Why: "no_ci_job"}
	for _, row := range []struct {
		name, status, conclusion string
		attempt                  int
		olderPass, secondDraft   bool
		checkCache               bool
		editDraftJobs            func(map[string]any)
		want                     mergebot.OwnCI
	}{
		{name: "draft_after_green_rerun", status: "completed", conclusion: "success", attempt: 2, checkCache: true, want: passed},
		{name: "draft_after_red", status: "completed", conclusion: "failure", attempt: 1, olderPass: true,
			want: mergebot.OwnCI{State: mergebot.OwnCINotPassed, Run: realRun, Why: "no_record"}},
		{name: "draft_after_cancelled", status: "completed", conclusion: "cancelled", attempt: 1, olderPass: true,
			want: mergebot.OwnCI{State: mergebot.OwnCINotPassed, Run: realRun, Why: "cancelled"}},
		{name: "draft_after_running", status: "in_progress", attempt: 2, olderPass: true,
			want: mergebot.OwnCI{State: mergebot.OwnCINotPassed, Run: realRun, Why: "unfinished"}},
		{name: "draft_only", want: draftOnly},
		{name: "two_drafts_after_green", status: "completed", conclusion: "success", attempt: 2, secondDraft: true, want: passed},
		{name: "skipped_run_with_no_jobs", olderPass: true, want: draftOnly, editDraftJobs: func(jobs map[string]any) {
			jobs["total_count"], jobs["jobs"] = 0, []any{}
		}},
		{name: "skipped_ci_job", olderPass: true, want: mergebot.OwnCI{State: mergebot.OwnCINotPassed, Run: draftRun, Why: "skipped"},
			editDraftJobs: func(jobs map[string]any) {
				jobs["jobs"].([]any)[0].(map[string]any)["name"] = mergebot.CICheck
			}},
		{name: "skipped_run_with_a_job_that_ran", olderPass: true, want: draftOnly, editDraftJobs: func(jobs map[string]any) {
			listed := jobs["jobs"].([]any)
			finished := maps.Clone(listed[0].(map[string]any))
			finished["name"], finished["conclusion"] = "a second job", "success"
			jobs["total_count"], jobs["jobs"] = 2, append(listed, finished)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := newOwnCIWorld()
			if row.olderPass {
				w.finished(run(realRun-1, 1, "completed", "success", realCreated.Add(-time.Minute)), ciJobs(1, head, "success", 161869143537, passedSteps...))
			}
			if row.status == "completed" {
				check, steps := int64(161874226933), passedSteps
				switch row.conclusion {
				case "failure":
					check, steps = 161848033409, onlyBuildFailed
				case "cancelled":
					check, steps = 161869143538, nil
				}
				w.finished(run(realRun, row.attempt, row.status, row.conclusion, realCreated), ciJobs(row.attempt, head, row.conclusion, check, steps...))
			} else if row.status == "in_progress" {
				w.runs = append(w.runs, run(realRun, row.attempt, row.status, "", realCreated))
			}
			draft := addDraft(t, w, draftRun, row.editDraftJobs)
			if row.secondDraft {
				addDraft(t, w, draftRun+1, nil)
			}

			reads := ownCIReads(t, w)
			read := func() mergebot.OwnCI { return reads.OwnCI(t.Context(), ownCIRepo, number, head, "main") }
			if got := read(); got != row.want {
				t.Fatalf("OwnCI = %+v, want %+v", got, row.want)
			}
			if row.checkCache {
				before := w.count("jobs")
				if got := read(); got != passed || w.count("jobs") != before {
					t.Fatalf("reread = %+v with %d more job requests, want the kept pass", got, w.count("jobs")-before)
				}
				w.mu.Lock()
				w.runs = []map[string]any{draft}
				w.mu.Unlock()
				if got := read(); got != draftOnly {
					t.Fatalf("after the real run left the listing, OwnCI = %+v, want %+v", got, draftOnly)
				}
			}
		})
	}
}

// TestMergeBotReadyCIStoppedAtItsLimit is c-timeout-ready's test of the bot (INFRA-7964's R16):
// each case reads the fact on the pull request's own ci from GitHub as the case holds it, through
// mergebotgithub's reader, and every other readiness fact holds. Ready decides admission, holders
// (WouldTake) and the recheck before each merge alike, and each case also asks WouldTake, which
// reads the fact through the bot's own read of the issue's results.
func TestMergeBotReadyCIStoppedAtItsLimit(t *testing.T) {
	t.Parallel()
	event := ownCIEventRecord{Number: ownCINumber, BaseRef: "main", BaseSHA: ownCIBase}
	fixture := func(t *testing.T, w *ownCIWorld, files map[string][]byte, changes ...ownCIRecordChange) {
		t.Helper()
		w.timeout(t, fixtureRun(t), files, ownCIBase, changes...)
	}
	timeoutFiles := func(t *testing.T) map[string][]byte {
		return map[string][]byte{"bep.json": ownCIBuildStream(t), "event.json": event.file()}
	}
	// withRecord is the stop at the limit of timeoutFiles, where change alters CI's record file of
	// how a Bazel command ended.
	withRecord := func(file string, change func(record map[string]any)) func(*testing.T, *ownCIWorld) {
		return func(t *testing.T, w *ownCIWorld) { fixture(t, w, timeoutFiles(t), ownCIRecordChange{file, change}) }
	}
	set := func(field string, value any) func(map[string]any) {
		return func(record map[string]any) { record[field] = value }
	}
	failedTarget := []any{map[string]any{"kind": "build_failure", "label": "//packages/envoy/x:x_test", "phase": "build", "status": "FAILED_TO_BUILD"}}
	testsPassed := func() []byte { return ownCITestRun(append(ownCITestOutcome("PASSED"), ownCIBuildSucceeded)...) }
	// rerun is attempt 2 of the fixture's run, which started an hour after attempt 1; its artifact
	// was made after it started where made is set.
	rerun := func(made bool, changes ...ownCIRecordChange) func(*testing.T, *ownCIWorld) {
		return func(t *testing.T, w *ownCIWorld) {
			run := fixtureRun(t)
			run["run_attempt"] = float64(2)
			run["run_started_at"] = ownCIStart.Add(time.Hour).Format(time.RFC3339)
			w.timeout(t, run, timeoutFiles(t), ownCIBase, changes...)
			if made {
				w.artifacts[ownCIRun][0]["created_at"] = ownCIStart.Add(2 * time.Hour).Format(time.RFC3339)
			}
		}
	}
	withJob := func(green bool, change func(run, job map[string]any)) func(*testing.T, *ownCIWorld) {
		return func(t *testing.T, w *ownCIWorld) {
			if green {
				w.finished(ownCIRunOf(ownCIRun, 1, ownCIHead, ownCIHeadBranch, "completed", "success", ownCIStart, ownCINumber),
					ciJobs(1, ownCIHead, "success", ownCICheckRun, passedSteps...))
			} else {
				fixture(t, w, timeoutFiles(t))
			}
			jobs := w.jobs[fmt.Sprintf("%d/1", ownCIRun)].(map[string]any)
			change(w.runs[0], jobs["jobs"].([]any)[0].(map[string]any))
		}
	}
	withStep := func(green bool, name, field string, value any) func(*testing.T, *ownCIWorld) {
		return withJob(green, func(_, job map[string]any) {
			for _, entry := range job["steps"].([]any) {
				step := entry.(map[string]any)
				if step["name"] == name {
					step[field] = value
					return
				}
			}
		})
	}
	withTestOutcomes := func(result, summary string) func(*testing.T, *ownCIWorld) {
		return func(t *testing.T, w *ownCIWorld) {
			fixture(t, w, map[string][]byte{"event.json": event.file(), "build.json": withLines(ownCIBuildStream(t), ownCIBuildSucceeded),
				"bep.json": afterBuild(ownCITestStream(
					fmt.Sprintf(`{"id":{"testResult":{"label":"//:x","run":1,"shard":1,"attempt":1,"configuration":{"id":"k8"}}},"testResult":{"status":%q}}`, result),
					fmt.Sprintf(`{"id":{"testSummary":{"label":"//:x","configuration":{"id":"k8"}}},"testSummary":{"overallStatus":%q}}`, summary)))})
		}
	}
	// withStreams is a stop at the limit whose artifact holds the record of the event, the Bazel
	// streams that files makes and CI's record of how each command ended, which changes alter.
	withStreams := func(files func(*testing.T) map[string][]byte, changes ...ownCIRecordChange) func(*testing.T, *ownCIWorld) {
		return func(t *testing.T, w *ownCIWorld) {
			streams := files(t)
			streams["event.json"] = event.file()
			fixture(t, w, streams, changes...)
		}
	}
	type row struct {
		name     string
		world    func(*testing.T, *ownCIWorld)
		pr       func(*mergewindow.PullRequest)
		required []string
		results  mergebot.IssueResults
		want     ownCIWant
		why      string
		check    func(*testing.T, *ownCIWorld, mergebotgithub.Reads, mergewindow.PullRequest)
	}
	rows := []row{
		{name: "passed", want: ownCIReady, world: func(t *testing.T, w *ownCIWorld) {
			w.finished(ownCIRunOf(1001, 1, ownCIHead, ownCIHeadBranch, "completed", "success", ownCIStart, ownCINumber), ciJobs(1, ownCIHead, "success", 1008, passedSteps...))
		}},
		{name: "stopped_at_limit_not_required", want: ownCIReady, world: func(t *testing.T, w *ownCIWorld) { fixture(t, w, timeoutFiles(t)) },
			check: func(t *testing.T, w *ownCIWorld, reads mergebotgithub.Reads, pr mergewindow.PullRequest) {
				before := map[string]int{}
				for _, kind := range []string{"runs", "jobs", "artifacts", "zip", "run", "commit", "compare"} {
					before[kind] = w.count(kind)
				}
				if fact := reads.OwnCI(t.Context(), ownCIRepo, pr.Number, pr.Head, pr.BaseRef); fact.State != mergebot.OwnCIStoppedAtLimit {
					t.Fatalf("a second read answered %+v", fact)
				}
				for kind, n := range before {
					want := n
					if kind == "runs" {
						want++
					}
					if got := w.count(kind); got != want {
						t.Errorf("a second read of the finished run made %d %s reads, want %d: a complete read is kept", got-n, kind, want-n)
					}
				}
			}},
		{name: "stopped_at_limit_required", want: ownCINotReady, required: []string{"ci", "private-names"},
			world: func(t *testing.T, w *ownCIWorld) { fixture(t, w, timeoutFiles(t)) },
			pr:    func(p *mergewindow.PullRequest) { p.FailedChecks = []string{"ci"} }},
		// A newer draft run at the head that skipped every job (#15400) does not hide the stop.
		{name: "stopped_at_limit_then_skipped_draft_run", want: ownCIReady, world: func(t *testing.T, w *ownCIWorld) {
			fixture(t, w, timeoutFiles(t))
			var jobs map[string]any
			if err := json.Unmarshal(mustRead(t, "testdata/own-ci-run-52336976012/jobs-attempt-1.json"), &jobs); err != nil {
				t.Fatal(err)
			}
			jobs["jobs"].([]any)[0].(map[string]any)["head_sha"] = ownCIHead
			w.finished(ownCIRunOf(ownCIRun+1, 1, ownCIHead, ownCIHeadBranch, "completed", "skipped", ownCIStart.Add(time.Minute), ownCINumber), jobs)
		}, check: func(t *testing.T, w *ownCIWorld, reads mergebotgithub.Reads, pr mergewindow.PullRequest) {
			want := mergebot.OwnCI{State: mergebot.OwnCIStoppedAtLimit, Run: ownCIRun}
			if fact := reads.OwnCI(t.Context(), ownCIRepo, pr.Number, pr.Head, pr.BaseRef); fact != want {
				t.Errorf("the fact on its own ci is %+v; want %+v", fact, want)
			}
			if got := w.count("jobs"); got != 2 {
				t.Errorf("read the jobs of %d runs, want 2: the draft run and the stopped run", got)
			}
		}},
		// CI's own record of how each Bazel command ended (ci-failed-targets*.json) decides the stop.
		{name: "record_missing", want: ownCINotReady, why: "no_timeout", world: withRecord("ci-failed-targets.json", nil)},
		{name: "stop_without_record_of_tests", want: ownCIUnreadFact, why: "ending_record", world: withStreams(func(t *testing.T) map[string][]byte {
			return map[string][]byte{"test-build.json": ownCIBuildStream(t)}
		}, ownCIRecordChange{"ci-failed-targets.json", nil})},
		// A job that failed before it wrote the event's record or started Bazel.
		{name: "failed_before_bazel", want: ownCINotReady, why: "no_timeout", world: func(t *testing.T, w *ownCIWorld) {
			fixture(t, w, map[string][]byte{})
		}},
		{name: "no_artifact", want: ownCINotReady, why: "no_record", world: func(t *testing.T, w *ownCIWorld) {
			fixture(t, w, timeoutFiles(t))
			w.artifacts[ownCIRun] = nil
		}},
		{name: "artifact_expired", want: ownCINotReady, why: "record_expired", world: func(t *testing.T, w *ownCIWorld) {
			fixture(t, w, timeoutFiles(t))
			w.artifacts[ownCIRun][0]["expired"] = true
		}},
		{name: "artifact_expired_without_run", want: ownCINotReady, why: "record_expired", world: func(t *testing.T, w *ownCIWorld) {
			fixture(t, w, timeoutFiles(t))
			w.artifacts[ownCIRun][0]["expired"] = true
			delete(w.artifacts[ownCIRun][0], "workflow_run")
		}},
		{name: "record_unreadable", want: ownCIUnreadFact, why: "ending_record", world: func(t *testing.T, w *ownCIWorld) {
			files := timeoutFiles(t)
			files["ci-failed-targets.json"] = []byte(`{"version":1,`)
			fixture(t, w, files)
		}},
		{name: "record_of_other_version", want: ownCIUnreadFact, why: "ending_record", world: withRecord("ci-failed-targets.json", set("version", 2))},
		{name: "record_of_other_producer", want: ownCIUnreadFact, why: "ending_record", world: withRecord("ci-failed-targets.json", set("producer", "local"))},
		{name: "record_of_other_attempt", want: ownCIUnreadFact, why: "ending_record",
			world: withRecord("ci-failed-targets.json", set("run_id", fmt.Sprintf("%s/%d/2/ci", ownCIRepo, ownCIRun)))},
		{name: "record_of_other_job", want: ownCIUnreadFact, why: "ending_record",
			world: withRecord("ci-failed-targets.json", set("run_id", fmt.Sprintf("%s/%d/1/main-cache", ownCIRepo, ownCIRun)))},
		{name: "record_of_other_commit", want: ownCIUnreadFact, why: "ending_record", world: withRecord("ci-failed-targets.json", set("head_sha", ownCIHead))},
		{name: "record_without_failed_targets", want: ownCIUnreadFact, why: "ending_record",
			world: withRecord("ci-failed-targets.json", func(record map[string]any) { delete(record, "failed_targets") })},
		{name: "record_names_failed_target", want: ownCINotReady, why: "failed_target", world: withRecord("ci-failed-targets.json", set("failed_targets", failedTarget))},
		{name: "earlier_record_names_failed_target", want: ownCINotReady, why: "failed_target", world: withStreams(func(t *testing.T) map[string][]byte {
			return map[string][]byte{"test-build.json": withLines(ownCIBuildStream(t), `{"id":{"buildFinished":{}},"finished":{"exitCode":{"name":"BUILD_FAILURE","code":1}}}`),
				"bep.json": afterBuild(ownCITestStream())}
		}, ownCIRecordChange{"ci-failed-targets-test-build.json", set("failed_targets", failedTarget)})},
		{name: "interrupted_not_timed_out", want: ownCINotReady, why: "no_timeout", world: withRecord("ci-failed-targets.json", set("termination", "interrupted"))},
		// GRAPH's run 52258862102 attempt 1: the record of a stop before #15187 holds no events_read,
		// and its termination is interrupted.
		{name: "record_before_events_read", want: ownCINotReady, why: "no_timeout", world: withRecord("ci-failed-targets.json", func(record map[string]any) {
			record["termination"], record["exit_code"] = "interrupted", 137
			delete(record, "events_read")
		})},
		{name: "timed_out_without_events_read", want: ownCINotReady, why: "events_unread",
			world: withRecord("ci-failed-targets.json", func(record map[string]any) { delete(record, "events_read") })},
		{name: "timed_out_events_unread", want: ownCINotReady, why: "events_unread", world: withRecord("ci-failed-targets.json", set("events_read", false))},
		{name: "two_records_timed_out", want: ownCIUnreadFact, why: "ending_records", world: withStreams(func(t *testing.T) map[string][]byte {
			return map[string][]byte{"bep.json": testsPassed(), "build.json": ownCIBuildStream(t)}
		}, ownCIRecordChange{"ci-failed-targets.json", set("termination", "timed_out")})},
		{name: "record_of_other_termination", want: ownCIUnreadFact, why: "ending_records", world: withStreams(func(t *testing.T) map[string][]byte {
			return map[string][]byte{"bep.json": testsPassed(), "build.json": ownCIBuildStream(t)}
		}, ownCIRecordChange{"ci-failed-targets.json", set("termination", "interrupted")})},
		{name: "record_not_started_with_stream", want: ownCIUnreadFact, why: "ending_streams", world: withStreams(func(t *testing.T) map[string][]byte {
			return map[string][]byte{"bep.json": testsPassed(), "build.json": ownCIBuildStream(t)}
		}, ownCIRecordChange{"ci-failed-targets.json", func(record map[string]any) { record["termination"], record["command"] = "not_started", nil }})},
		{name: "stream_without_record", want: ownCIUnreadFact, why: "ending_streams", world: withStreams(func(t *testing.T) map[string][]byte {
			return map[string][]byte{"build.json": withLines(ownCIBuildStream(t), ownCIBuildSucceeded), "bep.json": afterBuild(ownCITestStream())}
		}, ownCIRecordChange{"ci-failed-targets-build.json", nil})},
		// A test that ended (exit 37) before Bazel wrote bep.json, then a build that the limit stopped.
		{name: "test_exited_without_stream", want: ownCINotReady, why: "exited_without_stream", world: withStreams(func(t *testing.T) map[string][]byte {
			return map[string][]byte{"build.json": ownCIBuildStream(t)}
		}, ownCIRecordChange{"ci-failed-targets.json", func(record map[string]any) {
			record["termination"], record["command"], record["exit_code"] = "exited", "test", 37
		}})},
		// The deadline stopped the build before Bazel wrote build.json.
		{name: "timed_out_without_stream", want: ownCIUnreadFact, why: "ending_streams", world: withStreams(func(t *testing.T) map[string][]byte {
			return map[string][]byte{"bep.json": testsPassed()}
		}, ownCIRecordChange{"ci-failed-targets.json", set("termination", "exited")}, ownCIRecordChange{"ci-failed-targets-build.json", func(record map[string]any) {
			record["termination"], record["command"], record["exit_code"], record["events_read"] = "timed_out", "build", 124, true
		}})},
		{name: "stopped_record_names_other_command", want: ownCIUnreadFact, why: "ending_streams", world: withRecord("ci-failed-targets.json", set("command", "test"))},
		{name: "exited_record_names_other_command", want: ownCIUnreadFact, why: "ending_streams", world: withStreams(func(t *testing.T) map[string][]byte {
			return map[string][]byte{"bep.json": testsPassed(), "build.json": ownCIBuildStream(t)}
		}, ownCIRecordChange{"ci-failed-targets.json", set("command", "build")})},
		{name: "record_names_other_base", want: ownCIUnreadFact, why: "ending_base", world: withRecord("ci-failed-targets.json", set("base_sha", ownCILowerBase))},
		{name: "record_without_base", want: ownCIUnreadFact, why: "ending_base",
			world: withRecord("ci-failed-targets.json", func(record map[string]any) { delete(record, "base_sha") })},
		{name: "not_started_record_names_other_base", want: ownCIUnreadFact, why: "ending_base", world: withStreams(func(t *testing.T) map[string][]byte {
			return map[string][]byte{"test-build.json": ownCIBuildStream(t)}
		}, ownCIRecordChange{"ci-failed-targets.json", set("base_sha", ownCILowerBase)})},
		// The job tested GitHub's merge of the head into the base the streams name, and the event
		// named that base or one before it.
		{name: "tested_commit_of_other_head", want: ownCIUnreadFact, why: "tested_commit", world: func(t *testing.T, w *ownCIWorld) {
			fixture(t, w, timeoutFiles(t))
			w.commits[ownCITested] = []string{ownCIBase, ownCIOtherHead}
		}},
		{name: "tested_commit_on_other_base", want: ownCIUnreadFact, why: "tested_commit", world: func(t *testing.T, w *ownCIWorld) {
			fixture(t, w, timeoutFiles(t))
			w.commits[ownCITested] = []string{ownCILowerBase, ownCIHead}
		}},
		{name: "tested_commit_not_a_merge", want: ownCIUnreadFact, why: "tested_commit", world: func(t *testing.T, w *ownCIWorld) {
			fixture(t, w, timeoutFiles(t))
			w.commits[ownCITested] = []string{ownCIBase}
		}},
		{name: "tested_commit_unread", want: ownCIUnreadFact, why: "tested_commit", world: func(t *testing.T, w *ownCIWorld) {
			fixture(t, w, timeoutFiles(t))
			w.commits[ownCITested] = nil
		}},
		{name: "event_base_before_tested_base", want: ownCIReady, world: func(t *testing.T, w *ownCIWorld) {
			fixture(t, w, map[string][]byte{"bep.json": ownCIBuildStream(t), "event.json": ownCIEventRecord{Number: ownCINumber, BaseRef: "main", BaseSHA: ownCIEventBase}.file()})
			w.mergeBases[ownCIEventBase+"..."+ownCIBase] = ownCIEventBase
		}},
		{name: "event_base_after_tested_base", want: ownCIUnreadFact, why: "base", world: func(t *testing.T, w *ownCIWorld) {
			fixture(t, w, map[string][]byte{"bep.json": ownCIBuildStream(t), "event.json": ownCIEventRecord{Number: ownCINumber, BaseRef: "main", BaseSHA: ownCIEventBase}.file()})
			w.mergeBases[ownCIEventBase+"..."+ownCIBase] = ownCIBase
		}},
		{name: "event_record_without_tested_commit", want: ownCIUnreadFact, why: "event_record", world: func(t *testing.T, w *ownCIWorld) {
			fixture(t, w, map[string][]byte{"bep.json": ownCIBuildStream(t),
				"event.json": bytes.Replace(event.file(), []byte(`"head_sha":"`+ownCITested+`"`), []byte(`"head_sha":""`), 1)})
		}},
		// The streams of a real stop: Bazel aborts what the deadline left with the stop's own reason
		// and finishes the command as interrupted.
		{name: "tests_stopped_interrupted", want: ownCIReady, world: withStreams(func(t *testing.T) map[string][]byte {
			return map[string][]byte{"bep.json": ownCITestRun(ownCIStopAborted("USER_INTERRUPTED"), ownCIInterrupted)}
		})},
		{name: "test_build_stopped_interrupted", want: ownCIReady, world: withStreams(func(t *testing.T) map[string][]byte {
			return map[string][]byte{"test-build.json": withLines(ownCIBuildStream(t), ownCIStopAborted("USER_INTERRUPTED"), ownCIInterrupted)}
		})},
		// A pull request's last build runs with --keep_going=0, where Bazel aborts the targets the
		// stop left as INCOMPLETE.
		{name: "last_build_stopped_incomplete", want: ownCIReady, world: withStreams(func(t *testing.T) map[string][]byte {
			return map[string][]byte{"bep.json": testsPassed(), "build.json": withLines(ownCIBuildStream(t), ownCIStopAborted("INCOMPLETE"), ownCIInterrupted)}
		})},
		{name: "interrupted_finish_before_stopped_stream", want: ownCINotReady, why: "bazel_failure", world: withStreams(func(t *testing.T) map[string][]byte {
			return map[string][]byte{"bep.json": ownCITestRun(append(ownCITestOutcome("PASSED"), ownCIInterrupted)...), "build.json": ownCIBuildStream(t)}
		})},
		{name: "interrupted_before_stopped_stream", want: ownCINotReady, why: "bazel_failure", world: withStreams(func(t *testing.T) map[string][]byte {
			return map[string][]byte{"bep.json": ownCITestRun(ownCIStopAborted("USER_INTERRUPTED"), ownCIBuildSucceeded), "build.json": ownCIBuildStream(t)}
		})},
		{name: "stopped_stream_finished_with_failure", want: ownCINotReady, why: "bazel_failure", world: withStreams(func(t *testing.T) map[string][]byte {
			return map[string][]byte{"bep.json": withLines(ownCIBuildStream(t), `{"id":{"buildFinished":{}},"finished":{"exitCode":{"name":"BUILD_FAILURE","code":1}}}`)}
		})},
		{name: "stop_abort_and_failure_in_stopped_stream", want: ownCINotReady, why: "bazel_failure", world: withStreams(func(t *testing.T) map[string][]byte {
			return map[string][]byte{"bep.json": withLines(ownCIBuildStream(t), ownCIStopAborted("INCOMPLETE"),
				`{"id":{"actionCompleted":{"primaryOutput":"bazel-out/k8-fastbuild/bin/packages/envoy/x/x.a","label":"//packages/envoy/x:x","configuration":{"id":"k8"}}},"action":{"success":false,"label":"//packages/envoy/x:x","exitCode":1,"type":"GoCompilePkg"}}`,
				ownCIInterrupted)}
		})},
		// No step name decides the stop: the one failed step of the job is the job's own.
		{name: "renamed_step_stopped_at_limit", want: ownCIReady, world: withStep(false, "Build and test", "name", "Run the affected targets")},
		{name: "run_failed_job_passed", want: ownCIUnreadFact, world: withJob(true, func(run, _ map[string]any) { run["conclusion"] = "failure" })},
		{name: "run_passed_job_failed", want: ownCIUnreadFact, world: withJob(false, func(run, _ map[string]any) { run["conclusion"] = "success" })},
		{name: "run_missing_conclusion", want: ownCIUnreadFact, world: withJob(false, func(run, _ map[string]any) { delete(run, "conclusion") })},
		{name: "latest_run_contradicts_timeout", want: ownCIUnreadFact, world: func(t *testing.T, w *ownCIWorld) {
			fixture(t, w, timeoutFiles(t))
			latest := maps.Clone(w.latest[ownCIRun])
			latest["conclusion"] = "success"
			w.latest[ownCIRun] = latest
		}},
		{name: "latest_run_in_progress", want: ownCIUnreadFact, world: func(t *testing.T, w *ownCIWorld) {
			fixture(t, w, timeoutFiles(t))
			latest := maps.Clone(w.latest[ownCIRun])
			latest["status"] = "in_progress"
			w.latest[ownCIRun] = latest
		}},
		{name: "passed_job_in_progress", want: ownCIUnreadFact, world: withJob(true, func(_, job map[string]any) { job["status"] = "in_progress" }),
			check: func(t *testing.T, w *ownCIWorld, reads mergebotgithub.Reads, pr mergewindow.PullRequest) {
				w.mu.Lock()
				w.jobs[fmt.Sprintf("%d/1", ownCIRun)] = ciJobs(1, ownCIHead, "success", ownCICheckRun, passedSteps...)
				w.mu.Unlock()
				if fact := reads.OwnCI(t.Context(), ownCIRepo, pr.Number, pr.Head, pr.BaseRef); fact.State != mergebot.OwnCIPassed {
					t.Fatalf("the now completed job returned %+v; want a fresh pass", fact)
				}
				w.mu.Lock()
				w.runs[0]["conclusion"] = "failure"
				w.mu.Unlock()
				if fact := reads.OwnCI(t.Context(), ownCIRepo, pr.Number, pr.Head, pr.BaseRef); fact.State != mergebot.OwnCIUnread {
					t.Fatalf("the run now contradicts its job, got %+v; want unread", fact)
				}
			}},
		{name: "timeout_job_without_status", want: ownCIUnreadFact, world: withJob(false, func(_, job map[string]any) { delete(job, "status") })},
		{name: "passed_job_failed_step", want: ownCIUnreadFact, world: withStep(true, "Build and test", "conclusion", "failure")},
		{name: "passed_job_incomplete_step", want: ownCIUnreadFact, world: withStep(true, "Set up job", "status", "in_progress")},
		{name: "timeout_step_in_progress", want: ownCIUnreadFact, world: withStep(false, "Build and test", "status", "in_progress")},
		{name: "timeout_step_nil_conclusion", want: ownCIUnreadFact, world: withStep(false, "Build and test", "conclusion", nil)},
		{name: "timeout_step_pending_conclusion", want: ownCIUnreadFact, world: withStep(false, "Build and test", "conclusion", "pending")},
		{name: "timeout_step_succeeded", want: ownCIUnreadFact, world: withStep(false, "Build and test", "conclusion", "success")},
		{name: "timeout_wrong_step_conclusion", want: ownCINotReady, world: withStep(false, "Build and test", "conclusion", "cancelled")},
		{name: "timeout_other_step_incomplete", want: ownCIUnreadFact, world: withStep(false, "Set up job", "status", "")},
		// Exactly one step may fail. Bazel's records show a stop at the limit, but a second step
		// also failed (a slow-test or out-of-memory check, a report collector), so CI did not pass
		// for the stop alone; the failed step may come after or before the stopped one.
		{name: "stopped_at_limit_then_collect_reports_failed", want: ownCINotReady, world: withStep(false, "Collect test reports", "conclusion", "failure")},
		{name: "inventory_failed_then_stopped_at_limit", want: ownCINotReady, world: withStep(false, "Check test inventory against the comparison base", "conclusion", "failure")},
		{name: "test_failed_summary_passed", want: ownCINotReady, world: withTestOutcomes("FAILED", "PASSED")},
		{name: "test_passed_summary_failed", want: ownCINotReady, world: withTestOutcomes("PASSED", "FAILED")},
		{name: "failure_before_timeout", want: ownCINotReady, world: func(t *testing.T, w *ownCIWorld) {
			fixture(t, w, map[string][]byte{"event.json": event.file(), "bep.json": withLines(ownCIBuildStream(t),
				`{"id":{"targetCompleted":{"label":"//packages/envoy/internal/dispatch/mergebot:mergebot","configuration":{"id":"k8"}}},"completed":{"failureDetail":{"message":"compile error"}}}`)})
		}},
		{name: "build_stream_failed_then_test_cut", want: ownCINotReady, world: func(t *testing.T, w *ownCIWorld) {
			fixture(t, w, map[string][]byte{"event.json": event.file(), "build.json": withLines(ownCIBuildStream(t),
				`{"id":{"targetCompleted":{"label":"//packages/envoy/cmd/dispatch:dispatch"}},"aborted":{"reason":"ANALYSIS_FAILURE"}}`,
				`{"id":{"buildFinished":{}},"finished":{"exitCode":{"name":"BUILD_FAILURE","code":1}}}`), "bep.json": afterBuild(ownCITestStream())})
		}},
		// The streams a pull request's job writes, in its own order. ci.yaml at main runs test-build,
		// test, then build, and keeps test-build.json only where that build did not succeed; an older
		// ci.yaml ran build, then test.
		{name: "test_stream_stopped_alone", want: ownCIReady, world: withStreams(func(t *testing.T) map[string][]byte {
			return map[string][]byte{"bep.json": ownCITestStream(ownCITestOutcome("PASSED")...)}
		})},
		{name: "tests_passed_then_build_stopped", want: ownCIReady, world: withStreams(func(t *testing.T) map[string][]byte {
			return map[string][]byte{"bep.json": ownCITestRun(append(ownCITestOutcome("PASSED"), ownCIBuildSucceeded)...), "build.json": ownCIBuildStream(t)}
		})},
		{name: "tests_failed_then_build_stopped", want: ownCINotReady, why: "bazel_failure", world: withStreams(func(t *testing.T) map[string][]byte {
			return map[string][]byte{"bep.json": ownCITestRun(append(ownCITestOutcome("FAILED"), ownCITestsFailed)...), "build.json": ownCIBuildStream(t)}
		})},
		{name: "tests_ended_in_error_then_build_stopped", want: ownCINotReady, why: "bazel_failure", world: withStreams(func(t *testing.T) map[string][]byte {
			return map[string][]byte{"bep.json": ownCITestRun(ownCIEnvironmentFailed), "build.json": ownCIBuildStream(t)}
		})},
		{name: "no_eligible_test_then_build_stopped", want: ownCIReady, world: withStreams(func(t *testing.T) map[string][]byte {
			return map[string][]byte{"bep.json": ownCITestRun(ownCINoTestsFound), "build.json": ownCIBuildStream(t)}
		})},
		{name: "tests_passed_then_build_finished", want: ownCINotReady, why: "bazel_finished", world: withStreams(func(t *testing.T) map[string][]byte {
			return map[string][]byte{"bep.json": ownCITestRun(append(ownCITestOutcome("PASSED"), ownCIBuildSucceeded)...),
				"build.json": withLines(ownCIBuildStream(t), ownCIBuildSucceeded)}
		})},
		{name: "test_build_stopped_alone", want: ownCIReady, world: withStreams(func(t *testing.T) map[string][]byte {
			return map[string][]byte{"test-build.json": ownCIBuildStream(t)}
		})},
		{name: "test_build_failed_then_build_stopped", want: ownCINotReady, why: "bazel_failure", world: withStreams(func(t *testing.T) map[string][]byte {
			return map[string][]byte{"test-build.json": withLines(ownCIBuildStream(t),
				`{"id":{"targetCompleted":{"label":"//packages/envoy/x:x_test","configuration":{"id":"k8"}}},"completed":{"failureDetail":{"message":"compile error"}}}`,
				`{"id":{"buildFinished":{}},"finished":{"exitCode":{"name":"BUILD_FAILURE","code":1}}}`),
				"bep.json": ownCITestRun(append(ownCITestOutcome("PASSED"), ownCIBuildSucceeded)...), "build.json": ownCIBuildStream(t)}
		})},
		{name: "build_then_test_stopped", want: ownCIReady, world: withStreams(func(t *testing.T) map[string][]byte {
			return map[string][]byte{"build.json": withLines(ownCIBuildStream(t), ownCIBuildSucceeded), "bep.json": afterBuild(ownCITestStream(ownCITestOutcome("PASSED")...))}
		})},
		{name: "streams_name_other_bases", want: ownCIUnreadFact, why: "base_records_differ", world: withStreams(func(t *testing.T) map[string][]byte {
			return map[string][]byte{"bep.json": ownCITestRun(append(ownCITestOutcome("PASSED"), ownCIBuildSucceeded)...),
				"build.json": bytes.ReplaceAll(ownCIBuildStream(t), []byte(ownCIBase), []byte(ownCILowerBase))}
		})},
		{name: "stream_without_base_record", want: ownCIUnreadFact, why: "base_record", world: withStreams(func(t *testing.T) map[string][]byte {
			return map[string][]byte{"bep.json": ownCITestRun(append(ownCITestOutcome("PASSED"), ownCIBuildSucceeded)...),
				"build.json": bytes.ReplaceAll(ownCIBuildStream(t), []byte("LEGION_BASE"), []byte("LEGION_GONE"))}
		})},
		{name: "build_file_holds_test", want: ownCIUnreadFact, why: "streams", world: withStreams(func(t *testing.T) map[string][]byte {
			return map[string][]byte{"build.json": ownCITestRun(append(ownCITestOutcome("PASSED"), ownCIBuildSucceeded)...), "bep.json": afterBuild(ownCITestStream())}
		})},
		{name: "build_exit_4_not_a_pass", want: ownCINotReady, why: "bazel_failure", world: withStreams(func(t *testing.T) map[string][]byte {
			return map[string][]byte{"test-build.json": withLines(ownCIBuildStream(t), ownCINoTestsFound), "bep.json": afterBuild(ownCITestStream())}
		})},
		// A test that ended (exit 37) before Bazel wrote bep.json, then a build that the limit stopped:
		// main's job goes on after such an exit.
		{name: "build_stream_without_test_stream", want: ownCIUnreadFact, why: "build_stream_without_test_stream", world: withStreams(func(t *testing.T) map[string][]byte {
			return map[string][]byte{"build.json": ownCIBuildStream(t)}
		})},
		// A test-build that ended with no finished event (exit 37), tests that passed, and a limit
		// that stopped the job before the build wrote build.json.
		{name: "test_build_cut_before_tests_passed", want: ownCIUnreadFact, why: "stopped_stream_not_last", world: withStreams(func(t *testing.T) map[string][]byte {
			return map[string][]byte{"test-build.json": ownCIBuildStream(t),
				"bep.json": afterBuild(ownCITestRun(append(ownCITestOutcome("PASSED"), ownCIBuildSucceeded)...))}
		})},
		{name: "stream_without_start_time", want: ownCIUnreadFact, why: "stopped_stream_not_last", world: withStreams(func(t *testing.T) map[string][]byte {
			tests := ownCITestRun(append(ownCITestOutcome("PASSED"), ownCIBuildSucceeded)...)
			return map[string][]byte{"bep.json": bytes.ReplaceAll(tests, []byte(`"startTime"`), []byte(`"startedAt"`)), "build.json": ownCIBuildStream(t)}
		})},
		{name: "single_stream_without_start_time", want: ownCIReady, world: withStreams(func(t *testing.T) map[string][]byte {
			return map[string][]byte{"bep.json": bytes.ReplaceAll(ownCIBuildStream(t), []byte(`"startTime"`), []byte(`"startedAt"`))}
		})},
		{name: "artifact_of_other_attempt", want: ownCIUnreadFact, world: func(t *testing.T, w *ownCIWorld) {
			fixture(t, w, timeoutFiles(t))
			rerun := maps.Clone(w.latest[ownCIRun])
			rerun["run_attempt"] = float64(2)
			w.latest[ownCIRun] = rerun
		}, check: func(t *testing.T, w *ownCIWorld, reads mergebotgithub.Reads, pr mergewindow.PullRequest) {
			early := newOwnCIWorld()
			fixture(t, early, timeoutFiles(t))
			early.artifacts[ownCIRun][0]["created_at"] = ownCIStart.Add(-time.Minute).Format(time.RFC3339)
			if fact := ownCIReads(t, early).OwnCI(t.Context(), ownCIRepo, pr.Number, pr.Head, pr.BaseRef); fact.State != mergebot.OwnCINotPassed || fact.Why != "no_record" {
				t.Fatalf("an artifact made before the attempt started gave %+v, want not passed: the attempt left no record", fact)
			}
		}},
		{name: "artifact_of_other_head", want: ownCIUnreadFact, world: func(t *testing.T, w *ownCIWorld) {
			fixture(t, w, timeoutFiles(t))
			w.artifacts[ownCIRun][0]["workflow_run"].(map[string]any)["head_sha"] = ownCIOtherHead
		}},
		{name: "artifact_unread", want: ownCIUnreadFact, world: func(t *testing.T, w *ownCIWorld) {
			fixture(t, w, timeoutFiles(t))
			w.gone[ownCIArtifact] = true
		}, check: func(t *testing.T, w *ownCIWorld, reads mergebotgithub.Reads, pr mergewindow.PullRequest) {
			n := w.count("zip")
			w.mu.Lock()
			w.gone[ownCIArtifact] = false
			w.mu.Unlock()
			if fact := reads.OwnCI(t.Context(), ownCIRepo, pr.Number, pr.Head, pr.BaseRef); fact.State != mergebot.OwnCIStoppedAtLimit || w.count("zip") != n+1 {
				t.Fatalf("after a failed artifact read, the next read answered %+v after %d downloads; want it read again", fact, w.count("zip")-n)
			}
		}},
		{name: "jobs_of_other_attempt", want: ownCIUnreadFact, world: func(t *testing.T, w *ownCIWorld) {
			fixture(t, w, timeoutFiles(t))
			w.jobs[fmt.Sprintf("%d/1", ownCIRun)].(map[string]any)["jobs"].([]any)[0].(map[string]any)["run_attempt"] = 2
		}},
		{name: "other_step_failed", want: ownCINotReady, world: func(t *testing.T, w *ownCIWorld) {
			w.finished(ownCIRunOf(1001, 1, ownCIHead, ownCIHeadBranch, "completed", "failure", ownCIStart, ownCINumber), ciJobs(1, ownCIHead, "failure", 1008, otherStepFailed...))
		}},
		{name: "job_limit", want: ownCINotReady, world: func(t *testing.T, w *ownCIWorld) {
			w.finished(ownCIRunOf(1001, 1, ownCIHead, ownCIHeadBranch, "completed", "failure", ownCIStart, ownCINumber),
				ciJobs(1, ownCIHead, "failure", 1008, [2]string{"Set up job", "success"}, [2]string{"Build and test", "cancelled"}, [2]string{"Collect test reports", "skipped"}))
		}},
		{name: "cancelled", want: ownCINotReady, world: func(t *testing.T, w *ownCIWorld) {
			w.finished(ownCIRunOf(1001, 1, ownCIHead, ownCIHeadBranch, "completed", "cancelled", ownCIStart, ownCINumber), ciJobs(1, ownCIHead, "cancelled", 1008, passedSteps[:1]...))
		}},
		{name: "in_progress", want: ownCINotReady, world: func(t *testing.T, w *ownCIWorld) {
			w.runs = append(w.runs, ownCIRunOf(1001, 1, ownCIHead, ownCIHeadBranch, "in_progress", "", ownCIStart, ownCINumber))
		}},
		{name: "no_run", want: ownCINotReady, world: func(*testing.T, *ownCIWorld) {}},
		{name: "older_attempt_passed", want: ownCINotReady, world: func(t *testing.T, w *ownCIWorld) {
			w.finished(ownCIRunOf(1001, 2, ownCIHead, ownCIHeadBranch, "completed", "failure", ownCIStart, ownCINumber), ciJobs(2, ownCIHead, "failure", 1009, otherStepFailed...))
			w.jobs["1001/1"] = ciJobs(1, ownCIHead, "success", 1008, passedSteps...)
		}},
		{name: "older_run_passed", want: ownCINotReady, world: func(t *testing.T, w *ownCIWorld) {
			w.finished(ownCIRunOf(1001, 1, ownCIHead, ownCIHeadBranch, "completed", "success", ownCIStart, ownCINumber), ciJobs(1, ownCIHead, "success", 1008, passedSteps...))
			w.finished(ownCIRunOf(1002, 1, ownCIHead, ownCIHeadBranch, "completed", "failure", ownCIStart.Add(time.Hour), ownCINumber), ciJobs(1, ownCIHead, "failure", 1018, otherStepFailed...))
		}},
		{name: "green_rerun_ready", want: ownCIReady, world: func(t *testing.T, w *ownCIWorld) {
			w.finished(ownCIRunOf(1001, 2, ownCIHead, ownCIHeadBranch, "completed", "success", ownCIStart, ownCINumber), ciJobs(2, ownCIHead, "success", 1009, passedSteps...))
			w.jobs["1001/1"] = ciJobs(1, ownCIHead, "failure", 1008, onlyBuildFailed...)
		}},
		{name: "rerun_stopped_at_limit", want: ownCIReady, world: rerun(true)},
		{name: "rerun_artifact_of_first_attempt", want: ownCINotReady, why: "no_record", world: rerun(false)},
		{name: "rerun_record_of_first_attempt", want: ownCIUnreadFact, why: "ending_record",
			world: rerun(true, ownCIRecordChange{"ci-failed-targets.json", set("run_id", fmt.Sprintf("%s/%d/1/ci", ownCIRepo, ownCIRun))})},
		{name: "upper_layer_timeout_ready", want: ownCIReady, world: func(t *testing.T, w *ownCIWorld) {
			lower := ownCIEventRecord{Number: 6801, BaseRef: ownCILowerBranch, BaseSHA: ownCILowerBase}
			build := withLines(bytes.ReplaceAll(ownCIBuildStream(t), []byte(ownCIBase), []byte(ownCILowerBase)),
				`{"id":{"buildFinished":{}},"finished":{"exitCode":{"name":"SUCCESS"}}}`)
			run := fixtureRun(t)
			run["pull_requests"] = []any{map[string]any{"number": 6801}}
			tests := afterBuild(bytes.ReplaceAll(ownCITestStream(), []byte(ownCIBase), []byte(ownCILowerBase)))
			w.timeout(t, run, map[string][]byte{"event.json": lower.file(), "build.json": build, "bep.json": tests}, ownCILowerBase)
		}, pr: func(p *mergewindow.PullRequest) { p.Number, p.BaseRef = 6801, ownCILowerBranch }},
		{name: "field_empty_own_record", want: ownCIReady, world: func(t *testing.T, w *ownCIWorld) {
			run := fixtureRun(t)
			run["pull_requests"] = []any{}
			w.timeout(t, run, timeoutFiles(t), ownCIBase)
		}},
		{name: "newest_run_names_other_pr", want: ownCIUnreadFact, world: func(t *testing.T, w *ownCIWorld) {
			fixture(t, w, map[string][]byte{"bep.json": ownCIBuildStream(t), "event.json": ownCIEventRecord{Number: 6802, BaseRef: "main", BaseSHA: ownCIBase}.file()})
		}},
		{name: "shared_head_other_pass_only", want: ownCIReady, world: func(t *testing.T, w *ownCIWorld) {
			w.finished(ownCIRunOf(1001, 1, ownCIHead, "legion/INFRA-9999", "completed", "success", ownCIStart, 7003), ciJobs(1, ownCIHead, "success", 1008, passedSteps...))
		}},
		{name: "shared_head_own_newer_failure", want: ownCINotReady, world: func(t *testing.T, w *ownCIWorld) {
			w.finished(ownCIRunOf(1001, 1, ownCIHead, "legion/INFRA-9999", "completed", "success", ownCIStart, 7003), ciJobs(1, ownCIHead, "success", 1008, passedSteps...))
			w.finished(ownCIRunOf(1002, 1, ownCIHead, ownCIHeadBranch, "completed", "failure", ownCIStart.Add(time.Hour), ownCINumber), ciJobs(1, ownCIHead, "failure", 1018, otherStepFailed...))
		}},
		{name: "same_branch_other_base", want: ownCIUnreadFact, world: func(t *testing.T, w *ownCIWorld) {
			other := ownCIEventRecord{Number: ownCINumber, BaseRef: ownCILowerBranch, BaseSHA: ownCILowerBase}
			w.timeout(t, fixtureRun(t), map[string][]byte{"event.json": other.file(),
				"bep.json": bytes.ReplaceAll(ownCIBuildStream(t), []byte(ownCIBase), []byte(ownCILowerBase))}, ownCILowerBase)
		}},
		{name: "both_prs_listed_other_base", want: ownCIUnreadFact, world: func(t *testing.T, w *ownCIWorld) {
			run := fixtureRun(t)
			run["pull_requests"] = []any{map[string]any{"number": ownCINumber}, map[string]any{"number": 6950}}
			other := ownCIEventRecord{Number: 6950, BaseRef: ownCILowerBranch, BaseSHA: ownCILowerBase}
			w.timeout(t, run, map[string][]byte{"event.json": other.file(),
				"bep.json": bytes.ReplaceAll(ownCIBuildStream(t), []byte(ownCIBase), []byte(ownCILowerBase))}, ownCILowerBase)
		}},
		{name: "base_record_missing", want: ownCIUnreadFact, why: "base_record", world: func(t *testing.T, w *ownCIWorld) {
			stream := bytes.ReplaceAll(ownCIBuildStream(t), []byte("LEGION_BASE_SHA"), []byte("LEGION_GONE_SHA"))
			stream = bytes.ReplaceAll(stream, []byte("LEGION_BASE_KIND"), []byte("LEGION_GONE_KIND"))
			fixture(t, w, map[string][]byte{"event.json": event.file(), "bep.json": stream})
		}},
		{name: "equal_merge_base_other_event", want: ownCIUnreadFact, world: func(t *testing.T, w *ownCIWorld) {
			run := fixtureRun(t)
			run["pull_requests"] = []any{map[string]any{"number": ownCINumber}, map[string]any{"number": 6960}}
			other := ownCIEventRecord{Number: 6960, BaseRef: "release/2026-12", BaseSHA: ownCIBase}
			w.timeout(t, run, map[string][]byte{"event.json": other.file(), "bep.json": ownCIBuildStream(t)}, ownCIBase)
		}},
		{name: "event_record_missing", want: ownCIUnreadFact, world: func(t *testing.T, w *ownCIWorld) {
			fixture(t, w, map[string][]byte{"bep.json": ownCIBuildStream(t)})
		}},
		{name: "push_run_as_pr_fact", want: ownCINotReady, world: func(t *testing.T, w *ownCIWorld) {
			push := ownCIRunOf(1001, 1, ownCIHead, "automation/merge-bot/g1/1", "completed", "success", ownCIStart)
			push["event"] = "push"
			w.finished(push, ciJobs(1, ownCIHead, "success", 1008, passedSteps...))
		}},
		{name: "other_app", want: ownCINotReady, world: func(*testing.T, *ownCIWorld) {}, pr: func(p *mergewindow.PullRequest) {
			p.PassedChecks, p.SuccessfulChecks = append(p.PassedChecks, "ci"), append(p.SuccessfulChecks, "ci")
			p.CheckRuns = []mergewindow.CheckRun{{Name: "ci", Conclusion: "success", App: 999}}
		}},
		{name: "new_failure_after_admission", want: ownCINotReady, world: func(t *testing.T, w *ownCIWorld) {
			w.finished(ownCIRunOf(1001, 1, ownCIHead, ownCIHeadBranch, "completed", "success", ownCIStart, ownCINumber), ciJobs(1, ownCIHead, "success", 1008, passedSteps...))
		}},
		{name: "two_prs_same_head", want: ownCIReady, world: func(t *testing.T, w *ownCIWorld) {
			w.finished(ownCIRunOf(1001, 1, ownCIHead, "legion/INFRA-7010", "completed", "success", ownCIStart, 7010), ciJobs(1, ownCIHead, "success", 1008, passedSteps...))
			w.finished(ownCIRunOf(1002, 1, ownCIHead, "legion/INFRA-7011", "completed", "success", ownCIStart.Add(time.Hour), 7011), ciJobs(1, ownCIHead, "success", 1018, passedSteps...))
		}, pr: func(p *mergewindow.PullRequest) { p.Number, p.HeadRef = 7010, "legion/INFRA-7010" },
			check: func(t *testing.T, _ *ownCIWorld, reads mergebotgithub.Reads, _ mergewindow.PullRequest) {
				other := ownCIPullRequest(7011, ownCIHead, "legion/INFRA-7011", "main")
				if r := ownCIReadiness(t, reads, other, []string{"private-names"}, mergebot.IssueResults{Read: true}); !r.Ready {
					t.Fatalf("Ready answered %+v for #7011; want ready", r)
				}
			}},
		{name: "failed_action", want: ownCINotReady, world: func(t *testing.T, w *ownCIWorld) {
			fixture(t, w, map[string][]byte{"event.json": event.file(), "bep.json": withLines(ownCIBuildStream(t),
				`{"id":{"actionCompleted":{"primaryOutput":"bazel-out/k8-fastbuild/bin/packages/envoy/x/x.a","label":"//packages/envoy/x:x","configuration":{"id":"k8"}}},"action":{"success":false,"label":"//packages/envoy/x:x","exitCode":1,"type":"GoCompilePkg"}}`)})
		}},
		{name: "aborted_pattern", want: ownCINotReady, world: func(t *testing.T, w *ownCIWorld) {
			fixture(t, w, map[string][]byte{"event.json": event.file(), "bep.json": withLines(ownCIBuildStream(t),
				`{"id":{"pattern":{"pattern":["//packages/envoy/gone/..."]}},"aborted":{"reason":"LOADING_FAILURE","description":"no such package"}}`)})
		}},
		{name: "last_stream_finished", want: ownCINotReady, why: "bazel_finished", world: func(t *testing.T, w *ownCIWorld) {
			fixture(t, w, map[string][]byte{"event.json": event.file(), "bep.json": withLines(ownCIBuildStream(t),
				`{"id":{"buildFinished":{}},"finished":{"exitCode":{"name":"SUCCESS"}}}`)})
		}},
		{name: "base_kind_merged_range", want: ownCIUnreadFact, why: "base_kind", world: func(t *testing.T, w *ownCIWorld) {
			fixture(t, w, map[string][]byte{"event.json": event.file(), "bep.json": bytes.ReplaceAll(ownCIBuildStream(t), []byte("pull-request"), []byte("merged-range"))})
		}},
		{name: "failed_test_result", want: ownCINotReady, world: func(t *testing.T, w *ownCIWorld) {
			fixture(t, w, map[string][]byte{"event.json": event.file(), "build.json": withLines(ownCIBuildStream(t), ownCIBuildSucceeded),
				"bep.json": afterBuild(ownCITestStream(`{"id":{"testResult":{"label":"//packages/envoy/x:x_test","run":1,"shard":1,"attempt":1,"configuration":{"id":"k8"}}},"testResult":{"status":"FAILED"}}`))})
		}},
		{name: "failed_test_summary", want: ownCINotReady, world: func(t *testing.T, w *ownCIWorld) {
			fixture(t, w, map[string][]byte{"event.json": event.file(), "build.json": withLines(ownCIBuildStream(t), ownCIBuildSucceeded),
				"bep.json": afterBuild(ownCITestStream(`{"id":{"testSummary":{"label":"//packages/envoy/x:x_test","configuration":{"id":"k8"}}},"testSummary":{"overallStatus":"FAILED"}}`))})
		}},
		{name: "build_stream_finished_without_success", want: ownCINotReady, why: "bazel_failure", world: func(t *testing.T, w *ownCIWorld) {
			fixture(t, w, map[string][]byte{"event.json": event.file(), "bep.json": afterBuild(ownCITestStream()),
				"build.json": withLines(ownCIBuildStream(t), `{"id":{"buildFinished":{}},"finished":{"exitCode":{"name":"BUILD_FAILURE","code":1}}}`)})
		}},
		{name: "build_stream_unfinished", want: ownCIUnreadFact, why: "streams", world: func(t *testing.T, w *ownCIWorld) {
			fixture(t, w, map[string][]byte{"event.json": event.file(), "build.json": ownCIBuildStream(t), "bep.json": afterBuild(ownCITestStream())})
		}},
		{name: "two_artifacts", want: ownCIUnreadFact, world: func(t *testing.T, w *ownCIWorld) {
			fixture(t, w, timeoutFiles(t))
			second := maps.Clone(w.artifacts[ownCIRun][0])
			second["id"] = ownCIArtifact + 1
			w.artifacts[ownCIRun] = append(w.artifacts[ownCIRun], second)
			w.zips[ownCIArtifact+1] = w.zips[ownCIArtifact]
		}},
		{name: "run_without_created_at", want: ownCIUnreadFact, world: func(t *testing.T, w *ownCIWorld) {
			w.finished(ownCIRunOf(1001, 1, ownCIHead, ownCIHeadBranch, "completed", "success", ownCIStart, ownCINumber), ciJobs(1, ownCIHead, "success", 1008, passedSteps...))
			newer := ownCIRunOf(1002, 1, ownCIHead, ownCIHeadBranch, "completed", "failure", ownCIStart.Add(time.Hour), ownCINumber)
			delete(newer, "created_at")
			w.finished(newer, ciJobs(1, ownCIHead, "failure", 1018, otherStepFailed...))
		}},
		{name: "timeout_without_run_started_at", want: ownCIUnreadFact, world: func(t *testing.T, w *ownCIWorld) {
			fixture(t, w, timeoutFiles(t))
			delete(w.runs[0], "run_started_at")
		}},
		{name: "test_result_without_status", want: ownCIUnreadFact, world: func(t *testing.T, w *ownCIWorld) {
			fixture(t, w, map[string][]byte{"event.json": event.file(), "build.json": withLines(ownCIBuildStream(t), ownCIBuildSucceeded),
				"bep.json": afterBuild(ownCITestStream(`{"id":{"testResult":{"label":"//packages/envoy/x:x_test","run":1,"shard":1,"attempt":1,"configuration":{"id":"k8"}}},"testResult":{"testAttemptDurationMillis":"12"}}`))})
		}},
		{name: "test_summary_without_status", want: ownCIUnreadFact, world: func(t *testing.T, w *ownCIWorld) {
			fixture(t, w, map[string][]byte{"event.json": event.file(), "build.json": withLines(ownCIBuildStream(t), ownCIBuildSucceeded),
				"bep.json": afterBuild(ownCITestStream(`{"id":{"testSummary":{"label":"//packages/envoy/x:x_test","configuration":{"id":"k8"}}},"testSummary":{"totalRunCount":1}}`))})
		}},
		{name: "ci_job_without_conclusion", want: ownCIUnreadFact, world: func(t *testing.T, w *ownCIWorld) {
			jobs := ciJobs(1, ownCIHead, "success", 1008, passedSteps...)
			delete(jobs["jobs"].([]any)[0].(map[string]any), "conclusion")
			w.finished(ownCIRunOf(1001, 1, ownCIHead, ownCIHeadBranch, "completed", "success", ownCIStart, ownCINumber), jobs)
		}},
		{name: "skipped_target_aborted", want: ownCINotReady, world: func(t *testing.T, w *ownCIWorld) {
			fixture(t, w, map[string][]byte{"event.json": event.file(), "bep.json": withLines(ownCIBuildStream(t),
				`{"id":{"targetCompleted":{"label":"//packages/envoy/arm:arm_test","configuration":{"id":"k8"}}},"aborted":{"reason":"SKIPPED","description":"incompatible with the target platform"}}`)})
		}},
		{name: "run_started_at_read_later", want: ownCIUnreadFact, world: func(t *testing.T, w *ownCIWorld) {
			fixture(t, w, timeoutFiles(t))
			delete(w.runs[0], "run_started_at")
		}, check: func(t *testing.T, w *ownCIWorld, reads mergebotgithub.Reads, pr mergewindow.PullRequest) {
			w.mu.Lock()
			w.runs[0]["run_started_at"] = ownCIStart.Format(time.RFC3339)
			w.mu.Unlock()
			if fact := reads.OwnCI(t.Context(), ownCIRepo, pr.Number, pr.Head, pr.BaseRef); fact.State != mergebot.OwnCIStoppedAtLimit {
				t.Fatalf("once the listing holds run_started_at, the read answered %+v; want the stop at the limit, not a kept unread", fact)
			}
		}},
		{name: "ci_check_names_ci", want: ownCINotReady, world: func(t *testing.T, w *ownCIWorld) { fixture(t, w, timeoutFiles(t)) },
			pr:      func(p *mergewindow.PullRequest) { p.Rank.HasIssue, p.Rank.IssueKey = true, "INFRA-7964" },
			results: mergebot.IssueResults{Read: true, Failing: []string{"c-ci-reaches"}}},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := newOwnCIWorld()
			row.world(t, w)
			reads := ownCIReads(t, w)
			pr := ownCIPullRequest(ownCINumber, ownCIHead, ownCIHeadBranch, "main")
			if row.pr != nil {
				row.pr(&pr)
			}
			required := row.required
			if required == nil {
				required = []string{"private-names"}
			}
			results := row.results
			if !results.Read {
				results.Read = true
			}
			if row.name == "new_failure_after_admission" {
				if r := ownCIReadiness(t, reads, pr, required, results); !r.Ready {
					t.Fatalf("before the new run, Ready answered %+v; want ready", r)
				}
				w.mu.Lock()
				w.finished(ownCIRunOf(1002, 1, ownCIHead, ownCIHeadBranch, "completed", "failure", ownCIStart.Add(time.Hour), ownCINumber), ciJobs(1, ownCIHead, "failure", 1018, otherStepFailed...))
				w.mu.Unlock()
			}
			r := ownCIReadiness(t, reads, pr, required, results)
			wantReason := mergebot.LeftOutCheckNotPassed
			if row.name == "ci_check_names_ci" {
				wantReason = mergebot.LeftOutIssueResultsNotPassed
			}
			switch {
			case row.want == ownCIReady && !r.Ready:
				t.Fatalf("Ready answered %+v; want ready", r)
			case row.want == ownCIUnreadFact && (r.Ready || r.Reason != mergebot.LeftOutFactNotRead || r.Fact != mergebot.LeftOutFactOwnCI):
				t.Fatalf("Ready answered %+v; want the fact on its own ci unread", r)
			case row.want == ownCINotReady && (r.Ready || r.Reason != wantReason || wantReason == mergebot.LeftOutCheckNotPassed && r.Check != mergebot.CICheck):
				t.Fatalf("Ready answered %+v; want %s", r, wantReason)
			}
			if row.why != "" {
				if fact := reads.OwnCI(t.Context(), ownCIRepo, pr.Number, pr.Head, pr.BaseRef); fact.Why != row.why {
					t.Fatalf("the fact on its own ci is %+v; want the reason %q", fact, row.why)
				}
			}
			bot := &mergebot.Bot{Modes: mergebot.Modes{ownCIRepo: mergebot.ModePrint}, OwnCI: reads.OwnCI,
				Results: func(context.Context, string, string, string, string, int) (mergebot.IssueResults, error) {
					return results, nil
				}}
			snapshot := mergewindow.Snapshot{Repo: ownCIRepo, DefaultBranch: "main", RequiredChecks: required, PullRequests: []mergewindow.PullRequest{pr}}
			got := mergebot.View{Bot: bot}.WouldTake(t.Context(), snapshot, pr)
			if got.Take != (row.want == ownCIReady) || (got.Unread != "") != (row.want == ownCIUnreadFact) || got.ResultsUnread {
				t.Fatalf("WouldTake answered %+v; want the take of Ready's answer %+v, and no failed read of the issue's results", got, r)
			}
			if row.check != nil {
				row.check(t, w, reads, pr)
			}
		})
	}
}

func TestMergeBotViewAsksGitHubForTheOwnCIOnceWhileItReadsTheResultsAgain(t *testing.T) {
	t.Parallel()
	w := newOwnCIWorld()
	w.finished(ownCIRunOf(1001, 1, ownCIHead, ownCIHeadBranch, "completed", "success", ownCIStart, ownCINumber), ciJobs(1, ownCIHead, "success", 1008, passedSteps...))
	created := w.runs[0]["created_at"]
	delete(w.runs[0], "created_at")
	pr := ownCIPullRequest(ownCINumber, ownCIHead, ownCIHeadBranch, "main")
	pr.Rank.HasIssue, pr.Rank.IssueKey = true, "ACME-1"
	resultsReads := 0
	var failing []string
	view := mergebot.View{Takes: new(mergebot.TakeCache), Bot: &mergebot.Bot{
		Modes: mergebot.Modes{ownCIRepo: mergebot.ModePrint}, OwnCI: ownCIReads(t, w).OwnCI,
		Results: func(context.Context, string, string, string, string, int) (mergebot.IssueResults, error) {
			resultsReads++
			return mergebot.IssueResults{Read: true, DependsOnCI: true, Failing: failing}, nil
		}}}
	pass := func(what, revision string, take, unread bool, wantResults, wantRuns int) {
		t.Helper()
		got := view.WouldTake(t.Context(), mergewindow.Snapshot{Repo: ownCIRepo, DefaultBranch: "main", RequiredChecks: []string{"private-names"},
			EventCIEvidence: true, PullRequests: []mergewindow.PullRequest{pr}, Bot: &mergewindow.BotFacts{Revisions: map[int]string{pr.Number: revision}}}, pr)
		if got.Take != take || (got.Unread != "") != unread {
			t.Fatalf("%s: WouldTake answered %+v; want take %t, unread %t", what, got, take, unread)
		}
		if runs := w.count("runs"); resultsReads != wantResults || runs != wantRuns {
			t.Fatalf("%s: %d reads of the issue's results and %d of the head's runs at GitHub in all; want %d and %d", what, resultsReads, runs, wantResults, wantRuns)
		}
	}

	pass("the own ci is unread", "1", false, true, 1, 1)
	w.mu.Lock()
	w.runs[0]["created_at"] = created
	w.mu.Unlock()
	pass("the own ci is read", "1", true, false, 2, 2)
	pass("nothing moved", "1", true, false, 3, 2)
	failing = []string{"c-build"}
	pass("a check that rests on CI fails", "1", false, false, 4, 2)
	failing = nil
	pass("the check passes again", "1", true, false, 5, 2)
	pass("the issue's revision moved", "2", true, false, 6, 3)
}

func ownCIReadiness(t *testing.T, reads mergebotgithub.Reads, pr mergewindow.PullRequest, required []string, results mergebot.IssueResults) mergebot.Readiness {
	t.Helper()
	fact := reads.OwnCI(t.Context(), ownCIRepo, pr.Number, pr.Head, pr.BaseRef)
	results.CI = &fact
	return mergebot.Ready(pr, mergewindow.Admission{Number: pr.Number, Head: pr.Head, Kind: mergewindow.Free}, results, required, nil, "main", mergewindow.ApprovalCheck{})
}

// The bot's view keeps no WouldTake answer that rests on a ci stopped at its limit (R16,
// dispatch://INFRA-7964/spec#b-r-timeout-ready). The take digest holds each check's name and
// conclusion at the head, not its run or attempt, so ci stopped at its limit and a later attempt of
// ci that failed for a test look the same to it: failure both times. When a later attempt of the
// run fails, so that the fact no longer passes, the next pass must read the fact again and not take
// the pull request. A view that keeps the first answer takes it on the stale fact. The control: an
// answer that rests on ci's pass is kept, and the next pass reads no fact. In the event serving mode
// the answer rests on CI, and the fact alone is kept and dropped by the same rule.
func TestMergeBotViewKeepsNoTakeThatRestsOnCIStoppedAtItsLimit(t *testing.T) {
	t.Parallel()
	for _, event := range []bool{false, true} {
		t.Run(fmt.Sprintf("event serving mode %t", event), func(t *testing.T) {
			t.Parallel()
			pr := ownCIPullRequest(ownCINumber, ownCIHead, ownCIHeadBranch, "main")
			pr.Rank.HasIssue, pr.Rank.IssueKey = event, "ACME-1"
			pr.FailedChecks = []string{mergebot.CICheck}
			pr.CheckRuns = []mergewindow.CheckRun{{Name: mergebot.CICheck, Conclusion: "failure", Failed: true}}
			snapshot := mergewindow.Snapshot{Repo: ownCIRepo, DefaultBranch: "main", RequiredChecks: []string{"private-names"}, EventCIEvidence: event,
				PullRequests: []mergewindow.PullRequest{pr}, Bot: &mergewindow.BotFacts{Revisions: map[int]string{pr.Number: "revision-1"}}}
			var mu sync.Mutex
			fact := mergebot.OwnCI{State: mergebot.OwnCIStoppedAtLimit, Run: 1001}
			reads := 0
			bot := &mergebot.Bot{Modes: mergebot.Modes{ownCIRepo: mergebot.ModePrint},
				OwnCI: func(context.Context, string, int, string, string) mergebot.OwnCI {
					mu.Lock()
					defer mu.Unlock()
					reads++
					return fact
				},
				Results: func(context.Context, string, string, string, string, int) (mergebot.IssueResults, error) {
					return mergebot.IssueResults{Read: true, DependsOnCI: event}, nil
				}}
			setFact := func(f mergebot.OwnCI) {
				mu.Lock()
				defer mu.Unlock()
				fact = f
			}
			readCount := func() int {
				mu.Lock()
				defer mu.Unlock()
				return reads
			}
			view := mergebot.View{Bot: bot, Takes: new(mergebot.TakeCache)}
			if got := view.WouldTake(t.Context(), snapshot, pr); !got.Take || got.Unread != "" {
				t.Fatalf("with ci stopped at its limit and ci not required, WouldTake answered %+v; want a take", got)
			}
			setFact(mergebot.OwnCI{State: mergebot.OwnCINotPassed, Run: 1001, Why: "failure"})
			if got := view.WouldTake(t.Context(), snapshot, pr); got.Take || readCount() != 2 {
				t.Fatalf("after a later attempt of ci failed, WouldTake answered %+v with %d reads of the fact; want no take, from a second read", got, readCount())
			}

			passed := pr
			passed.FailedChecks, passed.PassedChecks = nil, append(slices.Clone(pr.PassedChecks), mergebot.CICheck)
			passed.CheckRuns = []mergewindow.CheckRun{{Name: mergebot.CICheck, Conclusion: "success"}}
			snapshot.PullRequests = []mergewindow.PullRequest{passed}
			setFact(mergebot.OwnCI{State: mergebot.OwnCIPassed, Run: 1002})
			if got := view.WouldTake(t.Context(), snapshot, passed); !got.Take || readCount() != 3 {
				t.Fatalf("control: with ci passed, WouldTake answered %+v after %d reads of the fact; want a take from a third read", got, readCount())
			}
			if got := view.WouldTake(t.Context(), snapshot, passed); !got.Take || readCount() != 3 {
				t.Fatalf("control: the next pass with nothing changed answered %+v after %d reads of the fact; want the kept take and no new read", got, readCount())
			}
		})
	}
}

// The same rule with the GitHub reader's own answer to a second attempt of the run: the reader keys
// its kept facts on run, attempt and conclusion, and a timeout of a rerun is unread ("rerun"). The
// view must read that answer and not take the pull request on the first attempt's stop.
func TestMergeBotViewReadsARerunOfCIStoppedAtItsLimitAgain(t *testing.T) {
	t.Parallel()
	pr := ownCIPullRequest(ownCINumber, ownCIHead, ownCIHeadBranch, "main")
	pr.FailedChecks = []string{mergebot.CICheck}
	pr.CheckRuns = []mergewindow.CheckRun{{Name: mergebot.CICheck, Conclusion: "failure", Failed: true}}
	snapshot := mergewindow.Snapshot{Repo: ownCIRepo, DefaultBranch: "main", RequiredChecks: []string{"private-names"},
		PullRequests: []mergewindow.PullRequest{pr}, Bot: &mergewindow.BotFacts{Revisions: map[int]string{pr.Number: "revision-1"}}}
	var mu sync.Mutex
	fact := mergebot.OwnCI{State: mergebot.OwnCIStoppedAtLimit, Run: 1001}
	bot := &mergebot.Bot{Modes: mergebot.Modes{ownCIRepo: mergebot.ModePrint},
		OwnCI: func(context.Context, string, int, string, string) mergebot.OwnCI {
			mu.Lock()
			defer mu.Unlock()
			return fact
		},
		Results: func(context.Context, string, string, string, string, int) (mergebot.IssueResults, error) {
			return mergebot.IssueResults{Read: true}, nil
		}}
	view := mergebot.View{Bot: bot, Takes: new(mergebot.TakeCache)}
	if got := view.WouldTake(t.Context(), snapshot, pr); !got.Take {
		t.Fatalf("with ci stopped at its limit and ci not required, WouldTake answered %+v; want a take", got)
	}
	mu.Lock()
	fact = mergebot.OwnCI{State: mergebot.OwnCIUnread, Run: 1001, Why: "rerun"}
	mu.Unlock()
	if got := view.WouldTake(t.Context(), snapshot, pr); got.Take || got.Unread == "" {
		t.Fatalf("after a rerun's timeout at the same head, WouldTake answered %+v; want unread and no take", got)
	}
}
