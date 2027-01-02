package mergebot

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func cachedBuildReportBEP(xml string) string {
	return fmt.Sprintf(`{"id":{"testResult":{"label":"//a:a_test","configuration":{"id":"k8"},"run":1,"shard":1,"attempt":1}},"testResult":{"status":"PASSED","executionInfo":{"cachedRemotely":true},"testActionOutput":[{"name":"test.xml","uri":"bytestream://cache.invalid/blobs/%s/%d"}]}}`+"\n", sha256Hex([]byte(xml)), len(xml)) +
		bepCompletion("//a:a_test", "k8", true) + bepSummary("//a:a_test", "k8", "PASSED")
}

const buildReportJUnit = `<testsuites><testsuite name="fixture"><testcase classname="pkg.Suite" name="success"/><testcase name="broken"><failure/></testcase><testcase name="unevaluated"><skipped/></testcase></testsuite></testsuites>`

const buildReportXMLPath = "testlogs/a/a_test/test.xml"

func buildTargetReportFixture(t *testing.T, exit int, bep string, xmls map[string]string) (map[string]any, BuildRead) {
	t.Helper()
	r := newBuildRig(t)
	primary := r.partObjects(1, exit, nil)
	primary[BuildBEPObject] = []byte(bepIdentity(r.s.SHA, r.s.BaseSHA) + bep + "\n" + bepEnd(exit))
	primary[buildTargetTags] = []byte(`{"//a:a_test":["external"]}`)
	delete(primary, buildReportXMLPath)
	for name, body := range xmls {
		primary[name] = []byte(body)
	}
	read := r.partsRun(map[int]jobRun{1: {objects: primary}})
	wantState := BuildPassed
	if exit != 0 {
		wantState = BuildFailed
	}
	if read.State != wantState {
		t.Fatalf("state = %v (%s), want %v", read.State, read.Reason, wantState)
	}
	if read.TargetReports == nil {
		t.Fatal("the accepted build evidence contains no target report batch")
	}
	var batch struct{ Reports []map[string]any }
	if err := json.Unmarshal(mustJSON(read.TargetReports), &batch); err != nil {
		t.Fatal(err)
	}
	for _, report := range batch.Reports {
		if report["target"] == "//a:a_test" {
			return report, read
		}
	}
	t.Fatalf("reports = %+v, want //a:a_test", batch.Reports)
	return nil, BuildRead{}
}

func TestParseBuildTargetRunReadsTheNamesOfBuildTargetRunAlone(t *testing.T) {
	t.Parallel()
	const id = "01940000-0000-7000-8000-00000000090a"
	for _, push := range []int{1, 2, 10} {
		run := BuildTargetRun(Staging{ID: uuid.MustParse(id)}, push)
		if staging, read, err := ParseBuildTargetRun(run); err != nil || staging.String() != id || read != push {
			t.Errorf("%s reads as staging %s, push %d, %v", run, staging, read, err)
		}
	}
	for _, run := range []string{"", id, id + "/", id + "/01", id + "/+1", id + "/1/2", strings.ToUpper(id) + "/1", "{" + id + "}/1", "none/1"} {
		if staging, push, err := ParseBuildTargetRun(run); err == nil {
			t.Errorf("%q reads as staging %s, push %d, want an error", run, staging, push)
		}
	}
}

func TestBuildTargetReportsCachedXMLKeepsCases(t *testing.T) {
	t.Parallel()
	report, _ := buildTargetReportFixture(t, 0, cachedBuildReportBEP(buildReportJUnit), map[string]string{buildReportXMLPath: buildReportJUnit})
	want := map[string]string{"pkg.Suite.success": "PASSED", "broken": "FAILED", "unevaluated": "SKIPPED"}
	got := map[string]string{}
	for _, raw := range report["cases"].([]any) {
		c := raw.(map[string]any)
		got[c["name"].(string)] = c["status"].(string)
	}
	if report["cached"] != true || report["external"] != true || report["result"] != "PASSED" || !reflect.DeepEqual(got, want) {
		t.Fatalf("cached report = %v; want a cached, external PASS with cases %v", report, want)
	}
}

func TestBuildTargetReportsBlockedTestKeepsBEPReason(t *testing.T) {
	t.Parallel()
	report, _ := buildTargetReportFixture(t, 1, `{"id":{"targetCompleted":{"label":"//a:a_test"}},"aborted":{"reason":"ANALYSIS_FAILURE","description":"a dependency failed to configure"}}`, nil)
	if report["failure"] != "ANALYSIS_FAILURE: a dependency failed to configure" || report["result"] != "" || report["external"] != true || len(report["cases"].([]any)) != 0 || report["missing_output"] == true {
		t.Fatalf("blocked report = %v; want the BEP failure, no result or cases, and external from tags", report)
	}
}

func TestBuildTargetReportsMissingXMLLeavesNoResult(t *testing.T) {
	for _, tc := range []struct{ name, xml string }{{"absent", ""}, {"not_junit", "<report/>"}} {
		t.Run(tc.name, func(t *testing.T) {
			xmls := map[string]string{}
			referenced := buildReportJUnit
			if tc.xml != "" {
				xmls[buildReportXMLPath] = tc.xml
				referenced = tc.xml
			}
			report, read := buildTargetReportFixture(t, 0, cachedBuildReportBEP(referenced), xmls)
			if report["missing_output"] != true || report["result"] != "" || len(report["cases"].([]any)) != 0 {
				t.Fatalf("report without JUnit = %v; want missing output and no result or cases", report)
			}
			if got := read.forDecision(); got.State != BuildNoResult || got.MissingTestOutput != "//a:a_test" {
				t.Fatalf("recorded result = %+v; want no authority without //a:a_test XML", got)
			}
		})
	}
}

func TestBuildTargetReportsDistinguishPartialAndCompleteShards(t *testing.T) {
	t.Parallel()
	const bep = `{"id":{"testResult":{"label":"//a:a_test","configuration":{"id":"k8"},"run":1,"shard":1,"attempt":1}},"testResult":{"status":"PASSED","testActionOutput":[{"name":"test.xml","uri":"file:///worker/bazel-out/testlogs/a/a_test/shard_1_of_2/test.xml"}]}}
{"id":{"testResult":{"label":"//a:a_test","configuration":{"id":"k8"},"run":1,"shard":2,"attempt":1}},"testResult":{"status":"PASSED","testActionOutput":[{"name":"test.xml","uri":"file:///worker/bazel-out/testlogs/a/a_test/shard_2_of_2/test.xml"}]}}
{"id":{"targetCompleted":{"label":"//a:a_test","configuration":{"id":"k8"}}},"completed":{"success":true}}
{"id":{"testSummary":{"label":"//a:a_test","configuration":{"id":"k8"}}},"testSummary":{"overallStatus":"PASSED","totalRunCount":2,"runCount":1,"shardCount":2,"attemptCount":1}}
`
	const first = `<testsuite name="first"><testcase classname="pkg.Suite" name="first"/></testsuite>`
	const second = `<testsuite name="second"><testcase classname="pkg.Suite" name="second"/></testsuite>`
	firstCase := map[string]any{"name": "pkg.Suite.first", "status": "PASSED"}
	secondCase := map[string]any{"name": "pkg.Suite.second", "status": "PASSED"}
	skipped := []any{firstCase, map[string]any{"name": "pkg.Suite.second", "status": "SKIPPED"}}
	for _, row := range []struct {
		name        string
		secondXML   string
		wantResult  string
		wantMissing bool
		wantCases   []any
	}{
		{"one_file", "", "", true, []any{}},
		{"two_files", second, "PASSED", false, []any{firstCase, secondCase}},
		{"valid_empty_shard", `<testsuite name="empty" tests="0"/>`, "PASSED", false, []any{firstCase}},
		{"suppressed_case", `<testsuite><testcase classname="pkg.Suite" name="second" status="notrun" result="suppressed"/></testsuite>`, "PASSED", false, skipped},
		{"duplicate_status", `<testsuite><testcase classname="pkg.Suite" name="second" status="notrun" status="run"/></testsuite>`, "", true, []any{}},
		{"duplicate_result", `<testsuite><testcase classname="pkg.Suite" name="second" result="suppressed" result="completed"/></testsuite>`, "", true, []any{}},
		{"qualified_status", `<testsuite><testcase classname="pkg.Suite" name="second" status="notrun" xmlns:x="urn:fixture" x:status="run"/></testsuite>`, "PASSED", false, skipped},
		{"qualified_result", `<testsuite><testcase classname="pkg.Suite" name="second" result="suppressed" xmlns:x="urn:fixture" x:result="completed"/></testsuite>`, "PASSED", false, skipped},
		{"qualified_status_only", `<testsuite xmlns="urn:fixture" xmlns:x="urn:fixture"><testcase classname="pkg.Suite" name="second" x:status="notrun"/></testsuite>`, "PASSED", false, skipped},
		{"qualified_result_only", `<testsuite xmlns="urn:fixture" xmlns:x="urn:fixture"><testcase classname="pkg.Suite" name="second" x:result="suppressed"/></testsuite>`, "PASSED", false, skipped},
		{"foreign_status_notrun", `<testsuite xmlns:x="urn:foreign"><testcase classname="pkg.Suite" name="second" x:status="notrun"/></testsuite>`, "PASSED", false, skipped},
		{"foreign_result_suppressed", `<testsuite xmlns:x="urn:foreign"><testcase classname="pkg.Suite" name="second" x:result="suppressed"/></testsuite>`, "PASSED", false, skipped},
		{"foreign_result_skipped", `<testsuite xmlns:x="urn:foreign"><testcase classname="pkg.Suite" name="second" x:result="skipped"/></testsuite>`, "PASSED", false, skipped},
		{"foreign_disabled_true", `<testsuite xmlns:x="urn:foreign"><testcase classname="pkg.Suite" name="second" x:disabled="true"/></testsuite>`, "PASSED", false, skipped},
		{"foreign_disabled_one", `<testsuite xmlns:x="urn:foreign"><testcase classname="pkg.Suite" name="second" x:disabled="1"/></testsuite>`, "PASSED", false, skipped},
		{"foreign_skipped_true", `<testsuite xmlns:x="urn:foreign"><testcase classname="pkg.Suite" name="second" x:skipped="true"/></testsuite>`, "PASSED", false, skipped},
		{"foreign_skipped_one", `<testsuite xmlns:x="urn:foreign"><testcase classname="pkg.Suite" name="second" x:skipped="1"/></testsuite>`, "PASSED", false, skipped},
		{"foreign_executed_false", `<testsuite xmlns:x="urn:foreign"><testcase classname="pkg.Suite" name="second" x:executed="false"/></testsuite>`, "", true, []any{}},
		{"foreign_enabled_false", `<testsuite xmlns:x="urn:foreign"><testcase classname="pkg.Suite" name="second" x:enabled="false"/></testsuite>`, "", true, []any{}},
		{"foreign_outcome_skipped", `<testsuite xmlns:x="urn:foreign"><testcase classname="pkg.Suite" name="second" x:outcome="skipped"/></testsuite>`, "", true, []any{}},
		{"foreign_state_notrun", `<testsuite xmlns:x="urn:foreign"><testcase classname="pkg.Suite" name="second" x:state="notrun"/></testsuite>`, "", true, []any{}},
		{"foreign_skipped_child", `<testsuite xmlns:x="urn:foreign"><testcase classname="pkg.Suite" name="second"><x:skipped/></testcase></testsuite>`, "PASSED", false, skipped},
		{"foreign_disabled_child", `<testsuite xmlns:x="urn:foreign"><testcase classname="pkg.Suite" name="second"><x:disabled/></testcase></testsuite>`, "PASSED", false, skipped},
		{"foreign_error_child", `<testsuite xmlns:x="urn:foreign"><testcase classname="pkg.Suite" name="second"><x:Error/></testcase></testsuite>`, "PASSED", false,
			[]any{firstCase, map[string]any{"name": "pkg.Suite.second", "status": "FAILED"}}},
		{"foreign_suite_state_notrun", `<testsuite xmlns:x="urn:foreign" x:state="notrun"><testcase classname="pkg.Suite" name="second"/></testsuite>`, "", true, []any{}},
		{"skipped_result_only", `<testsuite><testcase classname="pkg.Suite" name="second" result="skipped"/></testsuite>`, "PASSED", false, skipped},
		{"unknown_outcome", `<testsuite xmlns="urn:fixture" xmlns:x="urn:fixture"><testcase classname="pkg.Suite" name="second" x:result="future-result"/></testsuite>`, "", true, []any{}},
		{"attribute_defaults", `<!DOCTYPE testsuite [<!ATTLIST testcase status CDATA "notrun">]><testsuite><testcase classname="pkg.Suite" name="second"/></testsuite>`, "", true, []any{}},
		{"namespace_declaration", `<testsuite><testcase classname="pkg.Suite" name="second" xmlns:status="notrun" status="run"/></testsuite>`, "PASSED", false, []any{firstCase, secondCase}},
		{"qualified_failure", `<testsuite xmlns="urn:runner" xmlns:x="urn:runner"><testcase classname="pkg.Suite" name="second"><x:Failure/></testcase></testsuite>`, "PASSED", false,
			[]any{firstCase, map[string]any{"name": "pkg.Suite.second", "status": "FAILED"}}},
		{"foreign_failure", `<testsuite xmlns:x="urn:foreign"><testcase classname="pkg.Suite" name="second"><x:Failure/></testcase></testsuite>`, "PASSED", false,
			[]any{firstCase, map[string]any{"name": "pkg.Suite.second", "status": "FAILED"}}},
		{"uppercase_disabled", `<testsuite><testcase classname="pkg.Suite" name="second"><DISABLED/></testcase></testsuite>`, "PASSED", false, skipped},
		{"unbound_outcome", `<testsuite><testcase classname="pkg.Suite" name="second" x:result="suppressed"/></testsuite>`, "", true, []any{}},
		{"unsupported_suite_outcome", `<testsuite status="notrun"><testcase classname="pkg.Suite" name="second"/></testsuite>`, "", true, []any{}},
		{"suite_counts_remain_metadata", `<testsuite skipped="0" disabled="0"><testcase classname="pkg.Suite" name="second"/></testsuite>`, "PASSED", false, []any{firstCase, secondCase}},
	} {
		t.Run(row.name, func(t *testing.T) {
			xmls := map[string]string{"testlogs/a/a_test/shard_1_of_2/test.xml": first}
			if row.secondXML != "" {
				xmls["testlogs/a/a_test/shard_2_of_2/test.xml"] = row.secondXML
			}
			report, _ := buildTargetReportFixture(t, 0, bep, xmls)
			if report["result"] != row.wantResult || (report["missing_output"] == true) != row.wantMissing ||
				!reflect.DeepEqual(report["cases"], row.wantCases) {
				t.Fatalf("report = %v, want result %q, missing_output %t and cases %v", report, row.wantResult, row.wantMissing, row.wantCases)
			}
		})
	}
}

// A shard whose test result and XML are both gone, with no announcement left to miss, still
// leaves the summary's run and shard counts. The report then has missing output and no result,
// so it proves nothing.
func TestBuildTargetReportsCountTheShardsTheSummaryNames(t *testing.T) {
	t.Parallel()
	const shard1 = `{"id":{"testResult":{"label":"//a:a_test","configuration":{"id":"k8"},"run":1,"shard":1,"attempt":1}},"testResult":{"status":"PASSED","testActionOutput":[{"name":"test.xml","uri":"file:///worker/bazel-out/testlogs/a/a_test/shard_1_of_2/test.xml"}]}}` + "\n"
	const shard2 = `{"id":{"testResult":{"label":"//a:a_test","configuration":{"id":"k8"},"run":1,"shard":2,"attempt":1}},"testResult":{"status":"PASSED","testActionOutput":[{"name":"test.xml","uri":"file:///worker/bazel-out/testlogs/a/a_test/shard_2_of_2/test.xml"}]}}` + "\n"
	const tail = `{"id":{"targetCompleted":{"label":"//a:a_test","configuration":{"id":"k8"}}},"completed":{"success":true}}
{"id":{"testSummary":{"label":"//a:a_test","configuration":{"id":"k8"}}},"testSummary":{"overallStatus":"PASSED","totalRunCount":2,"runCount":1,"shardCount":2,"attemptCount":1}}
`
	const first = `<testsuite name="first"><testcase classname="pkg.Suite" name="first"/></testsuite>`
	const second = `<testsuite name="second"><testcase classname="pkg.Suite" name="second"/></testsuite>`
	for _, row := range []struct {
		name        string
		bep         string
		xmls        map[string]string
		wantResult  string
		wantMissing bool
	}{
		{"both_shards", shard1 + shard2 + tail, map[string]string{"testlogs/a/a_test/shard_1_of_2/test.xml": first, "testlogs/a/a_test/shard_2_of_2/test.xml": second}, "PASSED", false},
		{"second_shard_gone", shard1 + tail, map[string]string{"testlogs/a/a_test/shard_1_of_2/test.xml": first}, "", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			report, read := buildTargetReportFixture(t, 0, row.bep, row.xmls)
			if report["result"] != row.wantResult || (report["missing_output"] == true) != row.wantMissing {
				t.Fatalf("report = %v, want result %q and missing_output %t", report, row.wantResult, row.wantMissing)
			}
			if got := read.forDecision(); row.wantMissing && (got.State != BuildNoResult || got.MissingTestOutput != "//a:a_test") {
				t.Fatalf("recorded result = %+v; want no authority while a shard the summary names is missing", got)
			}
		})
	}
}

func TestBuildTargetReportSelectionKeepsEveryPlannedTest(t *testing.T) {
	t.Parallel()
	plan := []buildTarget{
		{Label: "//pkg:without_report", Test: true},
		{Label: "//pkg:binary"},
		{Label: "//pkg:with_report", Test: true},
	}
	batch := buildTargetBatch(Staging{}, 1, plan, []BuildTargetReport{{Target: "//pkg:with_report"}})
	want := []string{"//pkg:with_report", "//pkg:without_report"}
	if !reflect.DeepEqual(batch.Selection.Reached, want) {
		t.Fatalf("selection reached = %v, want %v", batch.Selection.Reached, want)
	}
}
