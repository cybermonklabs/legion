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
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/specgraph"
	"github.com/sjawhar/envoy/internal/dispatch/specresults"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/lonecr"
)

// The run these tests read: attempt 1 of run 7001 of acme/widgets, project CIRS's default
// repository, at ciResultsHead, whose push run called ci-results.yaml of main at ciResultsMain, and
// its job go-checks, whose check run is 501 and whose report is artifact 9001.
const (
	ciResultsProject  = "CIRS"
	ciResultsRunID    = 7001
	ciResultsHead     = "1111111111111111111111111111111111111111"
	ciResultsMain     = "2222222222222222222222222222222222222222"
	ciResultsCheckRun = 501
	ciResultsArtifact = 9001
	ciResultsPackage  = "example.com/widgets"
)

// ciResultsKey is the run and attempt each test reads.
var ciResultsKey = specresults.RunKey{Repository: deliveryRepo, RunID: ciResultsRunID, Attempt: 1}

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

// The job formal-models that a test adds to the run (ciResultsGitHub.modelsJob): its check run is
// 503 and its report artifact 9003. ciResultsComparison is the package of the go test of the Go
// comparison of the model fixture, which the models command copies into its report.
const (
	ciResultsModelsCheckRun = 503
	ciResultsModelsArtifact = 9003
	ciResultsComparison     = "github.com/sjawhar/envoy/modelreplay/fixturelock"
)

// ciResultsModelsCheck is one program check of the spec files, of the property of the model
// fixture and the job formal-models, that thing holds.
func ciResultsModelsCheck(id, property, thing string) string {
	return fmt.Sprintf(`---
type: check
id: %s
serves: the-widgets-hold
subject: code
procedure: program
test:
  runner: models
  selector: fixture %s
  job: formal-models
claim: The fixture model holds that %s.
procedure_text:
  - The program checks the fixture model one time.
failing_example:
  - A fixture model in which it is false that %s.
`, id, property, thing, thing)
}

// ciResultsSpecFiles is .dispatch/spec at ciResultsHead: one statement and four program checks,
// three of the job go-checks (widget-passes, gadget-holds and gizmo-passes, whose test the report
// does not hold) and one of the job lint-checks, which ci-results.yaml at ciResultsMain does not
// hold.
var ciResultsSpecFiles = map[string]string{"widgets.yaml": `---
type: requirement
id: the-widgets-hold
kind: behavior
text:
  - The widgets hold on each commit.
` + ciResultsCheck("widget-passes", "TestWidget", "go-checks", "widget") +
	ciResultsCheck("gadget-holds", "TestGadget", "go-checks", "gadget") +
	ciResultsCheck("gizmo-passes", "TestGizmo", "go-checks", "gizmo") +
	ciResultsCheck("lint-passes", "TestLint", "lint-checks", "lint")}

// ciResultsWorkflow is ci-results.yaml at ciResultsMain and at ciResultsHead: its one job,
// go-checks, with no name and no matrix.
const ciResultsWorkflow = `name: CI results
on:
  workflow_call:
  schedule:
    - cron: '23 3 * * *'
jobs:
  go-checks:
    runs-on: ubuntu-24.04
    steps:
      - run: go test ./...
`

// ciResultsCaller is ci-results-push.yaml at ciResultsHead, with job as the body of ci-results.
func ciResultsCaller(job string) string {
	return `name: CI results push
on:
  push:
    branches-ignore: [main]
permissions:
  contents: read
jobs:
  ci-results:
` + job
}

// ciResultsCall is the body of the caller's one job that rule 19 (p) holds, word for word.
const ciResultsCall = `    permissions:
      contents: read
    uses: acme/widgets/.github/workflows/ci-results.yaml@main
`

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

// modelsPackage is the package models:<model> of a report of the models command, as its Run.Write
// writes one (tools/models/internal/report): the run of each of properties, a name and the verdict
// line the command writes for it, which passes, with the frames the command writes, then the
// package's line, which no frame marks where the model passes, and its end.
func modelsPackage(t *testing.T, model string, properties ...[2]string) string {
	t.Helper()
	pkg := specgraph.ModelsPackagePrefix + model
	events := []map[string]any{{"Action": "start", "Package": pkg}}
	for _, property := range properties {
		name, verdict := property[0], property[1]
		events = append(events,
			map[string]any{"Action": "run", "Package": pkg, "Test": name},
			map[string]any{"Action": "output", "Package": pkg, "Test": name, "OutputType": "frame", "Output": "=== RUN   " + name + "\n"},
			map[string]any{"Action": "output", "Package": pkg, "Test": name, "Output": verdict + "\n"},
			map[string]any{"Action": "output", "Package": pkg, "Test": name, "OutputType": "frame", "Output": "--- PASS: " + name + " (15.30s)\n"},
			map[string]any{"Action": "pass", "Package": pkg, "Test": name, "Elapsed": 15.3},
		)
	}
	events = append(events,
		map[string]any{"Action": "output", "Package": pkg, "Output": "ok  \t" + pkg + "\t31.900s\n"},
		map[string]any{"Action": "pass", "Package": pkg, "Elapsed": 31.9},
	)
	return reportLines(t, events...)
}

// fixtureComparison is the go test -json events of the Go comparison of the model fixture as go
// test writes them, which the models command copies after its own packages under their own
// package and test names: the pass of TestTheLockAgreesWithTheFixtureModel of ciResultsComparison
// and of its subtest, and the package's end.
func fixtureComparison(t *testing.T) string {
	t.Helper()
	const test, subtest = "TestTheLockAgreesWithTheFixtureModel", "TestTheLockAgreesWithTheFixtureModel/trace_0.itf.json"
	pkg := ciResultsComparison
	return reportLines(t,
		map[string]any{"Action": "start", "Package": pkg},
		map[string]any{"Action": "run", "Package": pkg, "Test": test},
		map[string]any{"Action": "output", "Package": pkg, "Test": test, "OutputType": "frame", "Output": "=== RUN   " + test + "\n"},
		map[string]any{"Action": "output", "Package": pkg, "Test": test, "Output": "    lock_test.go:21: Quint replay seed=0x51a7, traces=4, samples=100, steps=12\n"},
		map[string]any{"Action": "run", "Package": pkg, "Test": subtest},
		map[string]any{"Action": "output", "Package": pkg, "Test": subtest, "OutputType": "frame", "Output": "=== RUN   " + subtest + "\n"},
		map[string]any{"Action": "output", "Package": pkg, "Test": subtest, "OutputType": "frame", "Output": "    --- PASS: " + subtest + " (0.00s)\n"},
		map[string]any{"Action": "pass", "Package": pkg, "Test": subtest, "Elapsed": 0},
		map[string]any{"Action": "output", "Package": pkg, "Test": test, "OutputType": "frame", "Output": "--- PASS: " + test + " (2.10s)\n"},
		map[string]any{"Action": "pass", "Package": pkg, "Test": test, "Elapsed": 2.1},
		map[string]any{"Action": "output", "Package": pkg, "OutputType": "frame", "Output": "ok  \t" + pkg + "\t2.200s\n"},
		map[string]any{"Action": "pass", "Package": pkg, "Elapsed": 2.2},
	)
}

// fixtureLockAgrees is the property lockAgrees of the model fixture, whose Go comparison
// fixtureComparison is, and the verdict line the models command writes for its pass.
var fixtureLockAgrees = [2]string{"lockAgrees",
	"PASS fixture lockAgrees go-tests: Go tests passed: TestTheLockAgreesWithTheFixtureModel [backend=Go 1.27.3; bounds=run=^TestTheLockAgreesWithTheFixtureModel$; seed=none; completed=yes; time=15.3s]"}

// fixtureGoTestsReport is the report of the models command's go-tests stage of the model fixture:
// the package models:fixture with the pass of its property lockAgrees, and then the go test of
// that property's Go comparison (fixtureComparison). It holds no run of the property mutex, which
// the stage does not check.
func fixtureGoTestsReport(t *testing.T) string {
	t.Helper()
	return modelsPackage(t, "fixture", fixtureLockAgrees) + fixtureComparison(t)
}

// The mutex protects answers that a test changes between reads.
type ciResultsGitHub struct {
	mu          sync.Mutex
	run         map[string]any
	runStatus   int
	jobs        []map[string]any
	files       map[string]map[string]string
	workflows   map[string]map[string]string
	artifacts   []map[string]any
	downloads   map[int64]string
	missingBody string
	asked       atomic.Int64
	client      *githubapp.Client
}

// newCIResultsGitHub is the GitHub of a completed push run of ci-results-push.yaml at
// ciResultsHead whose caller has rule 19 (p)'s shape and whose referenced workflows name
// ci-results.yaml at refs/heads/main, at ciResultsMain: its one job ci-results / go-checks, whose
// report passes TestWidget and fails TestGadget.
func newCIResultsGitHub(t *testing.T) *ciResultsGitHub {
	t.Helper()
	g := &ciResultsGitHub{
		run: map[string]any{
			"id": ciResultsRunID, "run_attempt": 1, "path": contracts.CIResultsPushPath, "event": "push",
			"status": "completed", "conclusion": "failure", "head_branch": "topic", "head_sha": ciResultsHead,
			"created_at": "2026-12-01T10:00:00Z", "updated_at": "2026-12-01T10:20:00Z",
			"repository": map[string]any{"full_name": deliveryRepo},
			"referenced_workflows": []map[string]any{
				{"path": deliveryRepo + "/" + contracts.CIResultsPath + "@main", "ref": "refs/heads/main", "sha": ciResultsMain},
			},
		},
		files: map[string]map[string]string{ciResultsHead: ciResultsSpecFiles},
		workflows: map[string]map[string]string{
			ciResultsMain: {contracts.CIResultsPath: ciResultsWorkflow},
			ciResultsHead: {contracts.CIResultsPath: ciResultsWorkflow, contracts.CIResultsPushPath: ciResultsCaller(ciResultsCall)},
		},
		downloads: map[int64]string{},
	}
	g.addJob("ci-results / go-checks", ciResultsCheckRun, "success")
	g.upload(t, ciResultsArtifact, "go-checks", goTestReport(t, [2]string{"TestWidget", "pass"}, [2]string{"TestGadget", "fail"}))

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
	})
	fake.handle(repo+"/actions/runs/{run_id}/attempts/{attempt}/jobs", func(w http.ResponseWriter, r *http.Request) {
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
			if g.missingBody != "" {
				_, _ = w.Write([]byte(g.missingBody))
				return
			}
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
	fake.handle(repo+"/contents/{path...}", func(w http.ResponseWriter, r *http.Request) {
		g.mu.Lock()
		defer g.mu.Unlock()
		content, held := g.workflows[r.URL.Query().Get("ref")][r.PathValue("path")]
		if !held {
			w.WriteHeader(http.StatusNotFound)
			mustEncode(t, w, map[string]any{"message": "Not Found"})
			return
		}
		mustEncode(t, w, map[string]any{"type": "file", "path": r.PathValue("path"), "size": len(content), "encoding": "base64", "content": base64.StdEncoding.EncodeToString([]byte(content))})
	})
	g.client = newAppClient(t, githubtest.Spec{Record: func(*http.Request) { g.asked.Add(1) }, Handle: fake.mux.ServeHTTP})
	return g
}

// addJob lists a job of the attempt named name, whose id and check run are checkRun, completed
// with conclusion.
func (g *ciResultsGitHub) addJob(name string, checkRun int64, conclusion string) {
	g.jobs = append(g.jobs, map[string]any{
		"id": checkRun, "name": name, "status": "completed", "conclusion": conclusion, "run_attempt": 1, "head_sha": ciResultsHead,
		"check_run_url": "https://api.github.com/repos/" + deliveryRepo + "/check-runs/" + strconv.FormatInt(checkRun, 10),
	})
}

// upload lists artifact id, spec-report--<job>--<attempt>, of the run, a zip of the one file
// report.jsonl holding report, with its size and digest, whose download GitHub redirects to a
// storage that serves the zip.
func (g *ciResultsGitHub) upload(t *testing.T, id int64, job, report string) {
	t.Helper()
	g.uploadForAttempt(t, id, job, 1, report)
}

// uploadForAttempt lists artifact id, spec-report--<job>--<attempt>, of the run.
func (g *ciResultsGitHub) uploadForAttempt(t *testing.T, id int64, job string, attempt int64, report string) {
	t.Helper()
	g.uploadNamed(t, id, fmt.Sprintf("spec-report--%s--%d", job, attempt), report)
}

// uploadNamed lists artifact id under the exact name, of the run, a zip of the one file
// report.jsonl holding report, with its size and digest, whose download GitHub redirects to a
// storage that serves the zip.
func (g *ciResultsGitHub) uploadNamed(t *testing.T, id int64, name, report string) {
	t.Helper()
	zipped := zipOf(t, [2]string{specReportFile, report})
	sum := sha256.Sum256(zipped)
	g.artifacts = append(g.artifacts, map[string]any{
		"id": id, "name": name, "size_in_bytes": len(zipped), "digest": "sha256:" + hex.EncodeToString(sum[:]),
		"expired": false, "archive_download_url": fmt.Sprintf("https://api.github.com/repos/%s/actions/artifacts/%d/zip", deliveryRepo, id),
		"workflow_run": map[string]any{"id": ciResultsRunID, "head_sha": ciResultsHead},
	})
	g.downloads[id] = artifactStorage(t, storing(zipped))
}

// scheduled makes the run a scheduled run of ci-results.yaml at main, which calls no workflow, and
// its job's check run go-checks, as GitHub names a job of the run's own file.
func (g *ciResultsGitHub) scheduled() {
	g.run["path"], g.run["event"], g.run["head_branch"], g.run["referenced_workflows"] = contracts.CIResultsPath, "schedule", "main", []any{}
	g.jobs[0]["name"] = "go-checks"
}

// modelsJob adds the job formal-models to the run: the checks the-lock-agrees and
// the-lock-excludes of the spec files at ciResultsHead, whose test parts name the properties
// lockAgrees and mutex of the model fixture and the job formal-models; the job formal-models of
// ci-results.yaml at ciResultsMain; its job ci-results / formal-models of the attempt, whose check
// run is ciResultsModelsCheckRun; and its report, artifact ciResultsModelsArtifact, which holds
// report.
func (g *ciResultsGitHub) modelsJob(t *testing.T, report string) {
	t.Helper()
	files := maps.Clone(g.files[ciResultsHead])
	files["widgets.yaml"] += ciResultsModelsCheck("the-lock-agrees", "lockAgrees", "the lock agrees with its code") +
		ciResultsModelsCheck("the-lock-excludes", "mutex", "one client at most holds the lock")
	g.files[ciResultsHead] = files
	g.workflows[ciResultsMain][contracts.CIResultsPath] += "  formal-models:\n    runs-on: ubuntu-24.04\n    steps:\n      - run: models run --depth ci --enforce-limit --report report.jsonl -- fixture\n"
	g.addJob("ci-results / formal-models", ciResultsModelsCheckRun, "success")
	g.upload(t, ciResultsModelsArtifact, "formal-models", report)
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

// TestACompletedPushRunRecordsEachResultOfItsReport: a completed push run of ci-results-push.yaml
// whose caller has rule 19 (p)'s exact shape and whose referenced workflows name ci-results.yaml at
// refs/heads/main gives one result for each check of its report that gets one: the pass of
// widget-passes and the fail of gadget-holds, and none for gizmo-passes, whose test the report does
// not hold, or for lint-passes, whose job the attempt has none of. Each is at the run's head_sha
// and names the run, the attempt, the job go-checks of the check run ci-results / go-checks, the
// commit of ci-results.yaml that ran, and Dispatch's read of the run as its recorder; the record
// of the read counts them.
func TestACompletedPushRunRecordsEachResultOfItsReport(t *testing.T) {
	t.Parallel()
	rig := newCIResultsRig(t)
	if read := rig.read(t); read.Outcome != specresults.ReadRecorded || read.Results != 2 {
		t.Fatalf("Read = %+v, want recorded with 2 results", read)
	}
	results := rig.results(t)
	byCheck := resultsByCheck(results)
	if len(results) != 2 || byCheck["widget-passes"].Verdict != "pass" || byCheck["gadget-holds"].Verdict != "fail" {
		t.Fatalf("results = %+v, want widget-passes pass and gadget-holds fail alone", byCheck)
	}
	for _, result := range results {
		predicate := result.Attestation.Predicate
		wantRun := model.SpecCheckRun{
			Repository: deliveryRepo, WorkflowRef: deliveryRepo + "/" + contracts.CIResultsPath + "@refs/heads/main", Ref: "refs/heads/topic",
			EventName: "push", RunID: strconv.Itoa(ciResultsRunID), Attempt: 1, CheckRunID: strconv.Itoa(ciResultsCheckRun),
		}
		wantRecorder := model.SpecCheckRecorder{
			Session: specresults.ReadSession, Principal: "workflow-results:" + deliveryRepo + "/" + contracts.CIResultsPath,
			Read: model.SpecCheckRead{Repository: deliveryRepo, RunID: strconv.Itoa(ciResultsRunID), Attempt: 1},
		}
		subject := result.Attestation.Subject
		if len(subject) != 1 || subject[0].Digest["gitCommit"] != ciResultsHead || subject[0].Name != "git+https://github.com/"+deliveryRepo {
			t.Errorf("%s: subject = %+v, want %s at %s", predicate.Check, subject, deliveryRepo, ciResultsHead)
		}
		if predicate.Project != ciResultsProject || predicate.Job != "go-checks" || predicate.Leg != "" || predicate.Run != wantRun || predicate.Recorder != wantRecorder ||
			predicate.Test.Job != "go-checks" || !strings.Contains(predicate.Observed, "read the widget") {
			t.Errorf("%s: predicate = %+v, want project %s, job go-checks, no leg, run %+v, recorder %+v and the test's output",
				predicate.Check, predicate, ciResultsProject, wantRun, wantRecorder)
		}
	}
	stored, found := rig.recorded(t)
	if !found || stored.Outcome != specresults.ReadRecorded || stored.Results != 2 || stored.Project != ciResultsProject ||
		stored.WorkflowPath != contracts.CIResultsPushPath || stored.Event != "push" || stored.HeadSHA != ciResultsHead {
		t.Fatalf("the record of the read = %+v, %v; want recorded with 2 results, of %s on push at %s", stored, found, contracts.CIResultsPushPath, ciResultsHead)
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
		g.artifacts = nil
		g.upload(t, ciResultsArtifact, "go-checks", report)
	})
	if read := rig.read(t); read.Outcome != specresults.ReadRecorded || read.Results != 1 {
		t.Fatalf("Read = %+v, want recorded with 1 result", read)
	}
	results := rig.results(t)
	if len(results) != 1 {
		t.Fatalf("the read stored %d results, want the one of widget-passes", len(results))
	}
	observed := results[0].Attestation.Predicate.Observed
	if strings.Contains(observed, "\r") || !strings.Contains(observed, "widgets_test.go:9: progress\nnext\nread the widget\n") {
		t.Fatalf("stored observed = %q, want the test's output with a line feed for its lone CR and its CR LF and no carriage return", observed)
	}
}

// TestAScheduledRunOnMainGivesDefaultBranchResults: a scheduled run of ci-results.yaml at main,
// whose jobs are read at its own head_sha and whose job's check run is named go-checks, gives its
// results, which the results read answers with the predicate a scheduled run's results token
// names: the event schedule at refs/heads/main, the repository's default branch, and the file at
// the run's own commit as the jobs that ran.
func TestAScheduledRunOnMainGivesDefaultBranchResults(t *testing.T) {
	t.Parallel()
	rig := newCIResultsRig(t)
	rig.github.change((*ciResultsGitHub).scheduled)
	if read := rig.read(t); read.Outcome != specresults.ReadRecorded || read.Results != 2 {
		t.Fatalf("Read = %+v, want recorded with 2 results", read)
	}
	results := rig.results(t)
	if len(results) != 2 {
		t.Fatalf("the results read answers %d results, want 2", len(results))
	}
	for _, result := range results {
		run := result.Attestation.Predicate.Run
		if run.EventName != "schedule" || run.Ref != "refs/heads/main" || run.WorkflowRef != deliveryRepo+"/"+contracts.CIResultsPath+"@refs/heads/main" ||
			result.Attestation.Predicate.Job != "go-checks" {
			t.Errorf("%s: run = %+v, job %q; want the event schedule at refs/heads/main and the job go-checks",
				result.Attestation.Predicate.Check, run, result.Attestation.Predicate.Job)
		}
	}
	if stored, _ := rig.recorded(t); stored.WorkflowPath != contracts.CIResultsPath || stored.Event != "schedule" {
		t.Fatalf("the record of the read = %+v, want a read of %s on schedule", stored, contracts.CIResultsPath)
	}
}

// TestAJobItsIfKeptFromRunningReportsNothing: a scheduled run runs go-checks at no depth, so GitHub
// names the job skipped; the run is recorded with no result, though it has no artifact, since a
// job that did not run reports nothing.
func TestAJobItsIfKeptFromRunningReportsNothing(t *testing.T) {
	t.Parallel()
	rig := newCIResultsRig(t)
	rig.github.change(func(g *ciResultsGitHub) {
		g.scheduled()
		g.jobs[0]["conclusion"] = "skipped"
		g.artifacts = nil
	})
	if read := rig.read(t); read.Outcome != specresults.ReadRecorded || read.Results != 0 {
		t.Fatalf("Read = %+v, want recorded with no result", read)
	}
	if results := rig.results(t); len(results) != 0 {
		t.Fatalf("the skipped job gave %d results, want none", len(results))
	}
}

// TestAModelsJobsReportGivesAResultForEachPropertyItsChecksName: the job formal-models, whose
// checks are all models checks, reports what the models command writes for the model fixture: the
// package models:fixture with its properties, then the go test of the model's Go comparison under
// its own package and test names. The read is recorded with the pass of the-lock-agrees beside the
// two results of go-checks, and gives no result to the-lock-excludes, whose property mutex the
// report does not hold, none to the Go comparison, which no check reads, and none to a property of
// the model that no check names, bothEntered, which the read takes too.
func TestAModelsJobsReportGivesAResultForEachPropertyItsChecksName(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		report func(*testing.T) string
	}{
		{"the go-tests stage of the model", fixtureGoTestsReport},
		{"a property no check names beside it", func(t *testing.T) string {
			bothEntered := [2]string{"bothEntered", "PASS fixture bothEntered simulate: a witness was found [backend=rust; bounds=steps=12; seed=0x51a7; completed=yes; time=3.1s]"}
			return modelsPackage(t, "fixture", bothEntered, fixtureLockAgrees) + fixtureComparison(t)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newCIResultsRig(t)
			rig.github.change(func(g *ciResultsGitHub) { g.modelsJob(t, row.report(t)) })
			if read := rig.read(t); read.Outcome != specresults.ReadRecorded || read.Results != 3 {
				t.Fatalf("Read = %+v, want recorded with 3 results", read)
			}
			results := rig.results(t)
			byCheck := resultsByCheck(results)
			agrees := byCheck["the-lock-agrees"]
			_, excludes := byCheck["the-lock-excludes"]
			if len(results) != 3 || agrees.Verdict != "pass" || excludes ||
				byCheck["widget-passes"].Verdict != "pass" || byCheck["gadget-holds"].Verdict != "fail" {
				t.Fatalf("results = %+v, want the-lock-agrees pass beside widget-passes pass and gadget-holds fail alone", byCheck)
			}
			wantTest := model.SpecCheckTest{Runner: "models", Selector: "fixture lockAgrees", Job: "formal-models"}
			if agrees.Job != "formal-models" || agrees.Test != wantTest || agrees.Run.CheckRunID != strconv.Itoa(ciResultsModelsCheckRun) ||
				!strings.Contains(agrees.Observed, "Go tests passed") {
				t.Fatalf("the-lock-agrees: predicate = %+v, want the job formal-models, the test %+v, the check run %d and the property's output",
					agrees, wantTest, ciResultsModelsCheckRun)
			}
			if stored, found := rig.recorded(t); !found || stored.Outcome != specresults.ReadRecorded || stored.Results != 3 {
				t.Fatalf("the record of the read = %+v, %v; want recorded with 3 results", stored, found)
			}
		})
	}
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
		{name: "a refused run", change: func(g *ciResultsGitHub) { g.run["path"] = ".github/workflows/ci.yaml" }, outcome: specresults.ReadRefused},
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
// words that name what GitHub's record of the run showed.
func TestEachRunThatFailsAConditionGivesNoResultAndRecordsItsReason(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		change func(*testing.T, *ciResultsGitHub)
		code   string
		words  string
	}{
		{"a run of another repository than the project's default", func(_ *testing.T, g *ciResultsGitHub) {
			g.run["repository"] = map[string]any{"full_name": "acme/gadgets"}
		}, "REPOSITORY_NOT_THE_PROJECTS", `"acme/gadgets"`},
		{"a run of another workflow path", func(_ *testing.T, g *ciResultsGitHub) {
			g.run["path"] = ".github/workflows/ci.yaml"
		}, "RUN_NOT_THE_PAIRS", `".github/workflows/ci.yaml" on the event "push"`},
		{"a push run of ci-results.yaml itself", func(_ *testing.T, g *ciResultsGitHub) {
			g.run["path"] = contracts.CIResultsPath
		}, "RUN_NOT_THE_PAIRS", `".github/workflows/ci-results.yaml" on the event "push" at the branch "topic"`},
		{"a scheduled run on another branch", func(_ *testing.T, g *ciResultsGitHub) {
			g.scheduled()
			g.run["head_branch"] = "topic"
		}, "RUN_NOT_THE_PAIRS", `".github/workflows/ci-results.yaml" on the event "schedule" at the branch "topic"`},
		{"a scheduled run of another workflow file", func(_ *testing.T, g *ciResultsGitHub) {
			g.scheduled()
			g.run["path"] = ".github/workflows/nightly.yaml"
		}, "RUN_NOT_THE_PAIRS", `".github/workflows/nightly.yaml" on the event "schedule" at the branch "main"`},
		{"referenced workflows at another ref", func(_ *testing.T, g *ciResultsGitHub) {
			g.run["referenced_workflows"] = []map[string]any{
				{"path": deliveryRepo + "/" + contracts.CIResultsPath + "@topic", "ref": "refs/heads/topic", "sha": ciResultsMain},
			}
		}, "CALL_NOT_MAINS", `"acme/widgets/.github/workflows/ci-results.yaml@topic" at the ref "refs/heads/topic"`},
		{"a caller with a second job", func(_ *testing.T, g *ciResultsGitHub) {
			g.workflows[ciResultsHead][contracts.CIResultsPushPath] = ciResultsCaller(ciResultsCall + "  lint:\n    runs-on: ubuntu-24.04\n    steps:\n      - run: make lint\n")
		}, "CALLER_SHAPE_REFUSED", `holds 2 jobs ("ci-results", "lint")`},
		{"a caller with another uses:", func(_ *testing.T, g *ciResultsGitHub) {
			g.workflows[ciResultsHead][contracts.CIResultsPushPath] = ciResultsCaller(strings.Replace(ciResultsCall, "@main", "@topic", 1))
		}, "CALLER_SHAPE_REFUSED", `whose uses is "acme/widgets/.github/workflows/ci-results.yaml@topic"`},
		{"a caller that grants another permission", func(_ *testing.T, g *ciResultsGitHub) {
			g.workflows[ciResultsHead][contracts.CIResultsPushPath] = ciResultsCaller(strings.Replace(ciResultsCall, "contents: read", "contents: write", 1))
		}, "CALLER_SHAPE_REFUSED", "whose permissions are not exactly {contents: read}"},
		{"a caller with depth: fast", func(_ *testing.T, g *ciResultsGitHub) {
			g.workflows[ciResultsHead][contracts.CIResultsPushPath] = ciResultsCaller(ciResultsCall + "    with:\n      depth: fast\n")
		}, "CALLER_SHAPE_REFUSED", `whose with.depth is "fast". Dispatch requires one job with permissions: {contents: read}, uses: acme/widgets/.github/workflows/ci-results.yaml@main and optionally with: {depth: ci | deep}`},
		{"spec files the graph logic refuses", func(_ *testing.T, g *ciResultsGitHub) {
			g.files[ciResultsHead] = map[string]string{"broken.yaml": "---\ntype: check\nid: broken\n"}
		}, "SPEC_FILES_REFUSED", "the spec files of acme/widgets at " + ciResultsHead},
		{"a reporting job whose head_sha differs from the run's", func(_ *testing.T, g *ciResultsGitHub) {
			g.jobs[0]["head_sha"] = ciResultsMain
		}, "CHECK_RUN_NOT_THE_RUNS", `GitHub names commit ` + ciResultsMain + ` for job "ci-results / go-checks" (check run 501), and run 7001 tested commit ` + ciResultsHead + `: the check run is no job of this run`},
		{"no artifact of the job's report", func(_ *testing.T, g *ciResultsGitHub) {
			g.artifacts = nil
		}, "ARTIFACT_MISSING", "GitHub lists no artifact spec-report--go-checks--1 of attempt 1 of run 7001"},
		{"an artifact without the attempt in its name", func(t *testing.T, g *ciResultsGitHub) {
			g.artifacts = nil
			g.uploadNamed(t, ciResultsArtifact, "spec-report--go-checks", goTestReport(t, [2]string{"TestWidget", "pass"}))
		}, "ARTIFACT_MISSING", "GitHub lists no artifact spec-report--go-checks--1 of attempt 1 of run 7001"},
		{"an artifact of another run", func(_ *testing.T, g *ciResultsGitHub) {
			g.artifacts[0]["workflow_run"] = map[string]any{"id": 6999}
		}, "ARTIFACT_NOT_THE_RUNS", "names it an artifact of run 6999"},
		{"an expired artifact", func(_ *testing.T, g *ciResultsGitHub) {
			g.artifacts[0]["expired"] = true
		}, "ARTIFACT_EXPIRED", "as expired"},
		{"an artifact whose bytes do not match its digest", func(t *testing.T, g *ciResultsGitHub) {
			g.downloads[ciResultsArtifact] = artifactStorage(t, storing(zipOf(t, [2]string{specReportFile, goTestReport(t, [2]string{"TestWidget", "fail"})})))
		}, "ARTIFACT_NOT_ITS_DIGEST", "are not its digest"},
		{"an artifact that holds no go test report", func(t *testing.T, g *ciResultsGitHub) {
			g.artifacts = nil
			g.upload(t, ciResultsArtifact, "go-checks", "not a report\n")
		}, "ARTIFACT_SHAPE_REFUSED", "is no go test -json report"},
		{"a check whose job is another job", func(t *testing.T, g *ciResultsGitHub) {
			g.addJob("ci-results / lint-checks", 502, "success")
			g.upload(t, 9002, "lint-checks", goTestReport(t, [2]string{"TestLint", "pass"}))
		}, "CHECK_NOT_THIS_JOBS", `check lint-passes names the job "lint-checks", and the run's check run 502 is named`},
		{"a check the files at head_sha do not hold", func(t *testing.T, g *ciResultsGitHub) {
			g.artifacts = nil
			g.upload(t, ciResultsArtifact, "go-checks", goTestReport(t, [2]string{"TestWidget", "pass"}, [2]string{"TestStray", "pass"}))
		}, "CHECK_NOT_IN_FILES", `holds a run of the test "TestStray" of "example.com/widgets"`},
		{"a models job's report of a model no check of the job names", func(t *testing.T, g *ciResultsGitHub) {
			other := [2]string{"mutex", "PASS other mutex simulate: no violation was found [backend=rust; bounds=steps=12; seed=0x51a7; completed=yes; time=3.1s]"}
			g.modelsJob(t, modelsPackage(t, "fixture", fixtureLockAgrees)+modelsPackage(t, "other", other)+fixtureComparison(t))
		}, "CHECK_NOT_IN_FILES", `holds a run of the test "mutex" of "models:other", and the spec files of acme/widgets at ` + ciResultsHead + ` hold no check of job "formal-models" of the model "other"`},
		{"a job of a models check and a go check whose report holds a test no check names", func(t *testing.T, g *ciResultsGitHub) {
			g.modelsJob(t, fixtureGoTestsReport(t))
			// The go check of the job goes into modelsJob's copy of the spec files, not into
			// ciResultsSpecFiles, which every test reads.
			g.files[ciResultsHead]["widgets.yaml"] += ciResultsCheck("the-lock-builds", "TestTheLockBuilds", "formal-models", "lock build")
		}, "CHECK_NOT_IN_FILES", `holds a run of the test "TestTheLockAgreesWithTheFixtureModel" of "` + ciResultsComparison + `", and the spec files of acme/widgets at ` + ciResultsHead +
			` hold no check of job "formal-models" whose test it is: a job's report holds the tests of the checks that the files at the run's commit hold`},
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

func TestCIRefusalWordsHaveOnePreparedValue(t *testing.T) {
	t.Parallel()
	missing := func(body string) func(*ciResultsGitHub) {
		return func(g *ciResultsGitHub) {
			delete(g.downloads, ciResultsArtifact)
			g.missingBody = body
		}
	}
	rows := []struct {
		name   string
		change func(*ciResultsGitHub)
		code   string
		shown  string
	}{{
		name:   "a download's 404 with a lone CR",
		change: missing("Not Found SIDEAAA\rSIDEBBB"),
		code:   "ARTIFACT_EXPIRED",
		shown:  "status 404: Not Found SIDEAAA\nSIDEBBB",
	}, {
		name:   "a download's 404 with a lone CR before a CRLF",
		change: missing("Not Found SIDEAAA\r\r\nSIDEBBB"),
		code:   "ARTIFACT_EXPIRED",
		shown:  "status 404: Not Found SIDEAAA\n\r\nSIDEBBB",
	}, {
		name:   "a download's 404 with a CRLF, an LF and a literal backslash-r",
		change: missing("Not Found SIDECCC\r\nSIDEDDD\nSIDE\\rEEE"),
		code:   "ARTIFACT_EXPIRED",
		shown:  "status 404: Not Found SIDECCC\r\nSIDEDDD\nSIDE\\rEEE",
	}, {
		name:   "a download's 404 whose CRLF its shown body cuts",
		change: missing(strings.Repeat("a", 511) + "\r\n" + strings.Repeat("b", 100)),
		code:   "ARTIFACT_EXPIRED",
		shown:  "status 404: " + strings.Repeat("a", 511) + "\n… (613 bytes)",
	}, {
		name:   "a job's head_sha with a lone CR",
		change: func(g *ciResultsGitHub) { g.jobs[0]["head_sha"] = "SIDEAAA\rSIDEBBB" },
		code:   "CHECK_RUN_NOT_THE_RUNS",
		shown:  "GitHub names commit SIDEAAA\nSIDEBBB for job",
	}}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newCIResultsRig(t)
			rig.github.change(row.change)
			ctx, attempt := githubreads.Begin(t.Context(), githubreads.CIReconcile)
			read, err := rig.reader.Read(ctx, ciResultsProject, ciResultsKey)
			if err != nil {
				t.Fatalf("Read: %v", err)
			}
			if read.Outcome != specresults.ReadRefused || read.Code != row.code || !strings.Contains(read.Words, row.shown) || lonecr.HoldsALoneCR(read.Words) {
				t.Fatalf("Read = %+v, want refused %s with words that hold %q and no lone CR", read, row.code, row.shown)
			}
			if sent, failed, cause := attempt.Outcome(); !sent || failed {
				t.Fatalf("the pass's GitHub read: sent %v, failed %v, cause %q; want sent with no failure", sent, failed, cause)
			}
			stored, found := rig.recorded(t)
			if !found || stored.Outcome != specresults.ReadRefused || stored.Code != row.code || stored.Words != read.Words {
				t.Fatalf("the record of the read = %+v, %v; want refused %s with the read's words", stored, found, row.code)
			}
			reads, err := specresults.ReadsAt(t.Context(), rig.pool, ciResultsProject, ciResultsHead)
			if err != nil || len(reads) != 1 || reads[0].ReasonCode != row.code || reads[0].Reason != read.Words {
				t.Fatalf("the project's reads = %+v, %v; want the one refusal with the read's words", reads, err)
			}
		})
	}

	t.Run("the webhook intake", func(t *testing.T) {
		t.Parallel()
		pool := ciResultsIntakePool(t)
		github := newCIResultsGitHub(t)
		github.change(missing("Not Found SIDEAAA\rSIDEBBB"))
		natsClient := intakeTestClient(t)
		startIntake(t, newIntake(tuningFor(t), natsClient, pool, deliveryTestLeases(t, pool), github.client, events.NewBroker(), loadedSettingsCache(t, t.Context(), pool), NewAttributor()))
		awaitBoundDurable(t, natsClient)
		publishGitHubEnvelope(t, natsClient, ciResultsSubject(contracts.CIResultsPushPath, "completed"), ciResultsEnvelope(t, deliveryRepo, contracts.CIResultsPushPath, "completed", "1"))
		awaitAcknowledged(t, natsClient)
		stored, found := storedReadOf(t, pool, deliveryRepo)
		if !found || stored.Code != "ARTIFACT_EXPIRED" || !strings.Contains(stored.Words, "status 404: Not Found SIDEAAA\nSIDEBBB") || lonecr.HoldsALoneCR(stored.Words) {
			t.Fatalf("the record of the read = %+v, %v; want ARTIFACT_EXPIRED with the 404's body and no lone CR", stored, found)
		}
	})

	t.Run("a read recorded before", func(t *testing.T) {
		t.Parallel()
		rig := newCIResultsRig(t)
		const raw = "GitHub no longer holds the report: status 404: SIDEAAA\rSIDEBBB"
		earlier := specresults.RunRead{RunKey: ciResultsKey, Project: ciResultsProject, WorkflowPath: contracts.CIResultsPushPath, Event: "push", HeadSHA: ciResultsHead}
		if _, err := specresults.RefuseRead(t.Context(), rig.pool, earlier, "ARTIFACT_EXPIRED", raw); err != nil {
			t.Fatalf("record the earlier refusal: %v", err)
		}
		rig.github.change(missing("Not Found SIDECCC\rSIDEDDD"))
		if read := rig.read(t); read.Outcome != CIRunReadBefore {
			t.Fatalf("Read = %+v, want read before", read)
		}
		if asked := rig.github.asked.Load(); asked != 0 {
			t.Fatalf("the read asked GitHub %d times, want none", asked)
		}
		if stored, found := rig.recorded(t); !found || stored.Words != raw {
			t.Fatalf("the earlier record's words changed")
		}
	})
}

// TestCIResultsReadChecksCallerDepth holds a push run fixed and varies only its caller's job: a
// caller that asks for either depth Dispatch takes, ci or deep, gives the report's results, and the
// record of the read matches the read. TestCallerShapeRefusesEveryOtherShapeOfTheJob holds the
// shapes Dispatch refuses.
func TestCIResultsReadChecksCallerDepth(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		job  string
	}{
		{"depth ci before required keys", "    with: {depth: ci}\n" + ciResultsCall},
		{"depth deep", ciResultsCall + "    with:\n      depth: deep\n"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newCIResultsRig(t)
			rig.github.change(func(g *ciResultsGitHub) {
				g.workflows[ciResultsHead][contracts.CIResultsPushPath] = ciResultsCaller(row.job)
			})
			read := rig.read(t)
			results := rig.results(t)
			if read.Outcome != specresults.ReadRecorded || read.Results != 2 {
				t.Fatalf("Read = %+v, want recorded with 2 results", read)
			}
			byCheck := resultsByCheck(results)
			if len(results) != 2 || byCheck["widget-passes"].Verdict != "pass" || byCheck["gadget-holds"].Verdict != "fail" {
				t.Fatalf("results = %+v, want widget-passes pass and gadget-holds fail alone", byCheck)
			}
			stored, found := rig.recorded(t)
			if !found || stored.Outcome != read.Outcome || stored.Code != read.Code || stored.Words != read.Words || stored.Results != read.Results {
				t.Fatalf("the record of the read = %+v, %v; want a record that matches %+v", stored, found, read)
			}
		})
	}
}

// TestCallerShapeRefusesEveryOtherShapeOfTheJob: a caller whose one job, ci-results, has any with:
// but {depth: ci} or {depth: deep}, or any keys but permissions, uses and at most one with:, is
// refused with words that name what the job holds, and callerShape still answers ci-results as the
// job that calls main's copy where the job names uses once.
func TestCallerShapeRefusesEveryOtherShapeOfTheJob(t *testing.T) {
	t.Parallel()
	const withDeep = "    with:\n      depth: deep\n"
	for _, row := range []struct {
		name   string
		job    string // The body of the job ci-results.
		called string // The job callerShape answers as calling main's copy, "" for none.
		words  string
	}{
		{"depth fast", ciResultsCall + "    with:\n      depth: fast\n", "ci-results", `whose with.depth is "fast"`},
		{"with is a scalar", ciResultsCall + "    with: deep\n", "ci-results", `whose with is "deep"`},
		{"with is a list", ciResultsCall + "    with: [deep]\n", "ci-results", "whose with is a list"},
		{"with is empty", ciResultsCall + "    with: {}\n", "ci-results", "whose with is an empty mapping"},
		{"with has an extra key", ciResultsCall + "    with: {depth: deep, other: ci}\n", "ci-results", `whose with has keys "depth", "other"`},
		{"with has only another key", ciResultsCall + "    with: {other: deep}\n", "ci-results", `whose with has keys "other"`},
		{"with has a non-string key", ciResultsCall + "    with: {1: deep}\n", "ci-results", `whose with has keys "1" (YAML type "!!int")`},
		{"depth is repeated", ciResultsCall + "    with: {depth: deep, depth: ci}\n", "ci-results", `whose with has keys "depth", "depth"`},
		{"depth has no value", ciResultsCall + "    with:\n      depth:\n", "ci-results", "whose with.depth is empty (YAML null)"},
		{"depth is an empty string", ciResultsCall + "    with: {depth: ''}\n", "ci-results", `whose with.depth is ""`},
		{"depth is an integer", ciResultsCall + "    with: {depth: 1}\n", "ci-results", `whose with.depth is "1" (YAML type "!!int")`},
		{"depth is a boolean", ciResultsCall + "    with: {depth: true}\n", "ci-results", `whose with.depth is "true" (YAML type "!!bool")`},
		{"depth is a list", ciResultsCall + "    with: {depth: [deep]}\n", "ci-results", "whose with.depth is a list"},
		{"depth is a mapping", ciResultsCall + "    with: {depth: {deep: true}}\n", "ci-results", "whose with.depth is a mapping"},
		{"with is repeated", ciResultsCall + withDeep + withDeep, "ci-results", `whose keys are "permissions", "uses", "with", "with"`},
		{"job has a fourth key", ciResultsCall + withDeep + "    secrets: inherit\n", "ci-results", `whose keys are "permissions", "uses", "with", "secrets"`},
		{"permissions is repeated", ciResultsCall + "    permissions:\n      contents: read\n", "ci-results", `whose keys are "permissions", "uses", "permissions"`},
		{"uses is repeated", ciResultsCall + "    uses: acme/widgets/.github/workflows/ci-results.yaml@main\n", "", `whose keys are "permissions", "uses", "uses"`},
		{"job has a non-string key", ciResultsCall + "    1: deep\n", "ci-results", `whose keys are "permissions", "uses", "1" (YAML type "!!int")`},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			job, why := callerShape([]byte(ciResultsCaller(row.job)), deliveryRepo)
			if job != row.called || !strings.Contains(why, row.words) {
				t.Fatalf("callerShape = (%q, %q), want the job %q and words that hold %q", job, why, row.called, row.words)
			}
		})
	}
}

func TestCallerShapeResolvesWithAndDepthAliases(t *testing.T) {
	t.Parallel()
	content := `caller-depth: &depth deep
caller-inputs: &inputs {depth: *depth}
` + ciResultsCaller(ciResultsCall+"    with: *inputs\n")
	if job, why := callerShape([]byte(content), deliveryRepo); job != "ci-results" || why != "" {
		t.Fatalf("callerShape = (%q, %q), want the admitted job ci-results", job, why)
	}
}

// TestReadOfARunAttemptReadsOnlyThatAttemptsReport: a rerun (attempt 2) reads only the artifact
// named for attempt 2 (spec-report--<job id>--2): while attempt 1's report is still listed on the
// run, an attempt 2 whose job uploaded no report of its own is refused ARTIFACT_MISSING with
// nothing stored under attempt 2; when attempt 2 uploads its own report, that report's outcomes
// are read and recorded under attempt 2, not attempt 1's.
func TestReadOfARunAttemptReadsOnlyThatAttemptsReport(t *testing.T) {
	t.Parallel()
	t.Run("rerun without a report of its own while attempt 1's is listed", func(t *testing.T) {
		t.Parallel()
		rig := newCIResultsRig(t)
		rig.github.change(func(g *ciResultsGitHub) {
			g.run["run_attempt"] = 2
			g.jobs[0]["run_attempt"] = 2
		})
		read := rig.readAttempt(t, 2)
		const wantWords = "GitHub lists no artifact spec-report--go-checks--2 of attempt 2 of run 7001"
		if read.Outcome != specresults.ReadRefused || read.Code != "ARTIFACT_MISSING" || !strings.Contains(read.Words, wantWords) || read.Results != 0 {
			t.Fatalf("Read attempt 2 = %+v, want refused ARTIFACT_MISSING with words holding %q", read, wantWords)
		}
		if results := rig.results(t); len(results) != 0 {
			t.Fatalf("the refused rerun gave %d results, want none", len(results))
		}
		stored, found := rig.recordedAttempt(t, 2)
		if !found || stored.Outcome != specresults.ReadRefused || stored.Code != "ARTIFACT_MISSING" || stored.Words != read.Words || stored.Results != 0 {
			t.Fatalf("the record of attempt 2's read = %+v, %v; want refused ARTIFACT_MISSING with the read's words", stored, found)
		}
	})
	t.Run("rerun with its own report beside attempt 1's", func(t *testing.T) {
		t.Parallel()
		rig := newCIResultsRig(t)
		rig.github.change(func(g *ciResultsGitHub) {
			g.run["run_attempt"] = 2
			g.jobs[0]["run_attempt"] = 2
			g.uploadForAttempt(t, ciResultsArtifact+1, "go-checks", 2, goTestReport(t, [2]string{"TestWidget", "pass"}, [2]string{"TestGadget", "pass"}))
		})
		if read := rig.readAttempt(t, 2); read.Outcome != specresults.ReadRecorded || read.Results != 2 {
			t.Fatalf("Read attempt 2 = %+v, want recorded with 2 results", read)
		}
		results := rig.results(t)
		byCheck := resultsByCheck(results)
		if len(results) != 2 || byCheck["widget-passes"].Verdict != "pass" || byCheck["gadget-holds"].Verdict != "pass" {
			t.Fatalf("results = %+v, want both checks passing from attempt 2's report", byCheck)
		}
		for _, result := range results {
			predicate := result.Attestation.Predicate
			if predicate.Run.Attempt != 2 || predicate.Recorder.Read.Attempt != 2 {
				t.Errorf("%s: attempt = %d (recorder %d), want 2", predicate.Check, predicate.Run.Attempt, predicate.Recorder.Read.Attempt)
			}
		}
		stored, found := rig.recordedAttempt(t, 2)
		if !found || stored.Outcome != specresults.ReadRecorded || stored.Results != 2 {
			t.Fatalf("the record of attempt 2's read = %+v, %v; want recorded with 2 results", stored, found)
		}
	})
}

// TestWithTheCallerShapeTestOffACallerWithASecondJobGivesAResult is the negative control of the
// caller's shape: the run whose caller has a second job, which the read refuses
// (TestEachRunThatFailsAConditionGivesNoResultAndRecordsItsReason), gives its results once the
// shape test is off, so that test sees the rule and nothing else refuses the run.
func TestWithTheCallerShapeTestOffACallerWithASecondJobGivesAResult(t *testing.T) {
	t.Parallel()
	for _, held := range []bool{true, false} {
		t.Run(fmt.Sprintf("the shape test held %v", held), func(t *testing.T) {
			t.Parallel()
			rig := newCIResultsRig(t)
			rig.github.change(func(g *ciResultsGitHub) {
				g.workflows[ciResultsHead][contracts.CIResultsPushPath] = ciResultsCaller(ciResultsCall + "  lint:\n    runs-on: ubuntu-24.04\n    steps:\n      - run: make lint\n")
			})
			rig.reader.ignoreCallerShape = !held
			read := rig.read(t)
			switch {
			case held && (read.Outcome != specresults.ReadRefused || read.Code != "CALLER_SHAPE_REFUSED"):
				t.Fatalf("with the shape test: Read = %+v, want refused CALLER_SHAPE_REFUSED", read)
			case !held && (read.Outcome != specresults.ReadRecorded || read.Results != 2 || len(rig.results(t)) != 2):
				t.Fatalf("without the shape test: Read = %+v, want recorded with 2 results", read)
			}
		})
	}
}

// TestWithTheModelsJobsRuleOffTheGoComparisonIsRefused is the negative control of the rule for the
// report of a job whose checks are all models checks: the go-tests stage of the model fixture,
// which the read records (TestAModelsJobsReportGivesAResultForEachPropertyItsChecksName), is
// refused CHECK_NOT_IN_FILES at the go test of the model's Go comparison, with no result, once the
// rule is off, so that test sees the rule and nothing else takes the report.
func TestWithTheModelsJobsRuleOffTheGoComparisonIsRefused(t *testing.T) {
	t.Parallel()
	for _, held := range []bool{true, false} {
		t.Run(fmt.Sprintf("the rule held %v", held), func(t *testing.T) {
			t.Parallel()
			rig := newCIResultsRig(t)
			rig.github.change(func(g *ciResultsGitHub) { g.modelsJob(t, fixtureGoTestsReport(t)) })
			rig.reader.ignoreModelsJobs = !held
			read := rig.read(t)
			const wantWords = `holds a run of the test "TestTheLockAgreesWithTheFixtureModel" of "` + ciResultsComparison + `"`
			switch {
			case held && (read.Outcome != specresults.ReadRecorded || read.Results != 3 || len(rig.results(t)) != 3):
				t.Fatalf("with the rule: Read = %+v, want recorded with 3 results", read)
			case !held && (read.Outcome != specresults.ReadRefused || read.Code != "CHECK_NOT_IN_FILES" || !strings.Contains(read.Words, wantWords) ||
				len(rig.results(t)) != 0):
				t.Fatalf("without the rule: Read = %+v, want refused CHECK_NOT_IN_FILES with words that hold %q, and no result", read, wantWords)
			}
		})
	}
}

// TestATransientErrorWritesNoRowAndLeavesTheRunToTheNextRead: GitHub's 502 to the read of the run,
// and a storage that does not answer the download of the report, are errors that write no row; the
// next read, once GitHub answers, records the run. The read GitHub answers 502 asks it again after
// githubPageRetryWait and then after twice that (githubPageBackoff), each wait on the rig's fake
// clock, which the row moves past once the read has armed it (movePastPageRetries), and gives up
// at its third 502 (githubPageAttempts); the storage's dropped connection is no timeout
// (retryGitHubPage), so that download is asked once and arms no wait.
func TestATransientErrorWritesNoRowAndLeavesTheRunToTheNextRead(t *testing.T) {
	t.Parallel()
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
			g.downloads[ciResultsArtifact] = artifactStorage(t, func(w http.ResponseWriter, _ *http.Request) {
				conn, _, err := http.NewResponseController(w).Hijack()
				if err != nil {
					t.Errorf("hijack the storage's connection: %v", err)
					return
				}
				conn.Close()
			})
		}, nil, func(t *testing.T, g *ciResultsGitHub) {
			g.artifacts = nil
			g.upload(t, ciResultsArtifact, "go-checks", goTestReport(t, [2]string{"TestWidget", "pass"}, [2]string{"TestGadget", "fail"}))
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
