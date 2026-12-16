package delivery

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/specresults"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/githubtest"
)

// The run these tests read: attempt 1 of run 7001 of acme/widgets, project CIRS's default
// repository, a pull_request run of ci.yaml at ciResultsHead on the branch topic, and two legs of
// its job test-arm64: leg 1, whose check run is 501 and whose report is artifact 9001, and leg 2,
// whose check run is 502 and whose report is artifact 9002.
const (
	ciResultsProject = "CIRS"
	ciResultsRunID   = 7001
	ciResultsHead    = "1111111111111111111111111111111111111111"
	ciResultsOther   = "2222222222222222222222222222222222222222"
	// ciResultsTree is the root tree of ciResultsHead, which each leg's report names as the tree
	// it tested, and ciResultsMerged another, a merge's of the head into its base.
	ciResultsTree    = "4444444444444444444444444444444444444444"
	ciResultsMerged  = "5555555555555555555555555555555555555555"
	ciResultsJob     = "test-arm64"
	ciResultsPackage = "example.com/widgets"
)

// The legs of ciResultsJob, each with its check run and its report's artifact.
var ciResultsLegs = [2]struct {
	leg      string
	checkRun int64
	artifact int64
}{{"1", 501, 9001}, {"2", 502, 9002}}

// ciResultsKey is the run and attempt each test reads.
var ciResultsKey = specresults.RunKey{Repository: deliveryRepo, RunID: ciResultsRunID, Attempt: 1}

// The times GitHub names of the run's attempt 1: each leg ran from legStarted to legCompleted, and
// uploaded its report at legUploaded. A re-run's attempt 2 ran its legs from rerunStarted to
// rerunCompleted, and uploaded at rerunUploaded.
var (
	legStarted     = time.Date(2026, 12, 1, 10, 1, 0, 0, time.UTC)
	legUploaded    = time.Date(2026, 12, 1, 10, 10, 0, 0, time.UTC)
	legCompleted   = time.Date(2026, 12, 1, 10, 15, 0, 0, time.UTC)
	rerunStarted   = time.Date(2026, 12, 1, 11, 1, 0, 0, time.UTC)
	rerunUploaded  = time.Date(2026, 12, 1, 11, 10, 0, 0, time.UTC)
	rerunCompleted = time.Date(2026, 12, 1, 11, 15, 0, 0, time.UTC)
)

// ciResultsCheck is one program check of the spec files, of the test name in ciResultsPackage and
// the job, about thing.
func ciResultsCheck(id, test, job, thing string) string {
	return fmt.Sprintf(`---
type: check
id: %s
serves: the-widgets-hold
subject: code
procedure: program
test:
  runner: go
  selector: %s %s
  job: %s
claim: The %s test passes.
procedure_text:
  - The program runs the %s test one time.
failing_example:
  - A %s test that fails.
`, id, ciResultsPackage, test, job, thing, thing, thing)
}

// ciResultsSpecFiles is .dispatch/spec at ciResultsHead: one statement and four program checks,
// three of the job test-arm64 (widget-passes, gadget-holds and gizmo-passes, whose test no report
// holds) and one of the job test-x86_64, of which the attempt has no leg.
var ciResultsSpecFiles = map[string]string{"widgets.yaml": `---
type: requirement
id: the-widgets-hold
kind: behavior
text:
  - The widgets hold on each commit.
` + ciResultsCheck("widget-passes", "TestWidget", ciResultsJob, "widget") +
	ciResultsCheck("gadget-holds", "TestGadget", ciResultsJob, "gadget") +
	ciResultsCheck("gizmo-passes", "TestGizmo", ciResultsJob, "gizmo") +
	ciResultsCheck("lint-passes", "TestLint", "test-x86_64", "lint")}

// goTestReport is a go test -json report of ciResultsPackage as go test writes one: each test, a
// name and its outcome (pass or fail), with its frames and one line of output, and the package's
// end.
func goTestReport(t *testing.T, tests ...[2]string) string {
	t.Helper()
	var report strings.Builder
	line := func(event map[string]any) { report.WriteString(reportLines(t, event)) }
	output := func(test, text string, frame bool) {
		event := map[string]any{"Action": "output", "Package": ciResultsPackage, "Output": text}
		if test != "" {
			event["Test"] = test
		}
		if frame {
			event["OutputType"] = "frame"
		}
		line(event)
	}
	line(map[string]any{"Action": "start", "Package": ciResultsPackage})
	end := "pass"
	for _, test := range tests {
		name, outcome := test[0], test[1]
		line(map[string]any{"Action": "run", "Package": ciResultsPackage, "Test": name})
		output(name, "=== RUN   "+name+"\n", true)
		output(name, "    widgets_test.go:9: "+name+" read the widget\n", false)
		output(name, fmt.Sprintf("--- %s: %s (0.00s)\n", strings.ToUpper(outcome), name), true)
		line(map[string]any{"Action": outcome, "Package": ciResultsPackage, "Test": name, "Elapsed": 0})
		if outcome == "fail" {
			end = "fail"
		}
	}
	if end == "fail" {
		output("", "FAIL\n", true)
		output("", "FAIL\t"+ciResultsPackage+"\t0.01s\n", true)
	} else {
		output("", "ok  \t"+ciResultsPackage+"\t0.01s\n", true)
	}
	line(map[string]any{"Action": end, "Package": ciResultsPackage, "Elapsed": 0.01})
	return report.String()
}

// reportLines is events, each a go test -json event, as the lines of a report.
func reportLines(t *testing.T, events ...map[string]any) string {
	t.Helper()
	var report strings.Builder
	for _, event := range events {
		encoded, err := json.Marshal(event)
		if err != nil {
			t.Fatalf("encode a report event: %v", err)
		}
		report.Write(encoded)
		report.WriteByte('\n')
	}
	return report.String()
}

// ciResultsGitHub is the GitHub a read of a CI run reads, on fakeGitHub's installation and token
// of acme/widgets: the run, its attempt's jobs, the files at a commit (the tree and blobs of
// .dispatch/spec), each commit's root tree (trees), and the run's artifacts, each one's download a
// redirect to a storage of its own (artifactStorage), which refuses the installation token. A
// status set in runStatus answers the run's read with it, and onRunRead, where set, changes the
// run after each read of it is answered. Every request made of it is counted in asked, and each
// read of the attempt's jobs in jobsAsked. Each field is read under mu at each request, so a test
// changes the run between two reads.
type ciResultsGitHub struct {
	mu        sync.Mutex
	run       map[string]any
	runStatus int
	onRunRead func(g *ciResultsGitHub)
	jobs      []map[string]any
	files     map[string]map[string]string
	trees     map[string]string
	artifacts []map[string]any
	downloads map[int64]string
	asked     atomic.Int64
	jobsAsked atomic.Int64
	client    *githubapp.Client
}

// newCIResultsGitHub is the GitHub of a completed pull_request run of ci.yaml of acme/widgets at
// ciResultsHead on the branch topic, whose head repository is acme/widgets: its two legs of
// test-arm64, leg 1's report passing TestWidget and TestOther, a test no check names, and leg 2's
// failing TestGadget, each uploaded while its leg ran.
func newCIResultsGitHub(t *testing.T) *ciResultsGitHub {
	t.Helper()
	g := &ciResultsGitHub{
		run: map[string]any{
			"id": ciResultsRunID, "run_attempt": 1, "path": contracts.CIResultsPath, "event": "pull_request",
			"status": "completed", "conclusion": "failure", "head_branch": "topic", "head_sha": ciResultsHead,
			"created_at": "2026-12-01T10:00:00Z", "updated_at": "2026-12-01T10:20:00Z",
			"repository": map[string]any{"full_name": deliveryRepo}, "head_repository": map[string]any{"full_name": deliveryRepo},
			"pull_requests": []any{map[string]any{"number": 42}},
		},
		files:     map[string]map[string]string{ciResultsHead: ciResultsSpecFiles},
		trees:     map[string]string{ciResultsHead: ciResultsTree},
		downloads: map[int64]string{},
	}
	for _, leg := range ciResultsLegs {
		g.addJob(ciResultsJob+" ("+leg.leg+")", leg.checkRun, "success", legStarted, legCompleted)
	}
	g.upload(t, ciResultsLegs[0].artifact, "1", legUploaded, goTestReport(t, [2]string{"TestWidget", "pass"}, [2]string{"TestOther", "pass"}))
	g.upload(t, ciResultsLegs[1].artifact, "2", legUploaded, goTestReport(t, [2]string{"TestGadget", "fail"}))

	fake := newFakeGitHub(t)
	repo := "GET /repos/" + deliveryRepo
	fake.handle(repo+"/actions/runs/{run_id}", func(w http.ResponseWriter, r *http.Request) {
		g.mu.Lock()
		defer g.mu.Unlock()
		if g.runStatus != 0 {
			w.WriteHeader(g.runStatus)
			mustEncode(t, w, map[string]any{"message": http.StatusText(g.runStatus)})
			return
		}
		mustEncode(t, w, g.run)
		if g.onRunRead != nil {
			g.onRunRead(g)
		}
	})
	fake.handle(repo+"/actions/runs/{run_id}/attempts/{attempt}/jobs", func(w http.ResponseWriter, r *http.Request) {
		g.mu.Lock()
		defer g.mu.Unlock()
		g.jobsAsked.Add(1)
		mustEncode(t, w, map[string]any{"total_count": len(g.jobs), "jobs": g.jobs})
	})
	// The latest attempt's jobs, which the delivery timeline reads of a run it stores
	// (handleWorkflowEnvelope), and the reader of CI runs never reads.
	fake.handle(repo+"/actions/runs/{run_id}/jobs", func(w http.ResponseWriter, r *http.Request) {
		g.mu.Lock()
		defer g.mu.Unlock()
		mustEncode(t, w, map[string]any{"total_count": len(g.jobs), "jobs": g.jobs})
	})
	fake.handle(repo+"/actions/runs/{run_id}/artifacts", func(w http.ResponseWriter, r *http.Request) {
		g.mu.Lock()
		defer g.mu.Unlock()
		var named []map[string]any
		for _, artifact := range g.artifacts {
			if artifact["name"] == r.URL.Query().Get("name") {
				named = append(named, artifact)
			}
		}
		mustEncode(t, w, map[string]any{"total_count": len(named), "artifacts": named})
	})
	fake.handle(repo+"/actions/artifacts/{id}/zip", func(w http.ResponseWriter, r *http.Request) {
		g.mu.Lock()
		defer g.mu.Unlock()
		id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
		location, held := g.downloads[id]
		if !held {
			w.WriteHeader(http.StatusNotFound)
			mustEncode(t, w, map[string]any{"message": "Not Found"})
			return
		}
		redirectTo(location)(w, r)
	})
	fake.handle(repo+"/git/trees/{ref}", func(w http.ResponseWriter, r *http.Request) {
		g.mu.Lock()
		defer g.mu.Unlock()
		commit, dir, _ := strings.Cut(r.PathValue("ref"), ":")
		files, held := g.files[commit]
		if dir != specresults.Dir || !held {
			w.WriteHeader(http.StatusNotFound)
			mustEncode(t, w, map[string]any{"message": "Not Found"})
			return
		}
		var entries []map[string]any
		for _, name := range slices.Sorted(maps.Keys(files)) {
			entries = append(entries, map[string]any{"path": name, "mode": "100644", "type": "blob", "sha": "blob-" + commit + "-" + name, "size": len(files[name])})
		}
		mustEncode(t, w, map[string]any{"sha": "tree-" + commit, "truncated": false, "tree": entries})
	})
	fake.handle(repo+"/git/blobs/{sha}", func(w http.ResponseWriter, r *http.Request) {
		g.mu.Lock()
		defer g.mu.Unlock()
		commit, name, _ := strings.Cut(strings.TrimPrefix(r.PathValue("sha"), "blob-"), "-")
		content, held := g.files[commit][name]
		if !held {
			w.WriteHeader(http.StatusNotFound)
			mustEncode(t, w, map[string]any{"message": "Not Found"})
			return
		}
		mustEncode(t, w, map[string]string{"content": base64.StdEncoding.EncodeToString([]byte(content)), "encoding": "base64"})
	})
	fake.handle(repo+"/git/commits/{sha}", func(w http.ResponseWriter, r *http.Request) {
		g.mu.Lock()
		defer g.mu.Unlock()
		sha := r.PathValue("sha")
		tree, held := g.trees[sha]
		if !held {
			w.WriteHeader(http.StatusNotFound)
			mustEncode(t, w, map[string]any{"message": "Not Found"})
			return
		}
		mustEncode(t, w, map[string]any{"sha": sha, "tree": map[string]any{"sha": tree}})
	})
	g.client = newAppClient(t, githubtest.Spec{Record: func(*http.Request) { g.asked.Add(1) }, Handle: fake.mux.ServeHTTP})
	return g
}

// addJob lists a job of the attempt named name, whose id and check run are checkRun, completed
// with conclusion, which ran from started to completed.
func (g *ciResultsGitHub) addJob(name string, checkRun int64, conclusion string, started, completed time.Time) {
	g.jobs = append(g.jobs, map[string]any{
		"id": checkRun, "name": name, "status": "completed", "conclusion": conclusion, "run_attempt": 1, "head_sha": ciResultsHead,
		"started_at": started.Format(time.RFC3339), "completed_at": completed.Format(time.RFC3339),
		"check_run_url": "https://api.github.com/repos/" + deliveryRepo + "/check-runs/" + strconv.FormatInt(checkRun, 10),
	})
}

// upload lists artifact id, spec-report--test-arm64--<leg>, of the run, created at created, a zip of
// the two files tree, naming ciResultsTree, and report.jsonl holding report.
func (g *ciResultsGitHub) upload(t *testing.T, id int64, leg string, created time.Time, report string) {
	t.Helper()
	g.uploadTested(t, id, leg, created, ciResultsTree+"\n", report)
}

// uploadTested is upload, its file tree holding tested.
func (g *ciResultsGitHub) uploadTested(t *testing.T, id int64, leg string, created time.Time, tested, report string) {
	t.Helper()
	g.uploadZip(t, id, specReportArtifact(ciResultsJob, leg), created, zipOf(t, [2]string{specTreeFile, tested}, [2]string{specReportFile, report}))
}

// uploadZip lists artifact id under the exact name, of the run, created at created, the zip
// zipped, with its size and digest, whose download GitHub redirects to a storage that serves it.
func (g *ciResultsGitHub) uploadZip(t *testing.T, id int64, name string, created time.Time, zipped []byte) {
	t.Helper()
	sum := sha256.Sum256(zipped)
	g.artifacts = append(g.artifacts, map[string]any{
		"id": id, "name": name, "size_in_bytes": len(zipped), "digest": "sha256:" + hex.EncodeToString(sum[:]),
		"expired": false, "created_at": created.Format(time.RFC3339),
		"archive_download_url": fmt.Sprintf("https://api.github.com/repos/%s/actions/artifacts/%d/zip", deliveryRepo, id),
		"workflow_run":         map[string]any{"id": ciResultsRunID, "head_sha": ciResultsHead},
	})
	g.downloads[id] = artifactStorage(t, storing(zipped))
}

// artifactOf is the listed artifact id.
func (g *ciResultsGitHub) artifactOf(t *testing.T, id int64) map[string]any {
	t.Helper()
	for _, artifact := range g.artifacts {
		if artifact["id"] == id {
			return artifact
		}
	}
	t.Fatalf("no artifact %d is listed", id)
	return nil
}

// dropArtifact lists no artifact id.
func (g *ciResultsGitHub) dropArtifact(id int64) {
	g.artifacts = slices.DeleteFunc(g.artifacts, func(artifact map[string]any) bool { return artifact["id"] == id })
}

// change runs edit, a change of g's answers, under g's lock, which each answer reads them under.
func (g *ciResultsGitHub) change(edit func(g *ciResultsGitHub)) {
	g.mu.Lock()
	defer g.mu.Unlock()
	edit(g)
}

// ciResultsRig is a read of the run of a ciResultsGitHub into a database of the test's own, which
// holds project CIRS with acme/widgets as its default repository. waits is the fake clock the
// reader's GitHub page reads wait on between their tries (CIResults.clock).
type ciResultsRig struct {
	github *ciResultsGitHub
	pool   *store.Pool
	reader *CIResults
	waits  *clocktest.Fake
}

// newCIResultsRig is a rig whose reader waits between the tries of its GitHub page reads on waits,
// a fake at the run's updated_at that nothing moves unless a row does.
// On clock.Real, which NewCIResults gives a reader, a read GitHub answers 502 or 504, or that times
// out, would hold its row 1 s and then 2 s of the real clock (githubPageRetryWait) before it asks
// again; on the fake, the row that makes such a read moves the fake past each wait once the read
// has armed it (movePastPageRetries), so the retry costs the row no time and the row reads the
// waits it moved past. A read whose every page GitHub answers at its first try arms no wait, so a
// row that makes only such reads leaves the fake where it stands.
func newCIResultsRig(t *testing.T) *ciResultsRig {
	t.Helper()
	pool, ctx := deliveryTestPool(t)
	seedProjectRepository(t, ctx, pool, ciResultsProject, "CI results", deliveryRepo)
	github := newCIResultsGitHub(t)
	reader := NewCIResults(pool, github.client)
	waits := clocktest.New(time.Date(2026, 12, 1, 10, 20, 0, 0, time.UTC))
	reader.clock = waits
	return &ciResultsRig{github: github, pool: pool, reader: reader, waits: waits}
}

// read is the read of attempt 1 of run 7001, failing the test on an error.
func (r *ciResultsRig) read(t *testing.T) CIRunRead {
	t.Helper()
	return r.readAttempt(t, 1)
}

// readAttempt is the read of attempt of run 7001, failing the test on an error.
func (r *ciResultsRig) readAttempt(t *testing.T, attempt int64) CIRunRead {
	t.Helper()
	key := ciResultsKey
	key.Attempt = attempt
	read, err := r.reader.Read(t.Context(), ciResultsProject, key)
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	return read
}

// results is every result of project CIRS at ciResultsHead, as the results read answers them
// (specresults.Results, GET /api/v1/projects/{key}/results's read), newest first.
func (r *ciResultsRig) results(t *testing.T) []model.SpecCheckResult {
	t.Helper()
	results, err := specresults.Results(t.Context(), r.pool, ciResultsProject, ciResultsHead, "")
	if err != nil {
		t.Fatalf("read the results: %v", err)
	}
	return results
}

// recorded is the record of the read of attempt 1 of run 7001, and whether there is one.
func (r *ciResultsRig) recorded(t *testing.T) (specresults.StoredRead, bool) {
	t.Helper()
	return r.recordedAttempt(t, 1)
}

// recordedAttempt is the record of the read of attempt of run 7001, and whether there is one.
func (r *ciResultsRig) recordedAttempt(t *testing.T, attempt int64) (specresults.StoredRead, bool) {
	t.Helper()
	key := ciResultsKey
	key.Attempt = attempt
	stored, found, err := specresults.ReadOf(t.Context(), r.pool, key)
	if err != nil {
		t.Fatalf("ReadOf: %v", err)
	}
	return stored, found
}

// resultsByCheck is results keyed by check.
func resultsByCheck(results []model.SpecCheckResult) map[string]model.SpecCheckPredicate {
	byCheck := map[string]model.SpecCheckPredicate{}
	for _, result := range results {
		byCheck[result.Attestation.Predicate.Check] = result.Attestation.Predicate
	}
	return byCheck
}

// TestACompletedCIRunRecordsEachResultOfItsLegsReports: a completed pull_request run of ci.yaml
// whose legs tested the head's own tree, as a merge of a head that holds its base has,
// gives one result for each check of its job test-arm64 whose test a leg's report holds once: the
// pass of widget-passes from leg 1 and the fail of gadget-holds from leg 2, and none for
// gizmo-passes, whose test no report holds, for lint-passes, whose job test-x86_64 the attempt has
// no leg of, or for TestOther, which leg 1 ran and no check names. Each is at the run's head_sha
// and names the run, the attempt, the job test-arm64, the leg whose report holds its test and that
// leg's check run, the event pull_request at the pull request's head branch, and Dispatch's read of
// the run as its recorder; the record of the read counts them.
func TestACompletedCIRunRecordsEachResultOfItsLegsReports(t *testing.T) {
	t.Parallel()
	rig := newCIResultsRig(t)
	if read := rig.read(t); read.Outcome != specresults.ReadRecorded || read.Results != 2 {
		t.Fatalf("Read = %+v, want recorded with 2 results", read)
	}
	// The count TestFilesThatNameNoJobRecordTheRunAndListNoJob reads as none: files that name a
	// job have the attempt's jobs listed once.
	if asked := rig.github.jobsAsked.Load(); asked != 1 {
		t.Fatalf("the read listed the attempt's jobs %d times, want once", asked)
	}
	results := rig.results(t)
	byCheck := resultsByCheck(results)
	if len(results) != 2 || byCheck["widget-passes"].Verdict != "pass" || byCheck["gadget-holds"].Verdict != "fail" {
		t.Fatalf("results = %+v, want widget-passes pass and gadget-holds fail alone", byCheck)
	}
	for check, leg := range map[string]int{"widget-passes": 0, "gadget-holds": 1} {
		predicate := byCheck[check]
		wantRun := model.SpecCheckRun{
			Repository: deliveryRepo, WorkflowRef: deliveryRepo + "/" + contracts.CIResultsPath + "@refs/heads/topic", Ref: "refs/heads/topic",
			EventName: "pull_request", RunID: strconv.Itoa(ciResultsRunID), Attempt: 1, CheckRunID: strconv.FormatInt(ciResultsLegs[leg].checkRun, 10),
		}
		wantRecorder := model.SpecCheckRecorder{
			Session: specresults.ReadSession, Principal: "workflow-results:" + deliveryRepo + "/" + contracts.CIResultsPath,
			Read: model.SpecCheckRead{Repository: deliveryRepo, RunID: strconv.Itoa(ciResultsRunID), Attempt: 1},
		}
		if predicate.Project != ciResultsProject || predicate.Job != ciResultsJob || predicate.Leg != ciResultsLegs[leg].leg ||
			predicate.Run != wantRun || predicate.Recorder != wantRecorder || predicate.Test.Job != ciResultsJob || !strings.Contains(predicate.Observed, "read the widget") {
			t.Errorf("%s: predicate = %+v, want project %s, job %s, leg %s, run %+v, recorder %+v and the test's output",
				check, predicate, ciResultsProject, ciResultsJob, ciResultsLegs[leg].leg, wantRun, wantRecorder)
		}
	}
	for _, result := range results {
		if subject := result.Attestation.Subject; len(subject) != 1 || subject[0].Digest["gitCommit"] != ciResultsHead || subject[0].Name != "git+https://github.com/"+deliveryRepo {
			t.Errorf("%s: subject = %+v, want %s at %s", result.Attestation.Predicate.Check, subject, deliveryRepo, ciResultsHead)
		}
	}
	stored, found := rig.recorded(t)
	if !found || stored.Outcome != specresults.ReadRecorded || stored.Results != 2 || stored.Project != ciResultsProject ||
		stored.WorkflowPath != contracts.CIResultsPath || stored.Event != "pull_request" || stored.HeadSHA != ciResultsHead {
		t.Fatalf("the record of the read = %+v, %v; want recorded with 2 results, of %s on pull_request at %s", stored, found, contracts.CIResultsPath, ciResultsHead)
	}
}

// TestEachEventsRunNamesItsEventAndItsHeadBranch: a merge group's run, the daily schedule's on main
// and a dispatch's run of ci.yaml give their results as a pull request's does, each naming its
// event and the ref of its head branch, which GitHub names the run's head_branch.
func TestEachEventsRunNamesItsEventAndItsHeadBranch(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ event, branch string }{
		{"merge_group", "gh-readonly-queue/main/pr-42-" + ciResultsOther},
		{"schedule", "main"},
		{"workflow_dispatch", "main"},
	} {
		t.Run(row.event, func(t *testing.T) {
			t.Parallel()
			rig := newCIResultsRig(t)
			rig.github.change(func(g *ciResultsGitHub) {
				g.run["event"], g.run["head_branch"], g.run["pull_requests"] = row.event, row.branch, []any{}
			})
			if read := rig.read(t); read.Outcome != specresults.ReadRecorded || read.Results != 2 {
				t.Fatalf("Read = %+v, want recorded with 2 results", read)
			}
			ref := "refs/heads/" + row.branch
			for _, result := range rig.results(t) {
				run := result.Attestation.Predicate.Run
				if run.EventName != row.event || run.Ref != ref || run.WorkflowRef != deliveryRepo+"/"+contracts.CIResultsPath+"@"+ref {
					t.Errorf("%s: run = %+v, want the event %s at %s", result.Attestation.Predicate.Check, run, row.event, ref)
				}
			}
			if stored, _ := rig.recorded(t); stored.Event != row.event {
				t.Fatalf("the record of the read = %+v, want a read of a %s run", stored, row.event)
			}
		})
	}
}

// TestAReportsCarriageReturnsAreStoredAsLineFeeds: a test whose output ends a line with a lone
// carriage return, as a progress line does, or with a CR LF gives a result whose stored
// observed holds a line feed for each and no carriage return, as the results read decodes the
// stored attestation. The read is recorded, so the report's bytes still matched the artifact's
// digest: only the stored text is changed.
func TestAReportsCarriageReturnsAreStoredAsLineFeeds(t *testing.T) {
	t.Parallel()
	rig := newCIResultsRig(t)
	const test = "TestWidget"
	report := reportLines(t,
		map[string]any{"Action": "start", "Package": ciResultsPackage},
		map[string]any{"Action": "run", "Package": ciResultsPackage, "Test": test},
		map[string]any{"Action": "output", "Package": ciResultsPackage, "Test": test, "OutputType": "frame", "Output": "=== RUN   " + test + "\n"},
		map[string]any{"Action": "output", "Package": ciResultsPackage, "Test": test, "Output": "    widgets_test.go:9: progress\rnext\r\nread the widget\n"},
		map[string]any{"Action": "output", "Package": ciResultsPackage, "Test": test, "OutputType": "frame", "Output": "--- PASS: " + test + " (0.00s)\n"},
		map[string]any{"Action": "pass", "Package": ciResultsPackage, "Test": test, "Elapsed": 0},
		map[string]any{"Action": "output", "Package": ciResultsPackage, "OutputType": "frame", "Output": "ok  \t" + ciResultsPackage + "\t0.01s\n"},
		map[string]any{"Action": "pass", "Package": ciResultsPackage, "Elapsed": 0.01},
	)
	rig.github.change(func(g *ciResultsGitHub) {
		g.dropArtifact(ciResultsLegs[0].artifact)
		g.upload(t, ciResultsLegs[0].artifact, "1", legUploaded, report)
	})
	if read := rig.read(t); read.Outcome != specresults.ReadRecorded || read.Results != 2 {
		t.Fatalf("Read = %+v, want recorded with 2 results", read)
	}
	observed := resultsByCheck(rig.results(t))["widget-passes"].Observed
	if strings.Contains(observed, "\r") || !strings.Contains(observed, "widgets_test.go:9: progress\nnext\nread the widget\n") {
		t.Fatalf("stored observed = %q, want the test's output with a line feed for its lone CR and its CR LF and no carriage return", observed)
	}
}

// TestALegItsIfKeptFromRunningReportsNothing: a leg GitHub names skipped, and the one job a skipped
// matrix job is listed as, its matrix unexpanded in its name, upload no report, so the read takes
// neither as a leg: with leg 2 skipped and its artifact gone, the run is recorded with leg 1's
// result alone, and with every leg so, with none.
func TestALegItsIfKeptFromRunningReportsNothing(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		change  func(*ciResultsGitHub)
		results int
	}{
		{"leg 2 skipped", func(g *ciResultsGitHub) {
			g.jobs[1]["conclusion"] = "skipped"
			g.dropArtifact(ciResultsLegs[1].artifact)
		}, 1},
		{"the whole job skipped", func(g *ciResultsGitHub) {
			g.jobs = nil
			g.addJob(ciResultsJob+" (${{ matrix.leg }})", 503, "skipped", legStarted, legStarted)
			g.artifacts = nil
		}, 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newCIResultsRig(t)
			rig.github.change(row.change)
			if read := rig.read(t); read.Outcome != specresults.ReadRecorded || read.Results != row.results {
				t.Fatalf("Read = %+v, want recorded with %d results", read, row.results)
			}
			if results := rig.results(t); len(results) != row.results {
				t.Fatalf("the read gave %d results, want %d", len(results), row.results)
			}
		})
	}
}

// TestFilesThatNameNoJobRecordTheRunAndListNoJob: spec files at the run's commit that hold no
// program check, or none at all, name no job whose legs' reports the read takes, so the read
// records the run with no result and asks GitHub for none of its jobs or artifacts.
func TestFilesThatNameNoJobRecordTheRunAndListNoJob(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		files map[string]string
	}{
		{"no spec files", nil},
		{"a statement whose one check an agent runs", map[string]string{"widgets.yaml": "---\ntype: requirement\nid: the-widgets-hold\nkind: behavior\ntext:\n  - The widgets hold on each commit.\n" +
			"---\ntype: check\nid: widgets-hold\nserves: the-widgets-hold\nsubject: production\nprocedure: agent\nclaim: The widgets hold on a commit.\n" +
			"procedure_text:\n  - An agent reads the widgets of one commit.\nfailing_example:\n  - A widget that breaks on a commit.\n"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newCIResultsRig(t)
			rig.github.change(func(g *ciResultsGitHub) {
				if row.files == nil {
					delete(g.files, ciResultsHead)
					return
				}
				g.files[ciResultsHead] = row.files
			})
			if read := rig.read(t); read.Outcome != specresults.ReadRecorded || read.Results != 0 {
				t.Fatalf("Read = %+v, want recorded with no result", read)
			}
			if asked := rig.github.jobsAsked.Load(); asked != 0 {
				t.Fatalf("the read listed the attempt's jobs %d times, want none", asked)
			}
		})
	}
}

// TestATestTwoLegsHoldGetsNoResult: a test whose run both legs' reports hold is a test the reports
// give two outcomes of, so its check gets no result, and the check of the test one leg holds still
// gets its own.
func TestATestTwoLegsHoldGetsNoResult(t *testing.T) {
	t.Parallel()
	rig := newCIResultsRig(t)
	rig.github.change(func(g *ciResultsGitHub) {
		g.dropArtifact(ciResultsLegs[1].artifact)
		g.upload(t, ciResultsLegs[1].artifact, "2", legUploaded, goTestReport(t, [2]string{"TestGadget", "fail"}, [2]string{"TestWidget", "pass"}))
	})
	if read := rig.read(t); read.Outcome != specresults.ReadRecorded || read.Results != 1 {
		t.Fatalf("Read = %+v, want recorded with 1 result", read)
	}
	if byCheck := resultsByCheck(rig.results(t)); len(byCheck) != 1 || byCheck["gadget-holds"].Verdict != "fail" {
		t.Fatalf("results = %+v, want gadget-holds fail alone", byCheck)
	}
}

// TestAReRunsLegsEachReadTheirOwnUpload: a re-run of the run's failed jobs, attempt 2, ran leg 2
// again and carried leg 1 over, which GitHub lists in attempt 2 under a new check run with its own
// start and completion. Leg 1's report is its upload of attempt 1, created while it ran, and leg 2's
// the new upload over it, created while the re-run ran it; the read records both under attempt 2,
// with attempt 2's check runs. Where the re-run of leg 2 uploaded nothing, the artifact of its name
// is attempt 1's, created before leg 2 started again, so the read refuses attempt 2
// ARTIFACT_MISSING and records nothing under it.
func TestAReRunsLegsEachReadTheirOwnUpload(t *testing.T) {
	t.Parallel()
	rerun := func(g *ciResultsGitHub) {
		g.run["run_attempt"] = 2
		g.jobs = nil
		g.addJob(ciResultsJob+" (1)", 601, "success", legStarted, legCompleted)
		g.addJob(ciResultsJob+" (2)", 602, "success", rerunStarted, rerunCompleted)
		for _, job := range g.jobs {
			job["run_attempt"] = 2
		}
	}
	t.Run("leg 2 uploaded again", func(t *testing.T) {
		t.Parallel()
		rig := newCIResultsRig(t)
		rig.github.change(func(g *ciResultsGitHub) {
			rerun(g)
			g.dropArtifact(ciResultsLegs[1].artifact)
			g.upload(t, 9102, "2", rerunUploaded, goTestReport(t, [2]string{"TestGadget", "pass"}))
		})
		if read := rig.readAttempt(t, 2); read.Outcome != specresults.ReadRecorded || read.Results != 2 {
			t.Fatalf("Read attempt 2 = %+v, want recorded with 2 results", read)
		}
		byCheck := resultsByCheck(rig.results(t))
		widget, gadget := byCheck["widget-passes"], byCheck["gadget-holds"]
		if len(byCheck) != 2 || widget.Verdict != "pass" || gadget.Verdict != "pass" ||
			widget.Run.CheckRunID != "601" || gadget.Run.CheckRunID != "602" || widget.Run.Attempt != 2 || gadget.Run.Attempt != 2 {
			t.Fatalf("results = %+v, want both passing, of attempt 2's check runs 601 and 602", byCheck)
		}
		if stored, found := rig.recordedAttempt(t, 2); !found || stored.Outcome != specresults.ReadRecorded || stored.Results != 2 {
			t.Fatalf("the record of attempt 2's read = %+v, %v; want recorded with 2 results", stored, found)
		}
	})
	t.Run("leg 2 uploaded nothing", func(t *testing.T) {
		t.Parallel()
		rig := newCIResultsRig(t)
		rig.github.change(rerun)
		read := rig.readAttempt(t, 2)
		const wantWords = `GitHub lists artifact 9002, spec-report--test-arm64--2, of run 7001 as created at 2026-12-01T10:10:00Z, and job "test-arm64 (2)" (check run 602) of attempt 2 as run from 2026-12-01T11:01:00Z to 2026-12-01T11:15:00Z`
		if read.Outcome != specresults.ReadRefused || read.Code != "ARTIFACT_MISSING" || !strings.Contains(read.Words, wantWords) || read.Results != 0 {
			t.Fatalf("Read attempt 2 = %+v, want refused ARTIFACT_MISSING with words holding %q", read, wantWords)
		}
		if results := rig.results(t); len(results) != 0 {
			t.Fatalf("the refused re-run gave %d results, want none", len(results))
		}
	})
}

// TestASecondReadOfARunAndAttemptReadsNothingAndRecordsNothingNew: a second read of a recorded run
// and attempt, and of a refused one, asks GitHub nothing and writes nothing.
func TestASecondReadOfARunAndAttemptReadsNothingAndRecordsNothingNew(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		change  func(*ciResultsGitHub)
		outcome string
		results int
	}{
		{name: "a recorded run", change: func(*ciResultsGitHub) {}, outcome: specresults.ReadRecorded, results: 2},
		{name: "a refused run", change: func(g *ciResultsGitHub) { g.run["path"] = ".github/workflows/nightly.yaml" }, outcome: specresults.ReadRefused},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newCIResultsRig(t)
			rig.github.change(row.change)
			if first := rig.read(t); first.Outcome != row.outcome {
				t.Fatalf("the first read = %+v, want %s", first, row.outcome)
			}
			before, results := rig.github.asked.Load(), len(rig.results(t))
			if second := rig.read(t); second.Outcome != CIRunReadBefore || second.Results != 0 {
				t.Fatalf("the second read = %+v, want read before, with no result", second)
			}
			if asked := rig.github.asked.Load() - before; asked != 0 {
				t.Fatalf("the second read asked GitHub %d times, want none", asked)
			}
			if again := len(rig.results(t)); again != results || results != row.results {
				t.Fatalf("results after the second read = %d, after the first %d; want %d both times", again, results, row.results)
			}
		})
	}
}

// TestEachRunThatFailsAConditionGivesNoResultAndRecordsItsReason: each run that fails one condition
// of the read gives no result, and the read records it refused, with the code of the condition and
// words that name what GitHub's record of the run showed. A run of another workflow than ci.yaml,
// the workflow that ran the checks a second time among them, is refused RUN_NOT_CI; a pull
// request's run whose legs tested GitHub's merge of its head into its base, another tree than the
// head's, is refused TREE_NOT_THE_COMMITS. Where a run fails two conditions, the first in the
// read's order is its refusal: leg 1's before leg 2's, and an artifact created outside its leg's run
// before one of another run.
func TestEachRunThatFailsAConditionGivesNoResultAndRecordsItsReason(t *testing.T) {
	t.Parallel()
	leg2 := ciResultsLegs[1].artifact
	for _, row := range []struct {
		name   string
		change func(*testing.T, *ciResultsGitHub)
		code   string
		words  string
	}{
		{"a run of another repository than the project's default", func(_ *testing.T, g *ciResultsGitHub) {
			g.run["repository"] = map[string]any{"full_name": "acme/gadgets"}
		}, "REPOSITORY_NOT_THE_PROJECTS", `"acme/gadgets"`},
		{"a run of another workflow", func(_ *testing.T, g *ciResultsGitHub) {
			g.run["path"] = ".github/workflows/ci-results-push.yaml"
		}, "RUN_NOT_CI", `GitHub names run 7001 a run of ".github/workflows/ci-results-push.yaml", and Dispatch records the results of a run of .github/workflows/ci.yaml alone`},
		{"a pull request's run from a fork", func(_ *testing.T, g *ciResultsGitHub) {
			g.run["head_repository"] = map[string]any{"full_name": "someone/widgets"}
		}, "RUN_OF_A_FORK", `GitHub names the head repository "someone/widgets" for run 7001 of acme/widgets`},
		{"a run GitHub names no head repository of", func(_ *testing.T, g *ciResultsGitHub) {
			g.run["head_repository"] = nil
		}, "RUN_OF_A_FORK", "GitHub names no head repository for run 7001 of acme/widgets"},
		{"spec files the graph logic refuses", func(_ *testing.T, g *ciResultsGitHub) {
			g.files[ciResultsHead] = map[string]string{"broken.yaml": "---\ntype: check\nid: broken\n"}
		}, "SPEC_FILES_REFUSED", "the spec files of acme/widgets at " + ciResultsHead},
		{"two jobs of one leg's name", func(_ *testing.T, g *ciResultsGitHub) {
			g.addJob(ciResultsJob+" (2)", 503, "success", legStarted, legCompleted)
		}, "CHECK_NOT_THIS_JOBS", `attempt 1 of run 7001 has 2 jobs named "test-arm64 (2)", so the name does not say whose report spec-report--test-arm64--2 is`},
		{"leg 1 of another commit and two jobs of leg 2's name", func(_ *testing.T, g *ciResultsGitHub) {
			g.jobs[0]["head_sha"] = ciResultsOther
			g.addJob(ciResultsJob+" (2)", 503, "success", legStarted, legCompleted)
		}, "CHECK_RUN_NOT_THE_RUNS", `for job "test-arm64 (1)" (check run 501)`},
		{"a leg whose head_sha differs from the run's", func(_ *testing.T, g *ciResultsGitHub) {
			g.jobs[1]["head_sha"] = ciResultsOther
		}, "CHECK_RUN_NOT_THE_RUNS", `GitHub names commit ` + ciResultsOther + ` for job "test-arm64 (2)" (check run 502), and run 7001 tested commit ` + ciResultsHead + `: the check run is no job of this run`},
		{"no artifact of a leg's report", func(_ *testing.T, g *ciResultsGitHub) {
			g.dropArtifact(leg2)
		}, "ARTIFACT_MISSING", `GitHub lists no artifact spec-report--test-arm64--2 of run 7001, the report job "test-arm64 (2)" (check run 502) uploads`},
		{"an artifact created before its leg started", func(t *testing.T, g *ciResultsGitHub) {
			g.artifactOf(t, leg2)["created_at"] = legStarted.Add(-time.Minute).Format(time.RFC3339)
		}, "ARTIFACT_MISSING", "as created at 2026-12-01T10:00:00Z, and job \"test-arm64 (2)\" (check run 502) of attempt 1 as run from 2026-12-01T10:01:00Z to 2026-12-01T10:15:00Z"},
		{"an artifact created after its leg completed", func(t *testing.T, g *ciResultsGitHub) {
			g.artifactOf(t, leg2)["created_at"] = legCompleted.Add(time.Second).Format(time.RFC3339)
		}, "ARTIFACT_MISSING", "as created at 2026-12-01T10:15:01Z"},
		{"an artifact GitHub names no creation time of", func(t *testing.T, g *ciResultsGitHub) {
			delete(g.artifactOf(t, leg2), "created_at")
		}, "ARTIFACT_MISSING", "as created at no time"},
		{"an artifact of another run", func(t *testing.T, g *ciResultsGitHub) {
			g.artifactOf(t, leg2)["workflow_run"] = map[string]any{"id": 6999}
		}, "ARTIFACT_NOT_THE_RUNS", "names it an artifact of run 6999"},
		{"an artifact of another run created before its leg started", func(t *testing.T, g *ciResultsGitHub) {
			g.artifactOf(t, leg2)["workflow_run"] = map[string]any{"id": 6999}
			g.artifactOf(t, leg2)["created_at"] = legStarted.Add(-time.Minute).Format(time.RFC3339)
		}, "ARTIFACT_MISSING", "as created at 2026-12-01T10:00:00Z"},
		{"an expired artifact", func(t *testing.T, g *ciResultsGitHub) {
			g.artifactOf(t, leg2)["expired"] = true
		}, "ARTIFACT_EXPIRED", "as expired"},
		{"an artifact whose bytes do not match its digest", func(t *testing.T, g *ciResultsGitHub) {
			g.downloads[leg2] = artifactStorage(t, storing(zipOf(t, [2]string{specReportFile, goTestReport(t, [2]string{"TestGadget", "pass"})})))
		}, "ARTIFACT_NOT_ITS_DIGEST", "are not its digest"},
		{"an artifact that holds no go test report", func(t *testing.T, g *ciResultsGitHub) {
			g.dropArtifact(leg2)
			g.upload(t, leg2, "2", legUploaded, "not a report\n")
		}, "ARTIFACT_SHAPE_REFUSED", "is no go test -json report"},
		{"an artifact of other files", func(t *testing.T, g *ciResultsGitHub) {
			g.dropArtifact(leg2)
			report := goTestReport(t, [2]string{"TestGadget", "fail"})
			g.uploadZip(t, leg2, specReportArtifact(ciResultsJob, "2"), legUploaded, zipOf(t, [2]string{specTreeFile, ciResultsTree + "\n"}, [2]string{"other.jsonl", report}))
		}, "ARTIFACT_SHAPE_REFUSED", `not only the files ["tree" "report.jsonl"], each once`},
		{"an artifact with no tree", func(t *testing.T, g *ciResultsGitHub) {
			g.dropArtifact(leg2)
			g.uploadZip(t, leg2, specReportArtifact(ciResultsJob, "2"), legUploaded, zipOf(t, [2]string{specReportFile, goTestReport(t, [2]string{"TestGadget", "fail"})}))
		}, "ARTIFACT_SHAPE_REFUSED", `its zip holds 1 entries, not the files ["tree" "report.jsonl"]`},
		{"an artifact whose tree is no tree", func(t *testing.T, g *ciResultsGitHub) {
			g.dropArtifact(leg2)
			g.uploadTested(t, leg2, "2", legUploaded, "HEAD\n", goTestReport(t, [2]string{"TestGadget", "fail"}))
		}, "ARTIFACT_SHAPE_REFUSED", `tree of artifact 9002, spec-report--test-arm64--2, of run 7001, the report of job "test-arm64 (2)", holds "HEAD", which is no tree's 40 hex digits`},
		{"a pull request's run that tested its head's merge into its base", func(t *testing.T, g *ciResultsGitHub) {
			g.dropArtifact(ciResultsLegs[0].artifact)
			g.uploadTested(t, ciResultsLegs[0].artifact, "1", legUploaded, ciResultsMerged+"\n", goTestReport(t, [2]string{"TestWidget", "pass"}))
		}, "TREE_NOT_THE_COMMITS", `job "test-arm64 (1)" (check run 501) tested tree ` + ciResultsMerged + `, and commit ` + ciResultsHead + `, whose results run 7001's are, has tree ` + ciResultsTree},
		{"a leg GitHub names no check run of, whose report holds a check's test", func(_ *testing.T, g *ciResultsGitHub) {
			g.jobs[1]["check_run_url"] = ""
		}, "CHECK_NOT_THIS_JOBS", `GitHub names no check run of job "test-arm64 (2)" of attempt 1 of run 7001`},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newCIResultsRig(t)
			rig.github.change(func(g *ciResultsGitHub) { row.change(t, g) })
			read := rig.read(t)
			if read.Outcome != specresults.ReadRefused || read.Code != row.code || !strings.Contains(read.Words, row.words) || read.Results != 0 {
				t.Fatalf("Read = %+v, want refused %s with words that hold %q", read, row.code, row.words)
			}
			if results := rig.results(t); len(results) != 0 {
				t.Fatalf("the refused run gave %d results, want none", len(results))
			}
			stored, found := rig.recorded(t)
			if !found || stored.Outcome != specresults.ReadRefused || stored.Code != row.code || stored.Words != read.Words || stored.Results != 0 {
				t.Fatalf("the record of the read = %+v, %v; want refused %s with the read's words", stored, found, row.code)
			}
		})
	}
}

// TestATransientErrorWritesNoRowAndLeavesTheRunToTheNextRead: GitHub's 502 to the read of the run,
// and a storage that does not answer the download of a report, are errors that write no row; the
// next read, once GitHub answers, records the run. The read GitHub answers 502 asks it again after
// githubPageRetryWait and then after twice that (githubPageBackoff), each wait on the rig's fake
// clock, which the row moves past once the read has armed it (movePastPageRetries), and gives up
// at its third 502 (githubPageAttempts); the storage's dropped connection is no timeout
// (retryGitHubPage), so that download is asked once and arms no wait.
func TestATransientErrorWritesNoRowAndLeavesTheRunToTheNextRead(t *testing.T) {
	t.Parallel()
	leg1 := ciResultsLegs[0].artifact
	for _, row := range []struct {
		name string
		fail func(*testing.T, *ciResultsGitHub)
		// waits are the waits the failed read arms before each try it asks again, in order.
		waits []time.Duration
		mend  func(*testing.T, *ciResultsGitHub)
	}{
		{"a 502 from the run read", func(_ *testing.T, g *ciResultsGitHub) { g.runStatus = http.StatusBadGateway },
			[]time.Duration{githubPageRetryWait, 2 * githubPageRetryWait},
			func(_ *testing.T, g *ciResultsGitHub) { g.runStatus = 0 }},
		{"a storage that does not answer", func(t *testing.T, g *ciResultsGitHub) {
			g.downloads[leg1] = artifactStorage(t, func(w http.ResponseWriter, _ *http.Request) {
				conn, _, err := http.NewResponseController(w).Hijack()
				if err != nil {
					t.Errorf("hijack the storage's connection: %v", err)
					return
				}
				conn.Close()
			})
		}, nil, func(t *testing.T, g *ciResultsGitHub) {
			g.dropArtifact(leg1)
			g.upload(t, leg1, "1", legUploaded, goTestReport(t, [2]string{"TestWidget", "pass"}))
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newCIResultsRig(t)
			rig.github.change(func(g *ciResultsGitHub) { row.fail(t, g) })
			var (
				read CIRunRead
				err  error
			)
			waits := movePastPageRetries(t, rig.waits, func() {
				read, err = rig.reader.Read(t.Context(), ciResultsProject, ciResultsKey)
			})
			if err == nil {
				t.Fatalf("Read = %+v, nil; want an error", read)
			}
			if !slices.Equal(waits, row.waits) {
				t.Fatalf("the failed read waited %v before asking GitHub again, want %v", waits, row.waits)
			}
			if stored, found := rig.recorded(t); found {
				t.Fatalf("the failed read recorded %+v, want no row", stored)
			}
			if results := rig.results(t); len(results) != 0 {
				t.Fatalf("the failed read gave %d results, want none", len(results))
			}
			rig.github.change(func(g *ciResultsGitHub) { row.mend(t, g) })
			if read := rig.read(t); read.Outcome != specresults.ReadRecorded || read.Results != 2 {
				t.Fatalf("the next read = %+v, want recorded with 2 results", read)
			}
		})
	}
}

// TestARefusalOfAnAttemptAReRunReplacedIsNotRecorded: a re-run that starts during a read replaces
// the earlier attempt's artifacts of the legs it runs again, so the read of attempt 1, which saw
// attempt 1 as the latest, finds leg 2's artifact gone. GitHub now names attempt 2 the latest, so
// the read answers ErrAttemptNotLatest and records no refusal of attempt 1; the control, with no
// re-run, records the refusal.
func TestARefusalOfAnAttemptAReRunReplacedIsNotRecorded(t *testing.T) {
	t.Parallel()
	for _, rerun := range []bool{true, false} {
		t.Run(fmt.Sprintf("re-run %v", rerun), func(t *testing.T) {
			t.Parallel()
			rig := newCIResultsRig(t)
			rig.github.change(func(g *ciResultsGitHub) {
				g.dropArtifact(ciResultsLegs[1].artifact)
				if rerun {
					g.onRunRead = func(g *ciResultsGitHub) { g.run["run_attempt"], g.run["status"] = 2, "in_progress" }
				}
			})
			read, err := rig.reader.Read(t.Context(), ciResultsProject, ciResultsKey)
			stored, found := rig.recorded(t)
			switch {
			case rerun && (!errors.Is(err, ErrAttemptNotLatest) || found):
				t.Fatalf("Read = %+v, %v, with the record %+v, %v; want ErrAttemptNotLatest and no record", read, err, stored, found)
			case !rerun && (err != nil || read.Code != "ARTIFACT_MISSING" || !found):
				t.Fatalf("Read = %+v, %v, with the record %+v, %v; want refused ARTIFACT_MISSING and recorded", read, err, stored, found)
			}
		})
	}
}

// TestARunThatHasNotCompletedIsNotReadYet: a run whose attempt is in progress, and one whose
// attempt GitHub names no such attempt of yet, is pending: nothing past the run is read, and
// nothing is written. An attempt before the run's latest is an error, which writes nothing.
func TestARunThatHasNotCompletedIsNotReadYet(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		change    func(*ciResultsGitHub)
		notLatest bool
	}{
		{name: "an attempt in progress", change: func(g *ciResultsGitHub) { g.run["status"] = "in_progress" }},
		{name: "an attempt GitHub names none of yet", change: func(g *ciResultsGitHub) { g.run["run_attempt"] = 0 }},
		{name: "an attempt before the latest", change: func(g *ciResultsGitHub) { g.run["run_attempt"] = 2 }, notLatest: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newCIResultsRig(t)
			rig.github.change(row.change)
			read, err := rig.reader.Read(t.Context(), ciResultsProject, ciResultsKey)
			switch {
			case row.notLatest && !errors.Is(err, ErrAttemptNotLatest):
				t.Fatalf("Read = %+v, %v; want ErrAttemptNotLatest", read, err)
			case !row.notLatest && (err != nil || read.Outcome != CIRunPending):
				t.Fatalf("Read = %+v, %v; want pending", read, err)
			}
			if stored, found := rig.recorded(t); found {
				t.Fatalf("the read recorded %+v, want no row", stored)
			}
		})
	}
}

// TestARunOfARepositoryTwoProjectsDefaultToIsRefusedNamingBoth: the schema lets two projects
// default to one repository (projects.default_repo has no unique index), and the record of a read
// is one for each run and attempt, whatever its project. So the read records no result for either
// project: it refuses the run, read for either of them, with words naming both, and a read for the
// other project afterwards finds that record and records nothing new.
func TestARunOfARepositoryTwoProjectsDefaultToIsRefusedNamingBoth(t *testing.T) {
	t.Parallel()
	for _, project := range []string{ciResultsProject, "CIRT"} {
		t.Run("read for "+project, func(t *testing.T) {
			t.Parallel()
			rig := newCIResultsRig(t)
			seedProjectRepository(t, t.Context(), rig.pool, "CIRT", "CI results too", deliveryRepo)
			read, err := rig.reader.Read(t.Context(), project, ciResultsKey)
			if err != nil || read.Outcome != specresults.ReadRefused || read.Code != "REPOSITORY_NOT_THE_PROJECTS" ||
				!strings.Contains(read.Words, "is the default repository of the projects CIRS, CIRT") {
				t.Fatalf("Read = %+v, %v; want refused REPOSITORY_NOT_THE_PROJECTS naming CIRS and CIRT", read, err)
			}
			other := map[string]string{ciResultsProject: "CIRT", "CIRT": ciResultsProject}[project]
			if again, err := rig.reader.Read(t.Context(), other, ciResultsKey); err != nil || again.Outcome != CIRunReadBefore {
				t.Fatalf("the read for %s = %+v, %v; want read before", other, again, err)
			}
			for _, each := range []string{ciResultsProject, "CIRT"} {
				if results, err := specresults.Results(t.Context(), rig.pool, each, ciResultsHead, ""); err != nil || len(results) != 0 {
					t.Fatalf("%s's results = %d, %v; want none", each, len(results), err)
				}
			}
		})
	}
}
