//go:build testhooks

package checks_test

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apidelivery "github.com/sjawhar/envoy/internal/dispatch/api/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/githubtest"
)

const (
	ownCILabel     = "//pkg:widget_test"
	ownCIOtherHead = "9999999999999999999999999999999999999999"
)

type ownCITest struct {
	label     string
	summary   string
	attempts  []string
	cached    bool
	report    string
	reports   []string
	sharded   bool
	aborted   bool
	canonical bool
}

type ownCIStream struct {
	receipt, command, exit string
	cut                    bool
	tests                  []ownCITest
	announced              []string
	indexTail              string
}

var ownCIExitCodes = map[string]int{"SUCCESS": 0, "BUILD_FAILURE": 1, "TESTS_FAILED": 3, "NO_TESTS_FOUND": 4, "INTERRUPTED": 8}

func ownCICase(name, inner string) string {
	return fmt.Sprintf(`<testcase classname="pkg" name=%q time="0.01">%s</testcase>`, name, inner)
}

func ownCIReport(cases ...string) string {
	return `<?xml version="1.0" encoding="UTF-8"?>` + "\n<testsuites><testsuite name=\"pkg\">" + strings.Join(cases, "") + "</testsuite></testsuites>"
}

func ownCIZip(t *testing.T, command, exit string, tests ...ownCITest) []byte {
	t.Helper()
	return ownCIStream{receipt: "500:1:none", command: command, exit: exit, tests: tests}.zip(t)
}

func (s ownCIStream) zip(t *testing.T) []byte {
	t.Helper()
	lines := []string{
		fmt.Sprintf(`{"id":{"started":{}},"started":{"command":%q,"uuid":"u1"}}`, s.command),
		fmt.Sprintf(`{"id":{"buildMetadata":{}},"buildMetadata":{"metadata":{"COMMIT_SHA":"c","LEGION_PACKAGE_RECEIPT":%q}}}`, s.receipt),
	}
	if s.announced != nil {
		lines = append(lines, fmt.Sprintf(`{"id":{"pattern":{"pattern":["//pkg/..."]}},"children":[%s],"expanded":{}}`, strings.Join(s.announced, ",")))
	}
	index := map[string]string{}
	reports := map[string]string{}
	for i, test := range s.tests {
		label := test.label
		if test.canonical {
			label = "@@" + label
		}
		lines = append(lines,
			fmt.Sprintf(`{"id":{"targetConfigured":{"label":%q}},"configured":{"targetKind":"go_test rule"}}`, label),
			fmt.Sprintf(`{"id":{"targetCompleted":{"label":%q,"configuration":{"id":"c1"}}},"completed":{"success":true}}`, label))
		for n, status := range test.attempts {
			uri := fmt.Sprintf("bytestream://cas/blobs/%d-%d", i, n)
			path := fmt.Sprintf("test-reports/%s/%d/test.xml", strings.NewReplacer("//", "", ":", "/").Replace(test.label), n)
			report := test.report
			if test.reports != nil {
				report = test.reports[n]
			}
			outputs := `{"name":"test.log","uri":"bytestream://cas/blobs/log"}`
			if test.report != "" || test.reports != nil {
				outputs += fmt.Sprintf(`,{"name":"test.xml","uri":%q}`, uri)
				index[uri], reports[path] = path, report
			}
			shard, attempt := 1, n+1
			if test.sharded {
				shard, attempt = n+1, 1
			}
			lines = append(lines, fmt.Sprintf(`{"id":{"testResult":{"label":%q,"run":1,"shard":%d,"attempt":%d,"configuration":{"id":"c1"}}},`+
				`"testResult":{"status":%q,"testActionOutput":[%s],"executionInfo":{"strategy":"remote","cachedRemotely":%t}}}`,
				label, shard, attempt, status, outputs, test.cached))
		}
		switch {
		case test.aborted:
			lines = append(lines, fmt.Sprintf(`{"id":{"testSummary":{"label":%q,"configuration":{"id":"c1"}}},"aborted":{"reason":"INCOMPLETE","description":"the test did not finish"}}`, label))
		case test.summary != "":
			lines = append(lines, fmt.Sprintf(`{"id":{"testSummary":{"label":%q,"configuration":{"id":"c1"}}},"testSummary":{"overallStatus":%q,"totalRunCount":1}}`,
				label, test.summary))
		}
	}
	if s.exit != "" {
		lines = append(lines, fmt.Sprintf(`{"id":{"buildFinished":{}},"children":[{"buildMetrics":{}}],"finished":{"exitCode":{"name":%q,"code":%d},"finishTimeMillis":"1"}}`,
			s.exit, ownCIExitCodes[s.exit]))
		if !s.cut {
			lines = append(lines, `{"id":{"buildMetrics":{}},"buildMetrics":{},"lastMessage":true}`)
		}
	}
	var archive bytes.Buffer
	writer := zip.NewWriter(&archive)
	write := func(name string, body []byte) {
		entry, err := writer.Create(name)
		if err == nil {
			_, err = entry.Write(body)
		}
		if err != nil {
			t.Fatalf("write %s into the artifact: %v", name, err)
		}
	}
	write("bep.json", []byte(strings.Join(lines, "\n")+"\n"))
	if len(index) > 0 {
		encoded, err := json.Marshal(index)
		if err != nil {
			t.Fatal(err)
		}
		write("test-xml-index.json", append(encoded, s.indexTail...))
	}
	for _, path := range slices.Sorted(maps.Keys(reports)) {
		write(path, []byte(reports[path]))
	}
	write("event.json", []byte(`{"pull_request":{"number":70}}`))
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return archive.Bytes()
}

type ownCIRun struct {
	id         int64
	attempt    int
	head       string
	status     string
	conclusion string
	started    time.Time
}

func (run ownCIRun) row() map[string]any {
	row := map[string]any{
		"id": run.id, "run_attempt": run.attempt, "head_sha": run.head, "event": "pull_request", "status": run.status,
		"path": ".github/workflows/ci.yaml", "head_branch": "legion/work",
		"created_at": run.started.Add(-time.Hour).Format(time.RFC3339), "run_started_at": run.started.Format(time.RFC3339),
		"updated_at": run.started.Add(30 * time.Minute).Format(time.RFC3339),
		"html_url":   fmt.Sprintf("https://github.com/acme/widgets/actions/runs/%d", run.id), "conclusion": nil,
	}
	if run.conclusion != "" {
		row["conclusion"] = run.conclusion
	}
	return row
}

type ownCIArtifact struct {
	id, run int64
	head    string
	created time.Time
	expires time.Time
	expired bool
	zip     []byte
}

type ownCIFake struct {
	mu              sync.Mutex
	runs            []ownCIRun
	artifacts       []ownCIArtifact
	artifactsStatus int
	onDownload      func(f *ownCIFake)
	created         []time.Time
}

func (f *ownCIFake) set(change func(f *ownCIFake)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	change(f)
}

func (f *ownCIFake) routes(t *testing.T) []apitest.GitHubRoute {
	return []apitest.GitHubRoute{
		{Pattern: "GET /repos/acme/widgets/actions/workflows/ci.yaml/runs", Handler: func(w http.ResponseWriter, r *http.Request) {
			if got := r.URL.Query().Get("event"); got != "pull_request" {
				t.Errorf("the ci.yaml runs were listed for event %q, want pull_request", got)
			}
			f.mu.Lock()
			defer f.mu.Unlock()
			rows := []map[string]any{}
			for i, run := range f.runs {
				row := run.row()
				if i < len(f.created) {
					row["created_at"] = f.created[i].Format(time.RFC3339)
				}
				rows = append(rows, row)
			}
			writeOwnCIJSON(t, w, map[string]any{"total_count": len(rows), "workflow_runs": rows})
		}},
		{Pattern: "GET /repos/acme/widgets/actions/runs/{run}/artifacts", Handler: func(w http.ResponseWriter, r *http.Request) {
			f.mu.Lock()
			defer f.mu.Unlock()
			if f.artifactsStatus != 0 {
				http.Error(w, `{"message":"unavailable"}`, f.artifactsStatus)
				return
			}
			rows := []map[string]any{}
			for _, artifact := range f.artifacts {
				if strconv.FormatInt(artifact.run, 10) != r.PathValue("run") {
					continue
				}
				expires := artifact.expires
				if expires.IsZero() {
					expires = artifact.created.Add(90 * 24 * time.Hour)
				}
				rows = append(rows, map[string]any{
					"id": artifact.id, "name": "bazel-bep", "size_in_bytes": len(artifact.zip), "expired": artifact.expired,
					"digest": fmt.Sprintf("sha256:%x", sha256.Sum256(artifact.zip)), "created_at": artifact.created.Format(time.RFC3339),
					"expires_at": expires.Format(time.RFC3339), "workflow_run": map[string]any{"id": artifact.run, "head_sha": artifact.head},
				})
			}
			writeOwnCIJSON(t, w, map[string]any{"total_count": len(rows), "artifacts": rows})
		}},
		{Pattern: "GET /repos/acme/widgets/actions/artifacts/{id}/zip", Handler: func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Location", githubtest.URL(r, "/storage/"+r.PathValue("id")))
			w.WriteHeader(http.StatusFound)
		}},
		{Pattern: "GET /storage/{id}", Handler: func(w http.ResponseWriter, r *http.Request) {
			f.mu.Lock()
			defer f.mu.Unlock()
			if f.onDownload != nil {
				f.onDownload(f)
			}
			for _, artifact := range f.artifacts {
				if strconv.FormatInt(artifact.id, 10) == r.PathValue("id") {
					_, _ = w.Write(artifact.zip)
					return
				}
			}
			http.NotFound(w, r)
		}},
	}
}

func writeOwnCIJSON(t *testing.T, w http.ResponseWriter, body any) {
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(body); err != nil {
		t.Errorf("write the fake GitHub answer: %v", err)
	}
}

func ownCICheck(selector string) string {
	return fmt.Sprintf(`:::check{#t1 ci_check="bazel://%s" ci_repo="acme/widgets" branches="legion/work" negative_control="Break TestWidget."}
TestWidget passes at the head.
:::
`, selector)
}

// TestATargetCheckTakesItsResultFromTheHeadsOwnCI checks a before_merge check whose ci_check names a
// Bazel target, or a test case of one, against the bazel-bep artifact of the latest attempt of
// ci.yaml's pull_request run at the pull request's head. The results read and the merge gate answer
// pass or fail where that attempt's test stream passed or failed the target or case, a Bazel
// cached pass included. A hand result is recorded only where a whole test stream of that attempt
// did not select the target. Each other gap leaves the check with no result and refuses a hand
// result, and the gate still hands the check to the build-service staging as a group target.
func TestATargetCheckTakesItsResultFromTheHeadsOwnCI(t *testing.T) {
	t.Parallel()
	started := time.Date(2027, 1, 2, 9, 0, 0, 0, time.UTC)
	second := started.Add(2 * time.Hour)
	passed := ownCITest{label: ownCILabel, summary: "PASSED", attempts: []string{"PASSED"},
		report: ownCIReport(ownCICase("TestWidget", ""), ownCICase("TestWidget/sub", ""))}
	failed := ownCITest{label: ownCILabel, summary: "FAILED", attempts: []string{"FAILED"},
		report: ownCIReport(ownCICase("TestWidget", `<failure message="Failed">widget_test.go:12: widget broke</failure>`))}
	other := ownCITest{label: "//pkg:other_test", summary: "PASSED", attempts: []string{"PASSED"}, report: ownCIReport(ownCICase("TestOther", ""))}
	cached := passed
	cached.cached = true
	withReport := func(test ownCITest, report string) ownCITest {
		test.report = report
		return test
	}
	done := func(conclusion string) ownCIRun {
		return ownCIRun{id: 500, attempt: 1, head: apitest.HeadCommit, status: "completed", conclusion: conclusion, started: started}
	}
	one := func(run ownCIRun, zipped []byte) *ownCIFake {
		return &ownCIFake{runs: []ownCIRun{run}, artifacts: []ownCIArtifact{{id: 900, run: run.id, head: run.head, created: run.started.Add(20 * time.Minute), zip: zipped}}}
	}
	secondAttempt := ownCIRun{id: 500, attempt: 2, head: apitest.HeadCommit, status: "completed", conclusion: "success", started: second}
	for _, row := range []struct {
		name     string
		selector string
		fake     func(t *testing.T) *ownCIFake
		want     string
		why      string
		hand     bool
	}{
		{name: "changed/exact_case_passed_in_the_latest_attempt", selector: "pkg:widget_test#TestWidget", want: model.CIStatePass,
			why: "case TestWidget of //pkg:widget_test passed",
			fake: func(t *testing.T) *ownCIFake {
				return one(done("success"), ownCIZip(t, "test", "SUCCESS", passed, other))
			}},
		{name: "changed/cached_pass", selector: "pkg:widget_test", want: model.CIStatePass, why: "a result Bazel took from its cache",
			fake: func(t *testing.T) *ownCIFake { return one(done("success"), ownCIZip(t, "test", "SUCCESS", cached)) }},
		{name: "changed/case_failed", selector: "pkg:widget_test#TestWidget", want: model.CIStateFail, why: "case TestWidget of //pkg:widget_test failed",
			fake: func(t *testing.T) *ownCIFake {
				return one(done("failure"), ownCIZip(t, "test", "TESTS_FAILED", failed))
			}},
		{name: "changed/earlier_attempt_passed_latest_attempt_failed", selector: "pkg:widget_test#TestWidget", want: model.CIStateFail,
			why: "ci run 500 attempt 2 at " + apitest.HeadCommit + ": case TestWidget of //pkg:widget_test failed",
			fake: func(t *testing.T) *ownCIFake {
				latest := secondAttempt
				latest.conclusion = "failure"
				return &ownCIFake{
					runs: []ownCIRun{latest},
					artifacts: []ownCIArtifact{
						{id: 901, run: 500, head: apitest.HeadCommit, created: started.Add(20 * time.Minute), zip: ownCIZip(t, "test", "SUCCESS", passed)},
						{id: 902, run: 500, head: apitest.HeadCommit, created: second.Add(20 * time.Minute),
							zip: ownCIStream{receipt: "500:2:none", command: "test", exit: "TESTS_FAILED", tests: []ownCITest{failed}}.zip(t)},
					},
				}
			}},
		{name: "changed/complete_test_stream_did_not_select_the_target", selector: "pkg:widget_test#TestWidget", hand: true, why: "the run did not select it",
			fake: func(t *testing.T) *ownCIFake { return one(done("success"), ownCIZip(t, "test", "SUCCESS", other)) }},
		{name: "changed/canonical_label_failure_is_no_absence", selector: "pkg:widget_test", want: model.CIStateFail,
			why: "the test of //pkg:widget_test ended failed",
			fake: func(t *testing.T) *ownCIFake {
				canonical := failed
				canonical.canonical = true
				return one(done("failure"), ownCIZip(t, "test", "TESTS_FAILED", canonical))
			}},
		{name: "changed/recovered_retry_fails_the_case", selector: "pkg:widget_test#TestWidget", want: model.CIStateFail,
			why: "case TestWidget of //pkg:widget_test failed",
			fake: func(t *testing.T) *ownCIFake {
				return one(done("success"), ownCIZip(t, "test", "SUCCESS", withReport(passed, ownCIReport(ownCICase("TestWidget", `<flakyFailure message="first try"/>`)))))
			}},
		{name: "changed/stream_cut_after_finished_passes_nothing", selector: "pkg:widget_test", why: "it was cut off",
			fake: func(t *testing.T) *ownCIFake {
				return one(done("success"), ownCIStream{receipt: "500:1:none", command: "test", exit: "SUCCESS", cut: true, tests: []ownCITest{passed}}.zip(t))
			}},
		{name: "changed/stream_cut_after_finished_shows_no_absence", selector: "pkg:widget_test#TestWidget", why: "it was cut off",
			fake: func(t *testing.T) *ownCIFake {
				return one(done("success"), ownCIStream{receipt: "500:1:none", command: "test", exit: "SUCCESS", cut: true, tests: []ownCITest{other}}.zip(t))
			}},
		{name: "changed/unclosed_testcase_passes_nothing", selector: "pkg:widget_test#TestWidget", why: "no readable test.xml",
			fake: func(t *testing.T) *ownCIFake {
				return one(done("success"), ownCIZip(t, "test", "SUCCESS", withReport(passed, `<testsuites><testsuite name="pkg"><testcase classname="pkg" name="TestWidget"></testsuite></testsuites>`)))
			}},
		{name: "changed/empty_report_beside_a_passing_shard", selector: "pkg:widget_test#TestWidget", why: "no readable test.xml",
			fake: func(t *testing.T) *ownCIFake {
				sharded := passed
				sharded.attempts, sharded.sharded, sharded.reports = []string{"PASSED", "PASSED"}, true, []string{passed.report, ""}
				return one(done("success"), ownCIZip(t, "test", "SUCCESS", sharded))
			}},
		{name: "changed/aborted_summary_after_a_passing_report", selector: "pkg:widget_test#TestWidget", why: "Bazel aborted //pkg:widget_test",
			fake: func(t *testing.T) *ownCIFake {
				aborted := passed
				aborted.aborted = true
				return one(done("success"), ownCIZip(t, "test", "SUCCESS", aborted))
			}},
		{name: "changed/newer_skipped_run_hides_the_older_pass", selector: "pkg:widget_test#TestWidget", why: `concluded "skipped"`,
			fake: func(t *testing.T) *ownCIFake {
				fake := one(done("success"), ownCIZip(t, "test", "SUCCESS", passed))
				skipped := ownCIRun{id: 501, attempt: 1, head: apitest.HeadCommit, status: "completed", conclusion: "skipped", started: second}
				fake.runs = append(fake.runs, skipped)
				return fake
			}},
		{name: "changed/artifact_made_as_the_latest_attempt_started", selector: "pkg:widget_test#TestWidget", why: "GitHub ties 0 bazel-bep artifacts",
			fake: func(t *testing.T) *ownCIFake {
				return &ownCIFake{runs: []ownCIRun{secondAttempt},
					artifacts: []ownCIArtifact{{id: 901, run: 500, head: apitest.HeadCommit, created: second, zip: ownCIZip(t, "test", "SUCCESS", passed)}}}
			}},
		{name: "changed/artifact_of_an_earlier_attempt", selector: "pkg:widget_test#TestWidget", why: `is of the ci job run and attempt "500:1:none", not "500:2:none"`,
			fake: func(t *testing.T) *ownCIFake {
				return &ownCIFake{runs: []ownCIRun{secondAttempt},
					artifacts: []ownCIArtifact{{id: 901, run: 500, head: apitest.HeadCommit, created: second.Add(time.Minute), zip: ownCIZip(t, "test", "SUCCESS", passed)}}}
			}},
		{name: "changed/new_attempt_started_during_the_download", selector: "pkg:widget_test#TestWidget", why: "A new attempt of ci run 500 started",
			fake: func(t *testing.T) *ownCIFake {
				fake := one(done("success"), ownCIZip(t, "test", "SUCCESS", passed))
				fake.onDownload = func(f *ownCIFake) {
					f.runs = []ownCIRun{{id: 500, attempt: 2, head: apitest.HeadCommit, status: "in_progress", started: second}}
				}
				return fake
			}},
		{name: "changed/announced_target_never_posted_shows_no_absence", selector: "pkg:widget_test#TestWidget", why: "announces 1 events it never posts",
			fake: func(t *testing.T) *ownCIFake {
				return one(done("success"), ownCIStream{receipt: "500:1:none", command: "test", exit: "SUCCESS", tests: []ownCITest{other},
					announced: []string{`{"targetConfigured":{"label":"//pkg:other_test"}}`, `{"targetConfigured":{"label":"//pkg:widget_test"}}`}}.zip(t))
			}},
		{name: "changed/announced_event_never_posted_shows_no_absence", selector: "pkg:widget_test", why: "announces 1 events it never posts",
			fake: func(t *testing.T) *ownCIFake {
				return one(done("success"), ownCIStream{receipt: "500:1:none", command: "test", exit: "SUCCESS", tests: []ownCITest{other},
					announced: []string{`{"targetConfigured":{"label":"//pkg:other_test"}}`, `{"namedSet":{"id":"7"}}`}}.zip(t))
			}},
		{name: "changed/announced_shard_never_posted_passes_nothing", selector: "pkg:widget_test#TestWidget", why: "announces 1 events it never posts",
			fake: func(t *testing.T) *ownCIFake {
				return one(done("success"), ownCIStream{receipt: "500:1:none", command: "test", exit: "SUCCESS", tests: []ownCITest{passed},
					announced: []string{`{"testResult":{"label":"//pkg:widget_test","run":1,"shard":2,"attempt":1,"configuration":{"id":"c1"}}}`}}.zip(t))
			}},
		{name: "changed/index_with_a_trailing_value_passes_no_case", selector: "pkg:widget_test#TestWidget", why: "test-xml-index.json cannot be read",
			fake: func(t *testing.T) *ownCIFake {
				return one(done("success"), ownCIStream{receipt: "500:1:none", command: "test", exit: "SUCCESS", tests: []ownCITest{passed}, indexTail: "{"}.zip(t))
			}},
		{name: "changed/skipped_shard_beside_a_passing_shard", selector: "pkg:widget_test#TestWidget", why: "was skipped",
			fake: func(t *testing.T) *ownCIFake {
				sharded := passed
				sharded.attempts, sharded.sharded = []string{"PASSED", "PASSED"}, true
				sharded.reports = []string{passed.report, ownCIReport(ownCICase("TestWidget", "<skipped/>"))}
				return one(done("success"), ownCIZip(t, "test", "SUCCESS", sharded))
			}},
		{name: "changed/new_run_started_during_the_download", selector: "pkg:widget_test#TestWidget", why: "ci run 501 started at " + apitest.HeadCommit,
			fake: func(t *testing.T) *ownCIFake {
				fake := one(done("success"), ownCIZip(t, "test", "SUCCESS", passed))
				fake.onDownload = func(f *ownCIFake) {
					f.runs = append(f.runs, ownCIRun{id: 501, attempt: 1, head: apitest.HeadCommit, status: "queued", started: second})
				}
				return fake
			}},
		{name: "kept/target_passed_without_the_named_case", selector: "pkg:widget_test#TestMissing", why: "report no case TestMissing",
			fake: func(t *testing.T) *ownCIFake { return one(done("success"), ownCIZip(t, "test", "SUCCESS", passed)) }},
		{name: "kept/skipped_case", selector: "pkg:widget_test#TestWidget", why: "was skipped",
			fake: func(t *testing.T) *ownCIFake {
				return one(done("success"), ownCIZip(t, "test", "SUCCESS", withReport(passed, ownCIReport(ownCICase("TestWidget", "<skipped/>")))))
			}},
		{name: "kept/build_only_stream", selector: "pkg:widget_test#TestWidget", why: "bazel build, which runs no test",
			fake: func(t *testing.T) *ownCIFake { return one(done("success"), ownCIZip(t, "build", "SUCCESS")) }},
		{name: "kept/unfinished_run", selector: "pkg:widget_test#TestWidget", why: "in_progress: it has not finished",
			fake: func(t *testing.T) *ownCIFake {
				run := done("")
				run.status = "in_progress"
				return &ownCIFake{runs: []ownCIRun{run}}
			}},
		{name: "kept/cancelled_run", selector: "pkg:widget_test#TestWidget", why: `concluded "cancelled"`,
			fake: func(t *testing.T) *ownCIFake { return one(done("cancelled"), ownCIZip(t, "test", "SUCCESS", passed)) }},
		{name: "kept/latest_attempt_left_no_artifact", selector: "pkg:widget_test#TestWidget", why: "GitHub ties 0 bazel-bep artifacts",
			fake: func(t *testing.T) *ownCIFake {
				return &ownCIFake{runs: []ownCIRun{secondAttempt},
					artifacts: []ownCIArtifact{{id: 901, run: 500, head: apitest.HeadCommit, created: started.Add(20 * time.Minute), zip: ownCIZip(t, "test", "SUCCESS", passed)}}}
			}},
		{name: "changed/github_did_not_list_the_artifacts", selector: "pkg:widget_test#TestWidget", want: model.CIStateUnread, why: "GitHub did not list the artifacts",
			fake: func(t *testing.T) *ownCIFake {
				fake := one(done("success"), ownCIZip(t, "test", "SUCCESS", passed))
				fake.artifactsStatus = http.StatusServiceUnavailable
				return fake
			}},
		{name: "kept/expired_artifact", selector: "pkg:widget_test#TestWidget", why: "expired",
			fake: func(t *testing.T) *ownCIFake {
				fake := one(done("success"), ownCIZip(t, "test", "SUCCESS", passed))
				fake.artifacts[0].expired = true
				return fake
			}},
		{name: "kept/unreadable_artifact", selector: "pkg:widget_test#TestWidget", why: "cannot be read",
			fake: func(t *testing.T) *ownCIFake { return one(done("success"), []byte("not a zip archive")) }},
		{name: "kept/stream_with_no_finished_event", selector: "pkg:widget_test#TestWidget", why: "no finished event",
			fake: func(t *testing.T) *ownCIFake { return one(done("success"), ownCIZip(t, "test", "", passed)) }},
		{name: "kept/run_at_another_head_is_ignored", selector: "pkg:widget_test#TestWidget", why: "no ci.yaml pull_request run of acme/widgets at " + apitest.HeadCommit,
			fake: func(t *testing.T) *ownCIFake {
				run := done("success")
				run.head = ownCIOtherHead
				return one(run, ownCIZip(t, "test", "SUCCESS", passed))
			}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newGateRigServing(t, ownCICheck(row.selector), row.fake(t).routes(t))
			testserver.HoldRole(t, r.handler, r.issue, "tester", "ses-tester")
			label, test, _ := strings.Cut(row.selector, "#")
			check := r.requireOwnCI(t, row.want, mergebot.GroupTargetCheck{ID: "t1", Target: "//" + label, Test: test})
			if check.CI != nil && !strings.Contains(check.CI.Detail, row.why) || check.CI == nil && strings.HasPrefix(row.name, "changed/") {
				t.Fatalf("t1 answers ci=%+v; want it to say %q", check.CI, row.why)
			}
			response := testserver.RecordResultAsRole(t, r.handler, r.issue, "tester", apitest.ResultBody("t1", "pass", apitest.HeadCommit, nil))
			if taken := response.Code == http.StatusCreated; taken != row.hand {
				t.Fatalf("a hand pass of t1 at the head answered %d %s; want it taken %t", response.Code, response.Body.String(), row.hand)
			}
			if !row.hand {
				return
			}
			check = apitest.CheckOf(t, readResultsAt(t, r.handler, r.issue, apitest.HeadCommit), "t1")
			if check.PassStands.Answer != model.PassStandsYes {
				t.Fatalf("the hand pass at a head whose ci run did not run the target does not stand: ci=%+v pass_stands=%+v", check.CI, check.PassStands)
			}
			if results, _ := r.readinessAt(t, apitest.HeadCommit, 70); slices.Contains(results.Failing, "t1") {
				t.Fatalf("the gate holds t1 failing after its hand pass at a head whose ci run did not run the target: %+v", results)
			}
		})
	}
}

// TestATargetSelectorOutlivesACaseSelectorsBadIndex reads two checks of one target at one head: t1
// names the target and t2 a case of it. The artifact's test-xml-index.json cannot be read, which
// leaves t2 with no result; t1 needs no test.xml and passes from the target's summary.
func TestATargetSelectorOutlivesACaseSelectorsBadIndex(t *testing.T) {
	t.Parallel()
	started := time.Date(2027, 1, 2, 9, 0, 0, 0, time.UTC)
	zipped := ownCIZip(t, "test", "SUCCESS", ownCITest{label: ownCILabel, summary: "PASSED", attempts: []string{"PASSED"}, report: ownCIReport(ownCICase("TestWidget", ""))})
	archive, err := zip.NewReader(bytes.NewReader(zipped), int64(len(zipped)))
	if err != nil {
		t.Fatal(err)
	}
	var rebuilt bytes.Buffer
	writer := zip.NewWriter(&rebuilt)
	for _, file := range archive.File {
		entry, err := writer.Create(file.Name)
		if err != nil {
			t.Fatal(err)
		}
		if file.Name == "test-xml-index.json" {
			_, err = entry.Write([]byte("{not json"))
		} else {
			var body io.ReadCloser
			if body, err = file.Open(); err == nil {
				_, err = io.Copy(entry, body)
				body.Close()
			}
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	fake := &ownCIFake{runs: []ownCIRun{{id: 500, attempt: 1, head: apitest.HeadCommit, status: "completed", conclusion: "success", started: started}},
		artifacts: []ownCIArtifact{{id: 900, run: 500, head: apitest.HeadCommit, created: started.Add(20 * time.Minute), zip: rebuilt.Bytes()}}}
	verification := ownCICheck("pkg:widget_test") + strings.Replace(ownCICheck("pkg:widget_test#TestWidget"), "#t1", "#t2", 1)
	r := newGateRigServing(t, verification, fake.routes(t))
	read := readResultsAt(t, r.handler, r.issue, apitest.HeadCommit)
	target, test := apitest.CheckOf(t, read, "t1"), apitest.CheckOf(t, read, "t2")
	if target.CI == nil || target.CI.State != model.CIStatePass || target.PassStands.Answer != model.PassStandsYes {
		t.Fatalf("t1 answers ci=%+v pass_stands=%+v; want the target's PASSED summary to pass it beside a case selector whose index cannot be read", target.CI, target.PassStands)
	}
	if test.CI == nil || test.CI.State == model.CIStatePass || !strings.Contains(test.CI.Detail, "test-xml-index.json cannot be read") {
		t.Fatalf("t2 answers ci=%+v; want no result because the test-xml-index.json cannot be read", test.CI)
	}
}

// TestATargetCheckStateFollowsTheLatestAttempt settles the check states of a check whose ci_check
// names a Bazel target. Attempt 1 of the head's ci run passed it, so its state is yes and a mark
// waits for the artifact's expiry. When GitHub does not list the artifacts of attempt 2, the state
// is no longer yes: the pass of attempt 1 does not stay current for task workflows.
func TestATargetCheckStateFollowsTheLatestAttempt(t *testing.T) {
	t.Parallel()
	started := time.Date(2027, 1, 2, 9, 0, 0, 0, time.UTC)
	expires := time.Now().UTC().Add(48 * time.Hour).Truncate(time.Second)
	passed := ownCITest{label: ownCILabel, summary: "PASSED", attempts: []string{"PASSED"}, report: ownCIReport(ownCICase("TestWidget", ""))}
	fake := &ownCIFake{runs: []ownCIRun{{id: 500, attempt: 1, head: apitest.HeadCommit, status: "completed", conclusion: "success", started: started}},
		artifacts: []ownCIArtifact{{id: 900, run: 500, head: apitest.HeadCommit, created: started.Add(20 * time.Minute), expires: expires, zip: ownCIZip(t, "test", "SUCCESS", passed)}}}
	r := newGateRigServing(t, ownCICheck("pkg:widget_test#TestWidget"), fake.routes(t))
	settle := r.ownCISettler(t)
	first := settle("after attempt 1")
	if len(first) == 0 || first[len(first)-1].State() != model.PassStandsYes {
		t.Fatalf("attempt 1 passed the case, but the settler published %+v for t1", first)
	}
	r.requireMarkAt(t, expires)
	fake.set(func(f *ownCIFake) {
		f.runs = []ownCIRun{{id: 500, attempt: 2, head: apitest.HeadCommit, status: "completed", conclusion: "failure", started: started.Add(2 * time.Hour)}}
		f.artifactsStatus = http.StatusServiceUnavailable
	})
	again := settle("after attempt 2")
	if len(again) == 0 || again[len(again)-1].State() == model.PassStandsYes {
		t.Fatalf("GitHub did not list the artifacts of attempt 2, but the settler published %+v for t1 and left the pass of attempt 1 current", again)
	}
}

// TestAHandPassWhereCIDidNotRunTheTargetEndsWithItsArtifact settles the check states of a check
// whose ci_check names a Bazel target that the head's whole test stream did not select. The tester's
// hand pass stands, so the state is yes, and a mark waits for the expiry of the artifact that showed
// the target not run. Once that artifact expired, the hand pass no longer stands.
func TestAHandPassWhereCIDidNotRunTheTargetEndsWithItsArtifact(t *testing.T) {
	t.Parallel()
	started := time.Date(2027, 1, 2, 9, 0, 0, 0, time.UTC)
	expires := time.Now().UTC().Add(48 * time.Hour).Truncate(time.Second)
	other := ownCITest{label: "//pkg:other_test", summary: "PASSED", attempts: []string{"PASSED"}, report: ownCIReport(ownCICase("TestOther", ""))}
	fake := &ownCIFake{runs: []ownCIRun{{id: 500, attempt: 1, head: apitest.HeadCommit, status: "completed", conclusion: "success", started: started}},
		artifacts: []ownCIArtifact{{id: 900, run: 500, head: apitest.HeadCommit, created: started.Add(20 * time.Minute), expires: expires, zip: ownCIZip(t, "test", "SUCCESS", other)}}}
	r := newGateRigServing(t, ownCICheck("pkg:widget_test#TestWidget"), fake.routes(t))
	testserver.HoldRole(t, r.handler, r.issue, "tester", "ses-tester")
	if response := testserver.RecordResultAsRole(t, r.handler, r.issue, "tester", apitest.ResultBody("t1", "pass", apitest.HeadCommit, nil)); response.Code != http.StatusCreated {
		t.Fatalf("a hand pass of t1 at a head whose ci run did not run the target answered %d %s", response.Code, response.Body.String())
	}
	settle := r.ownCISettler(t)
	first := settle("after the hand pass")
	if len(first) == 0 || first[len(first)-1].State() != model.PassStandsYes {
		t.Fatalf("the hand pass stands, but the settler published %+v for t1", first)
	}
	r.requireMarkAt(t, expires)
	fake.set(func(f *ownCIFake) { f.artifacts[0].expired = true })
	again := settle("after the artifact expired")
	if len(again) == 0 || again[len(again)-1].State() == model.PassStandsYes {
		t.Fatalf("the artifact that showed the target not run expired, but the settler published %+v for t1 and left the hand pass current", again)
	}
}

func (r gateRig) ownCISettler(t *testing.T) func(what string) []apitest.CheckStatesEvent {
	t.Helper()
	callers, err := r.database.Pool.Leases()
	if err != nil {
		t.Fatalf("open the lease pool: %v", err)
	}
	leases, err := callers.For("check states")
	if err != nil {
		t.Fatalf("reserve a lease connection for the settler: %v", err)
	}
	settler := apidelivery.NewCheckStatesSettlerForTest((*api.ServerDepsForTest(r.served)), leases, testserver.CheckStatesTestSchedule, core.CheckStatesHooksForTest{})
	return func(what string) []apitest.CheckStatesEvent {
		t.Helper()
		if _, err := r.database.Pool.Exec(t.Context(), `select check_states_owe($1)`, r.issue); err != nil {
			t.Fatalf("owe the check states of %s %s: %v", r.issue, what, err)
		}
		return apitest.EventsOfCheck(testserver.SettleOwedBy(t, r.database, settler), "t1", apitest.HeadCommit)
	}
}

func (r gateRig) requireMarkAt(t *testing.T, expires time.Time) {
	t.Helper()
	var marks int
	if err := r.database.Pool.QueryRow(t.Context(), `select count(*) from check_states_owed where issue_key = $1 and due_at = $2::timestamptz + interval '1 second'`,
		r.issue, expires).Scan(&marks); err != nil {
		t.Fatal(err)
	}
	if marks != 1 {
		t.Fatalf("the settler left %d marks at the expiry of the artifact that decided t1 (%s), want 1", marks, expires)
	}
}

func (r gateRig) requireOwnCI(t *testing.T, want string, target mergebot.GroupTargetCheck) displaymodel.CheckBlock {
	t.Helper()
	check := apitest.CheckOf(t, readResultsAt(t, r.handler, r.issue, apitest.HeadCommit), "t1")
	results, _ := r.readinessAt(t, apitest.HeadCommit, 70)
	if !slices.Equal(results.GroupTargets, []mergebot.GroupTargetCheck{target}) {
		t.Errorf("the gate's group targets are %+v, want %+v", results.GroupTargets, target)
	}
	failing := slices.Contains(results.Failing, "t1")
	switch want {
	case model.CIStatePass:
		if check.CI == nil || check.CI.State != model.CIStatePass || check.CI.Commit != apitest.HeadCommit || check.PassStands.Answer != model.PassStandsYes || failing {
			t.Fatalf("t1 answers ci=%+v pass_stands=%+v, gate failing %t; want a pass from the head's ci run that stands and lets the gate through", check.CI, check.PassStands, failing)
		}
	case model.CIStateFail:
		if check.CI == nil || check.CI.State != model.CIStateFail || check.CI.Commit != apitest.HeadCommit || check.PassStands.Answer == model.PassStandsYes || !failing {
			t.Fatalf("t1 answers ci=%+v pass_stands=%+v, gate failing %t; want a fail from the head's ci run that holds the gate", check.CI, check.PassStands, failing)
		}
	case model.CIStateUnread:
		if check.CI == nil || check.CI.State != model.CIStateUnread || check.PassStands.Answer == model.PassStandsYes || !failing {
			t.Fatalf("t1 answers ci=%+v pass_stands=%+v, gate failing %t; want an unread answer, the gate held", check.CI, check.PassStands, failing)
		}
	default:
		if check.CI != nil && (check.CI.State == model.CIStatePass || check.CI.State == model.CIStateFail) || check.PassStands.Answer == model.PassStandsYes || !failing {
			t.Fatalf("t1 answers ci=%+v pass_stands=%+v, gate failing %t; want no result, the gate held", check.CI, check.PassStands, failing)
		}
	}
	return check
}
