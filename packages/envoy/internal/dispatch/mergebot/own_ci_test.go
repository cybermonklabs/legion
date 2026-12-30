package mergebot_test

import (
	"archive/zip"
	"bytes"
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
	ownCIRepo          = "cybermonklabs/legion"
	ownCIHead          = "efa08b8ad04c4e0198b6272d7aa0661c1e44a7bc"
	ownCIBase          = "525291ceabac97d6b71b123098119f4ad7dea733"
	ownCIRun           = 51692048607
	ownCIRunID         = ownCIRepo + "/51692048607/1/ci"
	ownCICheckRun      = 159792594854
	ownCIArtifact      = 17813145958
	ownCINumber        = 6800
	ownCIHeadBranch    = "legion/INFRA-7159"
	ownCILowerBranch   = "legion/INFRA-7158"
	ownCILowerBase     = "1111111111111111111111111111111111111111"
	ownCITestedBase    = "2222222222222222222222222222222222222222"
	ownCIOtherHead     = "2222222222222222222222222222222222222222"
	ownCIFixture       = "testdata/own-ci-run-51692048607"
	ownCITimeoutNote   = "The action 'Build and test' has timed out after 20 minutes."
	ownCIRecordedLimit = 20
)

var ownCIStart = time.Date(2026, 12, 25, 0, 12, 39, 0, time.UTC)

type ownCIWant int

const (
	ownCIReady ownCIWant = iota
	ownCIUnreadFact
	ownCINotReady
)

type ownCIAnnotationPages []any

type ownCIWorld struct {
	mu          sync.Mutex
	runs        []map[string]any
	jobs        map[string]any
	annotations map[int64]any
	artifacts   map[int64][]map[string]any
	zips        map[int64][]byte
	gone        map[int64]bool
	latest      map[int64]map[string]any
	mergeBases  map[string]string
	requests    map[string]int

	annotationLastLinkOnly bool
	firstAnnotationLinks   []string
}

func newOwnCIWorld() *ownCIWorld {
	return &ownCIWorld{jobs: map[string]any{}, annotations: map[int64]any{}, artifacts: map[int64][]map[string]any{},
		zips: map[int64][]byte{}, gone: map[int64]bool{}, latest: map[int64]map[string]any{}, mergeBases: map[string]string{}, requests: map[string]int{}}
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
		case strings.HasPrefix(path, prefix+"/check-runs/") && strings.HasSuffix(path, "/annotations"):
			id, _ := strconv.ParseInt(strings.TrimSuffix(strings.TrimPrefix(path, prefix+"/check-runs/"), "/annotations"), 10, 64)
			annotations, ok := w.annotations[id]
			if !ok {
				w.requests["annotations"]++
				http.Error(rw, `{"message":"Not Found"}`, http.StatusNotFound)
				return
			}
			if pages, paged := annotations.(ownCIAnnotationPages); paged {
				page, err := strconv.Atoi(r.URL.Query().Get("page"))
				if err != nil || page < 1 || page > len(pages) || pages[page-1] == nil {
					w.requests["annotations"]++
					http.NotFound(rw, r)
					return
				}
				link := fmt.Sprintf("<%s>; rel=\"last\"", githubtest.URL(r, path+"?page="+strconv.Itoa(len(pages))))
				if page < len(pages) && !w.annotationLastLinkOnly {
					link += fmt.Sprintf(", <%s>; rel=\"next\"", githubtest.URL(r, path+"?page="+strconv.Itoa(page+1)))
				}
				if page == 1 && w.firstAnnotationLinks != nil {
					for _, field := range w.firstAnnotationLinks {
						rw.Header().Add("Link", strings.ReplaceAll(field, "{url}", githubtest.URL(r, path)))
					}
				} else {
					rw.Header().Set("Link", link)
				}
				annotations = pages[page-1]
			}
			write("annotations", annotations)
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
	return mergebotgithub.New(client).WithOwnCILimit(ownCIRecordedLimit)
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

const ownCIStartedTest = `{"id":{"started":{}},"started":{"uuid":"test","command":"test","startTimeMillis":"1798158000000"}}`

const ownCIStreamOptions = `{"id":{"optionsParsed":{}},"optionsParsed":{"cmdLine":["--repo_env=LEGION_BASE_SHA=` +
	ownCIBase + `","--repo_env=LEGION_BASE_KIND=pull-request"]}}`

const ownCIStreamInterrupted = `{"id":{"targetCompleted":{"label":"//packages/envoy:envoy"}},"aborted":{"reason":"USER_INTERRUPTED"}}`

func ownCIWithRecord(files map[string][]byte) map[string][]byte {
	stream, held := files["bep.json"]
	if !held || files["ci-failed-targets.json"] != nil {
		return files
	}
	command := "test"
	if bytes.Contains(stream, []byte(`"command":"build"`)) {
		command = "build"
	}
	files = maps.Clone(files)
	files["ci-failed-targets.json"] = ownCIStoppedRecord(command, len(stream))
	return files
}

func ownCIPlacedRecord() []byte {
	return []byte(`{"version":1,"producer":"github-actions","run_id":"` + ownCIRunID + `","command":null,` +
		`"termination":"not_started","exit_code":null,"events_read":false,"failed_targets":[],"stopped_at":null}`)
}

func ownCIStoppedRecord(command string, stoppedAt int) []byte {
	bound := "null"
	if stoppedAt >= 0 {
		bound = strconv.Itoa(stoppedAt)
	}
	return fmt.Appendf(nil, `{"version":1,"producer":"github-actions","run_id":%q,"command":%q,"termination":"timed_out",`+
		`"exit_code":124,"event_file":"incomplete","events_read":true,"failed_targets":[],"stopped_at":%s}`,
		ownCIRunID, command, bound)
}

func ownCILongRecord(command string, size, stoppedAt int) []byte {
	var rows []string
	for i := 0; len(strings.Join(rows, ",")) < size; i++ {
		rows = append(rows, fmt.Sprintf(`{"label":"//packages/envoy/internal/dispatch/mergebot:case_%d",`+
			`"configuration":"k8-fastbuild","status":"PASSED"}`, i))
	}
	return fmt.Appendf(nil, `{"version":1,"producer":"github-actions","run_id":%q,"command":%q,"termination":"timed_out",`+
		`"exit_code":124,"event_file":"incomplete","events_read":true,"failed_targets":[],"stopped_at":%d,`+
		`"test_summaries":[%s]}`, ownCIRunID, command, stoppedAt, strings.Join(rows, ","))
}

func ownCIFailedRecord(command string) []byte {
	return fmt.Appendf(nil, `{"version":1,"producer":"github-actions","run_id":%q,"command":%q,"termination":"timed_out",`+
		`"exit_code":124,"event_file":"incomplete","events_read":true,"stopped_at":null,`+
		`"failed_targets":[{"label":"//packages/envoy/cmd/dispatch:dispatch","kind":"build_failure"}]}`,
		ownCIRunID, command)
}

func ownCIGuardRecord(exit int, termination string, failed ...string) []byte {
	return fmt.Appendf(nil, `{"version":1,"producer":"github-actions","command":"test","termination":%q,`+
		`"exit_code":%d,"event_file":"complete","events_read":true,"failed_targets":[%s]}`,
		termination, exit, strings.Join(failed, ","))
}

const ownCIStartedGuard = `{"id":{"started":{}},"started":{"uuid":"guard","command":"test","startTimeMillis":"1798158300000"}}`

func ownCIStartedBuild(millis string) string {
	return `{"id":{"started":{}},"started":{"uuid":"build","command":"build","startTimeMillis":"` + millis + `"}}`
}

const cutLine = `{"id":{"progress":{"opaqueCount":99999}},"progress":{"stderr":"[2,800 / 9,144] Compiling`

func ownCITestStream(lines ...string) []byte {
	stream := withLines(nil, `{"id":{"started":{}},"started":{"uuid":"test","command":"test","startTimeMillis":"1798158000000"}}`,
		`{"id":{"targetCompleted":{"label":"//packages/envoy/checknames:checknames_test"}},"completed":{"success":true}}`)
	return append(withLines(stream, lines...), cutLine...)
}

type ownCIEventRecord struct {
	Number                 int
	BaseRef, BaseSHA, Base string
}

func (e ownCIEventRecord) file() []byte {
	base := e.Base
	if base == "" {
		base = e.BaseSHA
	}
	data, _ := json.Marshal(map[string]any{"pull_request": e.Number, "base_ref": e.BaseRef, "base_sha": e.BaseSHA,
		"head_sha": ownCIHead, "kind": "pull-request", "base": base})
	return data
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

func (w *ownCIWorld) timeout(t *testing.T, run map[string]any, files map[string][]byte, base string) {
	t.Helper()
	id := int64(run["id"].(float64))
	head := run["head_sha"].(string)
	checkRun := int64(ownCICheckRun)
	jobs := ownCIFixtureJSON(t, "jobs-attempt-1.json")
	if id != ownCIRun {
		checkRun = id + 7
		for _, job := range jobs["jobs"].([]any) {
			job := job.(map[string]any)
			job["head_sha"] = head
			job["check_run_url"] = fmt.Sprintf("https://api.github.com/repos/%s/check-runs/%d", ownCIRepo, checkRun)
		}
	}
	w.runs = append(w.runs, run)
	w.latest[id] = run
	w.jobs[fmt.Sprintf("%d/1", id)] = jobs
	var annotations []any
	if err := json.Unmarshal(mustRead(t, filepath.Join(ownCIFixture, "annotations.json")), &annotations); err != nil {
		t.Fatal(err)
	}
	w.annotations[checkRun] = annotations
	zipped := ownCIArtifactZip(t, files)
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
		w.mergeBases[ownCIBase+"..."+head] = base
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
			want: mergebot.OwnCI{State: mergebot.OwnCINotPassed, Run: realRun, Why: "no_timeout"}},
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
					w.annotations[check] = []any{}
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
	fixture := func(t *testing.T, w *ownCIWorld, files map[string][]byte) {
		t.Helper()
		w.timeout(t, fixtureRun(t), ownCIWithRecord(files), ownCIBase)
	}
	timeoutFiles := func(t *testing.T) map[string][]byte {
		return map[string][]byte{"bep.json": ownCIBuildStream(t), "event.json": event.file()}
	}
	withAnnotations := func(annotations any) func(*testing.T, *ownCIWorld) {
		return func(t *testing.T, w *ownCIWorld) {
			fixture(t, w, timeoutFiles(t))
			w.annotations[ownCICheckRun] = annotations
		}
	}
	timeout := map[string]any{"annotation_level": "failure", "message": ownCITimeoutNote}
	warning := map[string]any{"annotation_level": "warning", "message": "The runner is low on disk space."}
	failure := map[string]any{"annotation_level": "failure", "message": "The checkout failed to write a file."}
	withLinks := func(first, second any, fields ...string) func(*testing.T, *ownCIWorld) {
		return func(t *testing.T, w *ownCIWorld) {
			withAnnotations(ownCIAnnotationPages{[]any{first}, []any{second}})(t, w)
			w.firstAnnotationLinks = fields
		}
	}
	const (
		lastOne = `<{url}?page=1>; rel="last"`
		lastTwo = `<{url}?page=2>; rel="last"`
		nextTwo = `<{url}?page=2>; rel="next"`
	)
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
			fixture(t, w, map[string][]byte{"event.json": event.file(),
				"bep.json": ownCITestStream(
					fmt.Sprintf(`{"id":{"testResult":{"label":"//:x","run":1,"shard":1,"attempt":1,"configuration":{"id":"k8"}}},"testResult":{"status":%q}}`, result),
					fmt.Sprintf(`{"id":{"testSummary":{"label":"//:x","configuration":{"id":"k8"}}},"testSummary":{"overallStatus":%q}}`, summary))})
		}
	}
	type row struct {
		name     string
		world    func(*testing.T, *ownCIWorld)
		pr       func(*mergewindow.PullRequest)
		required []string
		results  mergebot.IssueResults
		want     ownCIWant
		limit    int
		unset    bool
		check    func(*testing.T, *ownCIWorld, mergebotgithub.Reads, mergewindow.PullRequest)
	}
	rows := []row{
		{name: "passed", want: ownCIReady, world: func(t *testing.T, w *ownCIWorld) {
			w.finished(ownCIRunOf(1001, 1, ownCIHead, ownCIHeadBranch, "completed", "success", ownCIStart, ownCINumber), ciJobs(1, ownCIHead, "success", 1008, passedSteps...))
		}},
		{name: "stopped_at_limit_not_required", want: ownCIReady, world: func(t *testing.T, w *ownCIWorld) { fixture(t, w, timeoutFiles(t)) },
			check: func(t *testing.T, w *ownCIWorld, reads mergebotgithub.Reads, pr mergewindow.PullRequest) {
				before := map[string]int{}
				for _, kind := range []string{"runs", "jobs", "annotations", "artifacts", "zip", "run", "compare"} {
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
		{name: "additional_failure_annotation", want: ownCINotReady, world: withAnnotations([]any{timeout, warning, failure})},
		{name: "additional_failure_annotation_first", want: ownCINotReady, world: withAnnotations([]any{failure, warning, timeout})},
		{name: "duplicate_timeout_annotation", want: ownCINotReady, world: withAnnotations([]any{timeout, timeout})},
		{name: "stopped_at_limit_sixty", want: ownCIReady, limit: 60, world: withAnnotations([]any{
			map[string]any{"annotation_level": "failure", "message": "The action 'Build and test' has timed out after 60 minutes."}, warning})},
		{name: "stopped_at_limit_sixty_where_twenty_is_set", want: ownCINotReady, world: withAnnotations([]any{
			map[string]any{"annotation_level": "failure", "message": "The action 'Build and test' has timed out after 60 minutes."}, warning})},
		{name: "stop_with_no_limit_set", want: ownCINotReady, unset: true,
			world: func(t *testing.T, w *ownCIWorld) { fixture(t, w, timeoutFiles(t)) },
			check: func(t *testing.T, w *ownCIWorld, reads mergebotgithub.Reads, pr mergewindow.PullRequest) {
				fact := reads.OwnCI(t.Context(), ownCIRepo, pr.Number, pr.Head, pr.BaseRef)
				if fact.State != mergebot.OwnCINotPassed || fact.Why != "no_limit" {
					t.Fatalf("with no limit set, a run its step limit stopped read %+v; want an ordinary failure for no_limit", fact)
				}
			}},
		{name: "stop_naming_zero_with_no_limit_set", want: ownCINotReady, unset: true, world: withAnnotations([]any{
			map[string]any{"annotation_level": "failure", "message": "The action 'Build and test' has timed out after 0 minutes."}})},
		{name: "stopped_at_limit_not_required_at_sixty", want: ownCINotReady, limit: 60,
			world: func(t *testing.T, w *ownCIWorld) { fixture(t, w, timeoutFiles(t)) }},
		{name: "timeout_annotation_of_another_action", want: ownCINotReady, world: withAnnotations([]any{
			map[string]any{"annotation_level": "failure", "message": "The action 'Lint' has timed out after 20 minutes."}})},
		{name: "timeout_annotation_without_a_number", want: ownCINotReady, world: withAnnotations([]any{
			map[string]any{"annotation_level": "failure", "message": "The action 'Build and test' has timed out after sixty minutes."}})},
		{name: "timeout_annotation_in_seconds", want: ownCINotReady, world: withAnnotations([]any{
			map[string]any{"annotation_level": "failure", "message": "The action 'Build and test' has timed out after 60 seconds."}})},
		{name: "empty_annotations", want: ownCINotReady, world: withAnnotations([]any{})},
		{name: "malformed_annotation", want: ownCIUnreadFact, world: withAnnotations([]any{timeout, map[string]any{"annotation_level": true}})},
		{name: "annotation_level_missing", want: ownCIUnreadFact, world: withAnnotations([]any{timeout, map[string]any{"message": "The checkout failed to write a file."}})},
		{name: "timeout_annotation_on_later_page", want: ownCIReady, world: withAnnotations(ownCIAnnotationPages{[]any{warning}, []any{timeout}})},
		{name: "additional_failure_annotation_on_later_page", want: ownCINotReady, world: withAnnotations(ownCIAnnotationPages{[]any{timeout}, []any{failure}})},
		{name: "annotation_last_link_without_next", want: ownCIUnreadFact, world: func(t *testing.T, w *ownCIWorld) {
			withAnnotations(ownCIAnnotationPages{[]any{timeout}, []any{failure}})(t, w)
			w.annotationLastLinkOnly = true
		}},
		{name: "annotation_page_unread", want: ownCIUnreadFact, world: withAnnotations(ownCIAnnotationPages{[]any{timeout}, nil})},
		{name: "annotation_linked_page_empty_after_timeout", want: ownCIUnreadFact, world: withAnnotations(ownCIAnnotationPages{[]any{timeout}, []any{}})},
		{name: "annotation_page_empty_before_later_failure", want: ownCIUnreadFact, world: withAnnotations(ownCIAnnotationPages{[]any{timeout}, []any{}, []any{failure}})},
		{name: "annotation_page_null_after_timeout", want: ownCIUnreadFact, world: withAnnotations(ownCIAnnotationPages{[]any{timeout}, []any(nil)})},
		{name: "annotation_failure_before_timeout_across_pages", want: ownCINotReady, world: withAnnotations(ownCIAnnotationPages{[]any{failure}, []any{timeout}})},
		{name: "annotation_last_two_then_one", want: ownCIUnreadFact, world: withLinks(timeout, failure, lastTwo+", "+lastOne)},
		{name: "annotation_last_one_then_two", want: ownCIUnreadFact, world: withLinks(timeout, failure, lastOne+", "+lastTwo)},
		{name: "annotation_split_last_one_then_two", want: ownCIUnreadFact, world: withLinks(timeout, failure, lastOne, lastTwo)},
		{name: "annotation_split_last_two_then_one", want: ownCIUnreadFact, world: withLinks(timeout, failure, lastTwo, lastOne)},
		{name: "annotation_multiple_next", want: ownCIUnreadFact, world: withLinks(timeout, warning, nextTwo, `<{url}?page=3>; rel="next"`)},
		{name: "annotation_multiple_page_numbers", want: ownCIUnreadFact, world: withLinks(timeout, failure, `<{url}?page=1&page=2>; rel="last"`)},
		{name: "annotation_invalid_page_number", want: ownCIUnreadFact, world: withLinks(timeout, failure, `<{url}?page=-1>; rel="last"`)},
		{name: "annotation_unquoted_last_only", want: ownCIUnreadFact, world: withLinks(timeout, failure, `<{url}?page=2>; rel=last`)},
		{name: "annotation_unquoted_next_failure", want: ownCINotReady, world: withLinks(timeout, failure, `<{url}?page=2>; rel=next`)},
		{name: "annotation_split_links_valid", want: ownCIReady, world: withLinks(warning, timeout, lastTwo, nextTwo)},
		{name: "annotation_last_changed", want: ownCIUnreadFact, world: withLinks(timeout, warning, nextTwo, `<{url}?page=3>; rel="last"`)},
		{name: "annotation_last_before_next", want: ownCIUnreadFact, world: withLinks(timeout, warning, lastOne+", "+nextTwo)},
		{name: "annotation_skipped_next", want: ownCIUnreadFact, world: withLinks(timeout, failure, `<{url}?page=3>; rel="next"`)},
		{name: "annotation_malformed_relation", want: ownCIUnreadFact, world: withLinks(timeout, failure, `<{url}?page=2>; rel="next`)},
		{name: "annotation_other_origin", want: ownCIUnreadFact, world: withLinks(timeout, failure, `<https://other.invalid/?page=2>; rel=next`)},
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
		{name: "stop_beside_failed_report_step", want: ownCINotReady, world: withStep(false, "Collect test reports", "conclusion", "failure")},
		{name: "stop_after_failed_inventory_step", want: ownCINotReady, world: withStep(false, "Check test inventory against the comparison base", "conclusion", "failure")},
		{name: "test_failed_summary_passed", want: ownCINotReady, world: withTestOutcomes("FAILED", "PASSED")},
		{name: "test_passed_summary_failed", want: ownCINotReady, world: withTestOutcomes("PASSED", "FAILED")},
		{name: "failure_before_timeout", want: ownCINotReady, world: func(t *testing.T, w *ownCIWorld) {
			fixture(t, w, map[string][]byte{"event.json": event.file(), "bep.json": withLines(ownCIBuildStream(t),
				`{"id":{"targetCompleted":{"label":"//packages/envoy/internal/dispatch/mergebot:mergebot","configuration":{"id":"k8"}}},"completed":{"failureDetail":{"message":"compile error"}}}`)})
		}},
		{name: "build_stream_failed_then_test_cut", want: ownCIUnreadFact, world: func(t *testing.T, w *ownCIWorld) {
			fixture(t, w, map[string][]byte{"event.json": event.file(), "build.json": withLines(ownCIBuildStream(t),
				`{"id":{"targetCompleted":{"label":"//packages/envoy/cmd/dispatch:dispatch"}},"aborted":{"reason":"ANALYSIS_FAILURE"}}`,
				`{"id":{"buildFinished":{}},"finished":{"exitCode":{"name":"BUILD_FAILURE","code":1}}}`), "bep.json": ownCITestStream()})
		}},
		{name: "test_stream_without_build_stream", want: ownCIReady, world: func(t *testing.T, w *ownCIWorld) {
			stopped := withLines(nil, ownCIStartedTest, ownCIStreamOptions, ownCIStreamInterrupted)
			fixture(t, w, map[string][]byte{"event.json": event.file(),
				"ci-failed-targets.json":       ownCIStoppedRecord("test", len(stopped)),
				"ci-failed-targets-build.json": ownCIPlacedRecord(),
				"bep.json":                     stopped})
		}},
		{name: "build_record_of_a_command_that_ran", want: ownCIUnreadFact, world: func(t *testing.T, w *ownCIWorld) {
			stopped := withLines(nil, ownCIStartedTest, ownCIStreamOptions, ownCIStreamInterrupted)
			fixture(t, w, map[string][]byte{"event.json": event.file(),
				"ci-failed-targets.json":       ownCIStoppedRecord("test", len(stopped)),
				"ci-failed-targets-build.json": ownCIStoppedRecord("build", len(stopped)),
				"bep.json":                     stopped})
		}},
		{name: "record_without_a_failed_targets_list", want: ownCIUnreadFact, world: func(t *testing.T, w *ownCIWorld) {
			stopped := withLines(nil, ownCIStartedBuild("1798158600000"), ownCIStreamOptions, ownCIStreamInterrupted)
			fixture(t, w, map[string][]byte{"event.json": event.file(),
				"ci-failed-targets.json": fmt.Appendf(nil, `{"version":1,"run_id":"`+ownCIRunID+`","command":"build","termination":"timed_out","exit_code":124,`+
					`"events_read":true,"stopped_at":%d}`, len(stopped)),
				"bep.json": stopped})
		}},
		{name: "interrupted_record_of_a_crash", want: ownCIUnreadFact, world: func(t *testing.T, w *ownCIWorld) {
			stopped := withLines(nil, ownCIStartedBuild("1798158600000"), ownCIStreamOptions, ownCIStreamInterrupted)
			fixture(t, w, map[string][]byte{"event.json": event.file(),
				"ci-failed-targets.json": fmt.Appendf(nil, `{"version":1,"run_id":"`+ownCIRunID+`","command":"build","termination":"interrupted","exit_code":139,`+
					`"events_read":true,"failed_targets":[],"stopped_at":%d}`, len(stopped)),
				"bep.json": stopped})
		}},
		{name: "record_of_another_run", want: ownCIUnreadFact, world: func(t *testing.T, w *ownCIWorld) {
			stopped := withLines(nil, ownCIStartedBuild("1798158600000"), ownCIStreamOptions, ownCIStreamInterrupted)
			fixture(t, w, map[string][]byte{"event.json": event.file(),
				"ci-failed-targets.json": fmt.Appendf(nil, `{"version":1,"run_id":"cybermonklabs/legion/99999999999/1/ci","command":"build",`+
					`"termination":"timed_out","exit_code":124,"events_read":true,"failed_targets":[],"stopped_at":%d}`, len(stopped)),
				"bep.json": stopped})
		}},
		{name: "record_of_an_unknown_version", want: ownCIUnreadFact, world: func(t *testing.T, w *ownCIWorld) {
			stopped := withLines(nil, ownCIStartedBuild("1798158600000"), ownCIStreamOptions, ownCIStreamInterrupted)
			fixture(t, w, map[string][]byte{"event.json": event.file(),
				"ci-failed-targets.json": fmt.Appendf(nil, `{"version":2,"run_id":"`+ownCIRunID+`","command":"build",`+
					`"termination":"timed_out","exit_code":124,"events_read":true,"failed_targets":[],"stopped_at":%d}`, len(stopped)),
				"bep.json": stopped})
		}},
		{name: "stopped_record_that_exited_one", want: ownCIUnreadFact, world: func(t *testing.T, w *ownCIWorld) {
			stopped := withLines(nil, ownCIStartedBuild("1798158600000"), ownCIStreamOptions, ownCIStreamInterrupted)
			fixture(t, w, map[string][]byte{"event.json": event.file(),
				"ci-failed-targets.json": fmt.Appendf(nil, `{"version":1,"run_id":"`+ownCIRunID+`","command":"build",`+
					`"termination":"timed_out","exit_code":1,"events_read":true,"failed_targets":[],"stopped_at":%d}`, len(stopped)),
				"bep.json": stopped})
		}},
		{name: "stopped_record_that_exited_zero", want: ownCIUnreadFact, world: func(t *testing.T, w *ownCIWorld) {
			stopped := withLines(nil, ownCIStartedBuild("1798158600000"), ownCIStreamOptions, ownCIStreamInterrupted)
			fixture(t, w, map[string][]byte{"event.json": event.file(),
				"ci-failed-targets.json": fmt.Appendf(nil, `{"version":1,"run_id":"`+ownCIRunID+`","command":"build","termination":"timed_out","exit_code":0,`+
					`"events_read":true,"failed_targets":[],"stopped_at":%d}`, len(stopped)),
				"bep.json": stopped})
		}},
		{name: "stopped_in_the_test_build_phase", want: ownCIUnreadFact, world: func(t *testing.T, w *ownCIWorld) {
			fixture(t, w, map[string][]byte{"event.json": event.file(),
				"test-build.json": withLines(withLines(nil, ownCIStartedBuild("1798157900000"), ownCIStreamOptions,
					`{"id":{"targetCompleted":{"label":"//packages/envoy/checknames:checknames"}},"completed":{"success":true}}`),
				)})
		}},
		{name: "stopped_in_the_build_phase", want: ownCIUnreadFact, world: func(t *testing.T, w *ownCIWorld) {
			fixture(t, w, map[string][]byte{"event.json": event.file(),
				"bep.json":   withLines(nil, ownCIStartedTest, ownCIStreamOptions, ownCIBuildSucceeded),
				"build.json": withLines(nil, ownCIStartedBuild("1798158600000"), ownCIStreamInterrupted)})
		}},
		{name: "stopped_stream_ends_interrupted", want: ownCIReady, world: func(t *testing.T, w *ownCIWorld) {
			fixture(t, w, map[string][]byte{"event.json": event.file(),
				"bep.json": withLines(nil, ownCIStartedBuild("1798158600000"), ownCIStreamOptions, ownCIStreamInterrupted,
					`{"id":{"buildFinished":{}},"finished":{"exitCode":{"name":"INTERRUPTED","code":8}}}`)})
		}},
		{name: "stopped_stream_ends_with_another_code", want: ownCINotReady, world: func(t *testing.T, w *ownCIWorld) {
			fixture(t, w, map[string][]byte{"event.json": event.file(),
				"bep.json": withLines(nil, ownCIStartedBuild("1798158600000"), ownCIStreamOptions, ownCIStreamInterrupted,
					`{"id":{"buildFinished":{}},"finished":{"exitCode":{"name":"BUILD_FAILURE","code":1}}}`)})
		}},
		{name: "interrupted_before_the_stopped_stream", want: ownCINotReady, world: func(t *testing.T, w *ownCIWorld) {
			fixture(t, w, map[string][]byte{"event.json": event.file(),
				"bep.json": withLines(nil, ownCIStartedBuild("1798158600000"), ownCIStreamOptions,
					`{"id":{"targetCompleted":{"label":"//packages/envoy/cmd/dispatch:dispatch"}},"aborted":{"reason":"ANALYSIS_FAILURE"}}`)})
		}},
		{name: "stream_without_a_start_time", want: ownCIUnreadFact, world: func(t *testing.T, w *ownCIWorld) {
			fixture(t, w, map[string][]byte{"event.json": event.file(),
				"bep.json": withLines(nil, `{"id":{"started":{}},"started":{"uuid":"test","command":"test"}}`,
					ownCIStreamOptions, ownCIBuildSucceeded),
				"build.json": withLines(nil, ownCIStartedBuild("1798158600000"), ownCIStreamInterrupted)})
		}},
		{name: "failed_guard_before_the_stopped_build", want: ownCIUnreadFact, world: func(t *testing.T, w *ownCIWorld) {
			fixture(t, w, map[string][]byte{"event.json": event.file(),
				"bep.json": withLines(nil, ownCIStartedTest, ownCIStreamOptions, ownCIBuildSucceeded),
				"go-work-sum-bep.json": withLines(nil, ownCIStartedGuard, ownCIStreamOptions,
					`{"id":{"testSummary":{"label":"//bazel/go:check_go_work_sum"}},"testSummary":{"overallStatus":"FAILED"}}`,
					`{"id":{"buildFinished":{}},"finished":{"exitCode":{"name":"TESTS_FAILED","code":3}}}`),
				"build.json": withLines(nil, ownCIStartedBuild("1798158600000"), ownCIStreamInterrupted)})
		}},
		{name: "final_build_without_a_test_stream", want: ownCIUnreadFact, world: func(t *testing.T, w *ownCIWorld) {
			fixture(t, w, map[string][]byte{"event.json": event.file(),
				"build.json": withLines(nil, ownCIStartedBuild("1798158600000"), ownCIStreamOptions, ownCIStreamInterrupted)})
		}},
		{name: "streams_state_another_base", want: ownCIUnreadFact, world: func(t *testing.T, w *ownCIWorld) {
			fixture(t, w, map[string][]byte{"event.json": event.file(),
				"bep.json": withLines(nil, ownCIStartedTest, ownCIStreamOptions, ownCIBuildSucceeded),
				"build.json": withLines(nil, ownCIStartedBuild("1798158600000"),
					`{"id":{"optionsParsed":{}},"optionsParsed":{"cmdLine":["--repo_env=LEGION_BASE_SHA=`+ownCILowerBase+`","--repo_env=LEGION_BASE_KIND=pull-request"]}}`,
					ownCIStreamInterrupted)})
		}},
		{name: "streams_start_at_one_moment", want: ownCIUnreadFact, world: func(t *testing.T, w *ownCIWorld) {
			fixture(t, w, map[string][]byte{"event.json": event.file(),
				"bep.json":   withLines(nil, ownCIStartedTest, ownCIStreamOptions, ownCIBuildSucceeded),
				"build.json": withLines(nil, ownCIStartedBuild("1798158000000"), ownCIStreamInterrupted)})
		}},
		{name: "stream_finishes_twice", want: ownCIUnreadFact, world: func(t *testing.T, w *ownCIWorld) {
			fixture(t, w, map[string][]byte{"event.json": event.file(),
				"bep.json": withLines(nil, ownCIStartedTest, ownCIStreamOptions, ownCIBuildSucceeded),
				"build.json": withLines(nil, ownCIStartedBuild("1798158600000"), ownCIStreamInterrupted,
					`{"id":{"buildFinished":{}},"finished":{"exitCode":{"name":"BUILD_FAILURE","code":1}}}`,
					`{"id":{"buildFinished":{}},"finished":{"exitCode":{"name":"INTERRUPTED","code":8}}}`)})
		}},
		{name: "artifact_of_other_attempt", want: ownCIUnreadFact, world: func(t *testing.T, w *ownCIWorld) {
			fixture(t, w, timeoutFiles(t))
			rerun := maps.Clone(w.latest[ownCIRun])
			rerun["run_attempt"] = float64(2)
			w.latest[ownCIRun] = rerun
		}, check: func(t *testing.T, w *ownCIWorld, reads mergebotgithub.Reads, pr mergewindow.PullRequest) {
			early := newOwnCIWorld()
			fixture(t, early, timeoutFiles(t))
			early.artifacts[ownCIRun][0]["created_at"] = ownCIStart.Add(-time.Minute).Format(time.RFC3339)
			if fact := ownCIReads(t, early).OwnCI(t.Context(), ownCIRepo, pr.Number, pr.Head, pr.BaseRef); fact.State != mergebot.OwnCIUnread {
				t.Fatalf("an artifact made before the attempt started gave %+v, want unread", fact)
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
		{name: "annotation_unread", want: ownCIUnreadFact, world: func(t *testing.T, w *ownCIWorld) {
			fixture(t, w, timeoutFiles(t))
			delete(w.annotations, ownCICheckRun)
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
			w.annotations[1008] = []any{map[string]any{"annotation_level": "failure", "message": "The job running on runner GitHub Actions 1000 has exceeded the maximum execution time of 45 minutes."}}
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
		{name: "timeout_rerun_unread", want: ownCIUnreadFact, world: func(t *testing.T, w *ownCIWorld) {
			run := fixtureRun(t)
			run["run_attempt"] = float64(2)
			run["run_started_at"] = ownCIStart.Add(time.Hour).Format(time.RFC3339)
			fixture(t, w, timeoutFiles(t))
			w.runs[0], w.latest[ownCIRun] = run, run
			w.jobs[fmt.Sprintf("%d/2", ownCIRun)] = ciJobs(2, ownCIHead, "failure", ownCICheckRun, onlyBuildFailed...)
		}},
		{name: "upper_layer_timeout_ready", want: ownCIReady, world: func(t *testing.T, w *ownCIWorld) {
			lower := ownCIEventRecord{Number: 6801, BaseRef: ownCILowerBranch, BaseSHA: ownCILowerBase}
			build := bytes.ReplaceAll(ownCIBuildStream(t), []byte(ownCIBase), []byte(ownCILowerBase))
			run := fixtureRun(t)
			run["pull_requests"] = []any{map[string]any{"number": 6801}}
			w.timeout(t, run, ownCIWithRecord(map[string][]byte{"event.json": lower.file(), "bep.json": build}), "")
		}, pr: func(p *mergewindow.PullRequest) { p.Number, p.BaseRef = 6801, ownCILowerBranch }},
		{name: "field_empty_own_record", want: ownCIReady, world: func(t *testing.T, w *ownCIWorld) {
			run := fixtureRun(t)
			run["pull_requests"] = []any{}
			w.timeout(t, run, ownCIWithRecord(timeoutFiles(t)), ownCIBase)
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
				"bep.json": bytes.ReplaceAll(ownCIBuildStream(t), []byte(ownCIBase), []byte(ownCILowerBase))}, "")
			w.mergeBases[ownCILowerBase+"..."+ownCIHead] = ownCILowerBase
		}},
		{name: "both_prs_listed_other_base", want: ownCIUnreadFact, world: func(t *testing.T, w *ownCIWorld) {
			run := fixtureRun(t)
			run["pull_requests"] = []any{map[string]any{"number": ownCINumber}, map[string]any{"number": 6950}}
			other := ownCIEventRecord{Number: 6950, BaseRef: ownCILowerBranch, BaseSHA: ownCILowerBase}
			w.timeout(t, run, map[string][]byte{"event.json": other.file(),
				"bep.json": bytes.ReplaceAll(ownCIBuildStream(t), []byte(ownCIBase), []byte(ownCILowerBase))}, "")
			w.mergeBases[ownCILowerBase+"..."+ownCIHead] = ownCILowerBase
		}},
		{name: "base_record_missing", want: ownCIUnreadFact, world: func(t *testing.T, w *ownCIWorld) {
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
		{name: "annotation_not_failure", want: ownCINotReady, world: func(t *testing.T, w *ownCIWorld) {
			fixture(t, w, timeoutFiles(t))
			w.annotations[ownCICheckRun] = []any{map[string]any{"annotation_level": "warning", "message": ownCITimeoutNote}}
		}},
		{name: "base_not_merge_base", want: ownCIUnreadFact, world: func(t *testing.T, w *ownCIWorld) {
			fixture(t, w, map[string][]byte{"event.json": event.file(),
				"bep.json": bytes.ReplaceAll(ownCIBuildStream(t), []byte(ownCIBase), []byte(ownCITestedBase))})
			w.mergeBases[ownCIBase+"..."+ownCITestedBase] = ownCILowerBase
		}},
		{name: "base_after_the_event", want: ownCIReady, world: func(t *testing.T, w *ownCIWorld) {
			after := ownCIEventRecord{Number: ownCINumber, BaseRef: "main", BaseSHA: ownCIBase, Base: ownCITestedBase}
			fixture(t, w, map[string][]byte{"event.json": after.file(),
				"bep.json": bytes.ReplaceAll(ownCIBuildStream(t), []byte(ownCIBase), []byte(ownCITestedBase))})
		}},
		{name: "tests_end_with_no_tests_found", want: ownCINotReady, world: func(t *testing.T, w *ownCIWorld) {
			fixture(t, w, map[string][]byte{"event.json": event.file(),
				"bep.json": withLines(nil, ownCIStartedTest, ownCIStreamOptions,
					`{"id":{"buildFinished":{}},"finished":{"exitCode":{"name":"NO_TESTS_FOUND","code":4}}}`)})
		}},
		{name: "failed_guard_record_without_a_stream", want: ownCIUnreadFact, world: func(t *testing.T, w *ownCIWorld) {
			fixture(t, w, map[string][]byte{"event.json": event.file(),
				"ci-failed-targets-guard.json": ownCIGuardRecord(2, "exited", `{"label":"//bazel/go:check_go_work_sum"}`),
				"bep.json":                     withLines(nil, ownCIStartedTest, ownCIStreamOptions, ownCIBuildSucceeded),
				"build.json":                   withLines(nil, ownCIStartedBuild("1798158600000"), ownCIStreamInterrupted)})
		}},
		{name: "guard_record_with_its_passed_stream", want: ownCIUnreadFact, world: func(t *testing.T, w *ownCIWorld) {
			fixture(t, w, map[string][]byte{"event.json": event.file(),
				"ci-failed-targets-guard.json": ownCIGuardRecord(0, "exited"),
				"bep.json":                     withLines(nil, ownCIStartedTest, ownCIStreamOptions, ownCIBuildSucceeded),
				"go-work-sum-bep.json": withLines(nil, ownCIStartedGuard, ownCIStreamOptions,
					`{"id":{"testSummary":{"label":"//bazel/go:check_go_work_sum"}},"testSummary":{"overallStatus":"PASSED"}}`,
					ownCIBuildSucceeded),
				"build.json": withLines(nil, ownCIStartedBuild("1798158600000"), ownCIStreamInterrupted)})
		}},
		{name: "guard_record_without_its_stream", want: ownCIUnreadFact, world: func(t *testing.T, w *ownCIWorld) {
			fixture(t, w, map[string][]byte{"event.json": event.file(),
				"ci-failed-targets-guard.json": ownCIGuardRecord(0, "exited"),
				"bep.json":                     withLines(nil, ownCIStartedTest, ownCIStreamOptions, ownCIBuildSucceeded),
				"build.json":                   withLines(nil, ownCIStartedBuild("1798158600000"), ownCIStreamInterrupted)})
		}},
		{name: "failure_after_the_recorder_bound", want: ownCIReady, world: func(t *testing.T, w *ownCIWorld) {
			stopped := withLines(nil, ownCIStartedBuild("1798158600000"), ownCIStreamOptions, ownCIStreamInterrupted)
			fixture(t, w, map[string][]byte{"event.json": event.file(),
				"ci-failed-targets.json": ownCIStoppedRecord("build", len(stopped)),
				"bep.json": withLines(stopped,
					`{"id":{"targetCompleted":{"label":"//packages/envoy/cmd/dispatch:dispatch"}},"completed":{"failureDetail":{"message":"cleanup removed the output"}}}`)})
		}},
		{name: "record_bound_past_the_stream", want: ownCIUnreadFact, world: func(t *testing.T, w *ownCIWorld) {
			stopped := withLines(nil, ownCIStartedBuild("1798158600000"), ownCIStreamOptions, ownCIStreamInterrupted)
			fixture(t, w, map[string][]byte{"event.json": event.file(),
				"ci-failed-targets.json": ownCIStoppedRecord("build", len(stopped)+4096),
				"bep.json":               stopped})
		}},
		{name: "failure_before_the_recorder_bound", want: ownCINotReady, world: func(t *testing.T, w *ownCIWorld) {
			stopped := withLines(nil, ownCIStartedBuild("1798158600000"), ownCIStreamOptions, ownCIStreamInterrupted,
				`{"id":{"targetCompleted":{"label":"//packages/envoy/cmd/dispatch:dispatch"}},"completed":{"failureDetail":{"message":"compile error"}}}`)
			fixture(t, w, map[string][]byte{"event.json": event.file(),
				"ci-failed-targets.json": ownCIStoppedRecord("build", len(stopped)),
				"bep.json":               stopped})
		}},
		{name: "long_record_of_many_tests", want: ownCIReady, world: func(t *testing.T, w *ownCIWorld) {
			stopped := withLines(nil, ownCIStartedBuild("1798158600000"), ownCIStreamOptions, ownCIStreamInterrupted)
			fixture(t, w, map[string][]byte{"event.json": event.file(),
				"ci-failed-targets.json": ownCILongRecord("build", 96_234, len(stopped)),
				"bep.json":               stopped})
		}},
		{name: "stopped_record_without_a_bound", want: ownCIUnreadFact, world: func(t *testing.T, w *ownCIWorld) {
			fixture(t, w, map[string][]byte{"event.json": event.file(),
				"ci-failed-targets.json": ownCIStoppedRecord("build", -1),
				"bep.json":               withLines(nil, ownCIStartedBuild("1798158600000"), ownCIStreamOptions, ownCIStreamInterrupted)})
		}},
		{name: "record_names_a_failed_target", want: ownCINotReady, world: func(t *testing.T, w *ownCIWorld) {
			stopped := withLines(nil, ownCIStartedBuild("1798158600000"), ownCIStreamOptions, ownCIStreamInterrupted)
			fixture(t, w, map[string][]byte{"event.json": event.file(),
				"ci-failed-targets.json": ownCIFailedRecord("build"),
				"bep.json": append(stopped,
					`{"id":{"targetCompleted":{"label":"//packages/envoy/cmd/dispatch:dispatch"}},"completed":{"failureDetail":{"message":"compile error"}}}`...)})
		}},
		{name: "passed_guard_without_its_record", want: ownCIUnreadFact, world: func(t *testing.T, w *ownCIWorld) {
			fixture(t, w, map[string][]byte{"event.json": event.file(),
				"bep.json": withLines(nil, ownCIStartedTest, ownCIStreamOptions, ownCIBuildSucceeded),
				"go-work-sum-bep.json": withLines(nil, ownCIStartedGuard, ownCIStreamOptions,
					`{"id":{"testSummary":{"label":"//bazel/go:check_go_work_sum"}},"testSummary":{"overallStatus":"PASSED"}}`,
					ownCIBuildSucceeded),
				"build.json": withLines(nil, ownCIStartedBuild("1798158600000"), ownCIStreamInterrupted)})
		}},
		{name: "guard_ends_with_no_tests_found", want: ownCIUnreadFact, world: func(t *testing.T, w *ownCIWorld) {
			fixture(t, w, map[string][]byte{"event.json": event.file(),
				"bep.json": withLines(nil, ownCIStartedTest, ownCIStreamOptions, ownCIBuildSucceeded),
				"go-work-sum-bep.json": withLines(nil, ownCIStartedGuard, ownCIStreamOptions,
					`{"id":{"buildFinished":{}},"finished":{"exitCode":{"name":"NO_TESTS_FOUND","code":4}}}`),
				"build.json": withLines(nil, ownCIStartedBuild("1798158600000"), ownCIStreamInterrupted)})
		}},
		{name: "last_stream_finished", want: ownCINotReady, world: func(t *testing.T, w *ownCIWorld) {
			fixture(t, w, map[string][]byte{"event.json": event.file(), "bep.json": withLines(ownCIBuildStream(t),
				`{"id":{"buildFinished":{}},"finished":{"exitCode":{"name":"SUCCESS"}}}`)})
		}},
		{name: "base_kind_merged_range", want: ownCIUnreadFact, world: func(t *testing.T, w *ownCIWorld) {
			fixture(t, w, map[string][]byte{"event.json": event.file(), "bep.json": bytes.ReplaceAll(ownCIBuildStream(t), []byte("pull-request"), []byte("merged-range"))})
		}},
		{name: "failed_test_result", want: ownCINotReady, world: func(t *testing.T, w *ownCIWorld) {
			fixture(t, w, map[string][]byte{"event.json": event.file(),
				"bep.json": ownCITestStream(`{"id":{"testResult":{"label":"//packages/envoy/x:x_test","run":1,"shard":1,"attempt":1,"configuration":{"id":"k8"}}},"testResult":{"status":"FAILED"}}`)})
		}},
		{name: "failed_test_summary", want: ownCINotReady, world: func(t *testing.T, w *ownCIWorld) {
			fixture(t, w, map[string][]byte{"event.json": event.file(),
				"bep.json": ownCITestStream(`{"id":{"testSummary":{"label":"//packages/envoy/x:x_test","configuration":{"id":"k8"}}},"testSummary":{"overallStatus":"FAILED"}}`)})
		}},
		{name: "build_stream_finished_without_success", want: ownCIUnreadFact, world: func(t *testing.T, w *ownCIWorld) {
			fixture(t, w, map[string][]byte{"event.json": event.file(), "bep.json": ownCITestStream(),
				"build.json": withLines(ownCIBuildStream(t), `{"id":{"buildFinished":{}},"finished":{"exitCode":{"name":"BUILD_FAILURE","code":1}}}`)})
		}},
		{name: "build_stream_unfinished", want: ownCIUnreadFact, world: func(t *testing.T, w *ownCIWorld) {
			fixture(t, w, map[string][]byte{"event.json": event.file(), "build.json": ownCIBuildStream(t), "bep.json": ownCITestStream()})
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
			fixture(t, w, map[string][]byte{"event.json": event.file(),
				"bep.json": ownCITestStream(`{"id":{"testResult":{"label":"//packages/envoy/x:x_test","run":1,"shard":1,"attempt":1,"configuration":{"id":"k8"}}},"testResult":{"testAttemptDurationMillis":"12"}}`)})
		}},
		{name: "test_summary_without_status", want: ownCIUnreadFact, world: func(t *testing.T, w *ownCIWorld) {
			fixture(t, w, map[string][]byte{"event.json": event.file(),
				"bep.json": ownCITestStream(`{"id":{"testSummary":{"label":"//packages/envoy/x:x_test","configuration":{"id":"k8"}}},"testSummary":{"totalRunCount":1}}`)})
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
			if row.limit != 0 || row.unset {
				reads = reads.WithOwnCILimit(row.limit)
			}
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
