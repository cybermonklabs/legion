package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
)

const (
	oldPackage           = "example.org/project/internal/api"
	newPackage           = oldPackage
	otherPackage         = "example.org/project/internal/api/tests/approvals"
	failedCase           = "TestRecordsResult"
	skippedCase          = "TestReadsApproval"
	passedCase           = "TestAlreadyPassed"
	testBaselineRevision = "0123456789abcdef0123456789abcdef01234567"
	testCurrentRevision  = "89abcdef0123456789abcdef0123456789abcdef"
	expectedBaseline     = `[
		{"baseline_package":"example.org/project/internal/api","baseline_test":"TestRecordsResult","baseline_verdict":"fail"},
		{"baseline_package":"example.org/project/internal/api","baseline_test":"TestReadsApproval","baseline_verdict":"skip"}
	]`
)

func eventLine(action, pkg, test string) string {
	if test == "" {
		return `{"Action":"` + action + `","Package":"` + pkg + `","Time":"1970-01-01T00:00:00Z"}` + "\n"
	}
	line := `{"Action":"` + action + `","Package":"` + pkg + `","Test":"` + test + `","Time":"1970-01-01T00:00:00Z"}` + "\n"
	if !terminal(action) {
		return line
	}
	frame := strconv.Quote("--- " + strings.ToUpper(action) + ": " + test + " (0.00s)\n")
	return `{"Action":"output","Package":"` + pkg + `","Test":"` + test + `","OutputType":"frame","Output":` + frame + "}\n" + line
}

func caseLog(pkg, test, verdict string) string {
	return eventLine("run", pkg, test) + eventLine(verdict, pkg, test)
}

func packageLog(pkg, verdict, events string) string {
	summary := "ok  \t" + pkg + "\t0.125s\n"
	if verdict == "fail" {
		summary = "FAIL\t" + pkg + "\t0.125s\n"
	} else if verdict == "skip" {
		summary = "?   \t" + pkg + "\t[no test files]\n"
	}
	return eventLine("start", pkg, "") + events + outputEvent(pkg, summary) + eventLine(verdict, pkg, "")
}

func outputEvent(pkg, output string) string {
	return `{"Action":"output","Package":"` + pkg + `","Output":` + strconv.Quote(output) + "}\n"
}

func failingBaseline() string {
	return packageLog(oldPackage, "fail", caseLog(oldPackage, failedCase, "fail")+
		caseLog(oldPackage, skippedCase, "skip")+caseLog(oldPackage, passedCase, "pass"))
}

func passingCandidate() string {
	return packageLog(newPackage, "pass", caseLog(newPackage, failedCase, "pass")+
		caseLog(newPackage, skippedCase, "pass"))
}

func mappingRow(old, pkg, test string) map[string]string {
	return map[string]string{"baseline_package": oldPackage, "baseline_test": old,
		"current_package": pkg, "current_test": test}
}

func defaultMap() []map[string]string {
	return []map[string]string{mappingRow(failedCase, newPackage, failedCase), mappingRow(skippedCase, newPackage, skippedCase)}
}

func writeFixture(t *testing.T, dir, name, data string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func baselineArgs(t *testing.T, dir, baseline string) []string {
	t.Helper()
	return []string{"--baseline", writeFixture(t, dir, "baseline.jsonl", baseline),
		"--expected-baseline", writeFixture(t, dir, "expected-baseline.json", expectedBaseline)}
}

func fixtureRunEvidence(t *testing.T, args, command []string) ([]string, []runEvidence) {
	t.Helper()
	revision := testCurrentRevision
	if index := slices.Index(args, "--current-revision"); index >= 0 {
		revision = args[index+1]
	} else {
		args = append(args, "--current-revision", revision)
	}
	args = append(args, "--current-tree", testBaselineRevision, "--current-toolchain", "go1.27.4")
	goFlags := ""
	var records []runEvidence
	seen := make(map[string]bool)
	for i, arg := range args {
		if arg != "--current" {
			continue
		}
		raw, err := os.ReadFile(args[i+1])
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		digest := fmt.Sprintf("%x", sha256.Sum256(raw))
		if seen[digest] {
			continue
		}
		seen[digest] = true
		exit := 0
		var selection []selectedGoTest
		names := make(map[testID]bool)
		for _, line := range bytes.Split(raw, []byte{'\n'}) {
			var event struct{ Action, Package, Test string }
			if json.Unmarshal(line, &event) != nil {
				continue
			}
			if event.Action == "fail" && event.Test == "" {
				exit = 1
			}
			id := testID{event.Package, event.Test}
			if event.Action == "run" && !names[id] {
				selection = append(selection, selectedGoTest{event.Package, event.Test})
				names[id] = true
			}
		}
		records = append(records, runEvidence{StdoutSHA256: digest, Revision: revision, Tree: testBaselineRevision,
			Toolchain: "go1.27.4", RunnerRecord: "controlled test invocation", Args: command, GoFlags: &goFlags, Exit: &exit, Selection: selection})
	}
	return args, records
}

func withRunEvidence(t *testing.T, args []string, records []runEvidence) []string {
	t.Helper()
	data, err := json.Marshal(records)
	if err != nil {
		t.Fatal(err)
	}
	return append(args, "--current-evidence", writeFixture(t, t.TempDir(), "run-evidence.json", string(data)))
}

func invoke(t *testing.T, code int, args ...string) ([]map[string]any, string) {
	t.Helper()
	if slices.Contains(args, "--current") && !slices.Contains(args, "--current-evidence") {
		args, records := fixtureRunEvidence(t, args, []string{"go", "test", "-json", "-count=1", "./..."})
		return invokeRaw(t, code, withRunEvidence(t, args, records)...)
	}
	return invokeRaw(t, code, args...)
}

func invokeRaw(t *testing.T, code int, args ...string) ([]map[string]any, string) {
	t.Helper()
	if !slices.Contains(args, "--baseline-sha256") {
		path := args[slices.Index(args, "--baseline")+1]
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		args = append(args, "--baseline-sha256", fmt.Sprintf("%x", sha256.Sum256(raw)))
	}
	var stdout, stderr bytes.Buffer
	if got := run(args, &stdout, &stderr); got != code {
		t.Fatalf("exit %d, want %d\nstdout: %s\nstderr: %s", got, code, &stdout, &stderr)
	}
	var rows []map[string]any
	for _, line := range strings.Split(strings.TrimSuffix(stdout.String(), "\n"), "\n") {
		if line == "" {
			continue
		}
		var row map[string]any
		if err := json.Unmarshal([]byte(line), &row); err != nil {
			t.Fatalf("decode output %q: %v", line, err)
		}
		rows = append(rows, row)
	}
	return rows, stderr.String()
}

func comparisonArgs(t *testing.T, mappings []map[string]string, logs ...string) ([]string, []string) {
	t.Helper()
	dir := t.TempDir()
	args := baselineArgs(t, dir, failingBaseline())
	data, err := json.Marshal(mappings)
	if err != nil {
		t.Fatal(err)
	}
	args = append(args, "--map", writeFixture(t, dir, "map.json", string(data)))
	var files []string
	for i, log := range logs {
		current := strings.ReplaceAll(log, "1970-01-01T00:00:00Z", "1970-01-01T00:01:00Z")
		path := writeFixture(t, dir, string(rune('a'+i))+".jsonl", current)
		files = append(files, path)
		args = append(args, "--current", path)
	}
	return args, files
}

func compareFixture(t *testing.T, code int, mappings []map[string]string, logs ...string) ([]map[string]any, []string, string) {
	t.Helper()
	args, files := comparisonArgs(t, mappings, logs...)
	rows, stderr := invoke(t, code, args...)
	return rows, files, stderr
}

func wantOutcomes(t *testing.T, rows []map[string]any, statuses ...string) {
	t.Helper()
	if len(rows) != 2 || rows[0]["baseline_test"] != failedCase || rows[1]["baseline_test"] != skippedCase {
		t.Fatalf("want the two historical rows in terminal line order, got %v", rows)
	}
	for i, row := range rows {
		if row["verdict"] != statuses[i*2] || row["current_status"] != statuses[i*2+1] {
			t.Fatalf("row %d = %v, want %s / %s", i, row, statuses[i*2], statuses[i*2+1])
		}
	}
}

func TestReceiptPassAndIdentity(t *testing.T) {
	rows, files, _ := compareFixture(t, 0, defaultMap(), passingCandidate())
	wantOutcomes(t, rows, "PASS", "passed", "PASS", "passed")
	want := map[string]any{
		"baseline_file": filepath.Join(filepath.Dir(files[0]), "baseline.jsonl"), "baseline_package": oldPackage,
		"baseline_test": failedCase, "baseline_line": float64(4), "baseline_verdict": "fail",
		"current_package": newPackage, "current_test": failedCase, "current_files": []any{files[0]},
		"current_status": "passed", "verdict": "PASS",
	}
	if !reflect.DeepEqual(rows[0], want) || rows[1]["baseline_line"] != float64(7) || rows[1]["baseline_verdict"] != "skip" {
		t.Fatalf("incorrect row evidence: got %v, want %v and the skipped root at line 7", rows, want)
	}
}

func TestReceiptRequiresInvocationRecord(t *testing.T) {
	args, files := comparisonArgs(t, defaultMap(), passingCandidate())
	rows, _ := invokeRaw(t, 2, args...)
	wantOutcomes(t, rows, "UNKNOWN", "unproven-current-run", "UNKNOWN", "unproven-current-run")
	for _, row := range rows {
		if !reflect.DeepEqual(row["current_files"], []any{files[0]}) {
			t.Fatalf("the unproven current log was not identified: %v", row)
		}
	}
}

func TestReceiptBindsInvocationAndSelection(t *testing.T) {
	for _, tc := range []struct {
		name, firstStatus, secondStatus string
		mutate                          func(*runEvidence)
	}{
		{"wrong bytes", "unproven-current-run", "unproven-current-run", func(r *runEvidence) {
			r.StdoutSHA256 = strings.Repeat("a", 64)
		}},
		{"wrong source", "unproven-current-run", "unproven-current-run", func(r *runEvidence) {
			r.Revision = testBaselineRevision
		}},
		{"wrong tree", "unproven-current-run", "unproven-current-run", func(r *runEvidence) {
			r.Tree = testCurrentRevision
		}},
		{"wrong toolchain", "unproven-current-run", "unproven-current-run", func(r *runEvidence) {
			r.Toolchain = "go1.27.3"
		}},
		{"no exit", "unproven-current-run", "unproven-current-run", func(r *runEvidence) {
			r.Exit = nil
		}},
		{"wrong selection", "unproven-current-run", "passed", func(r *runEvidence) {
			r.Selection = []selectedGoTest{{newPackage, skippedCase}}
		}},
		{"count used as a flag value", "unproven-current-run", "unproven-current-run", func(r *runEvidence) {
			r.Args = []string{"go", "test", "-json", "-coverpkg", "-count=1", "./..."}
		}},
		{"count forwarded to the test process", "unproven-current-run", "unproven-current-run", func(r *runEvidence) {
			r.Args = []string{"go", "test", "-json", "./...", "-short", "extra", "-count=1"}
		}},
		{"replacement test execution", "unproven-current-run", "unproven-current-run", func(r *runEvidence) {
			r.Args = []string{"go", "test", "-json", "-count=1", "-exec=/tmp/worker-wrapper", "./..."}
		}},
		{"test wrapper in GOFLAGS", "unproven-current-run", "unproven-current-run", func(r *runEvidence) {
			flags := "-exec=/tmp/worker-wrapper"
			r.GoFlags = &flags
		}},
		{"unknown effective GOFLAGS", "unproven-current-run", "unproven-current-run", func(r *runEvidence) {
			r.GoFlags = nil
		}},
		{"three hyphens before count", "unproven-current-run", "unproven-current-run", func(r *runEvidence) {
			r.Args = []string{"go", "test", "-json", "---count=1", "./..."}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			args, _ := comparisonArgs(t, defaultMap(), passingCandidate())
			args, records := fixtureRunEvidence(t, args, []string{"go", "test", "-json", "-count=1", "./..."})
			tc.mutate(&records[0])
			rows, _ := invokeRaw(t, 2, withRunEvidence(t, args, records)...)
			secondVerdict := "UNKNOWN"
			if tc.secondStatus == "passed" {
				secondVerdict = "PASS"
			}
			wantOutcomes(t, rows, "UNKNOWN", tc.firstStatus, secondVerdict, tc.secondStatus)
		})
	}
}

func TestReceiptInventory(t *testing.T) {
	baseline := packageLog(oldPackage, "fail", eventLine("run", oldPackage, failedCase)+
		caseLog(oldPackage, failedCase+"/child", "fail")+eventLine("fail", oldPackage, failedCase)+
		caseLog(oldPackage, skippedCase, "skip")+caseLog(oldPackage, passedCase, "pass"))
	args := baselineArgs(t, t.TempDir(), baseline)
	rows, _ := invoke(t, 0, append(args, "--inventory-only")...)
	wantOutcomes(t, rows, "UNKNOWN", "inventory-only", "UNKNOWN", "inventory-only")
	if rows[0]["baseline_line"] != float64(7) || rows[1]["baseline_line"] != float64(10) ||
		rows[0]["current_package"] != nil || rows[0]["current_test"] != nil || !reflect.DeepEqual(rows[0]["current_files"], []any{}) {
		t.Fatalf("incorrect inventory rows: %v", rows)
	}
}

func TestReceiptInvalidInventory(t *testing.T) {
	for _, tc := range []struct{ name, log, diagnostic string }{
		{"omitted-root", packageLog(oldPackage, "pass", caseLog(oldPackage, skippedCase, "skip")), "missing " + oldPackage + " " + failedCase},
		{"zero-population", packageLog(oldPackage, "pass", caseLog(oldPackage, passedCase, "pass")), "missing " + oldPackage + " " + failedCase},
		{"omitted-terminal", strings.Replace(failingBaseline(), eventLine("fail", oldPackage, failedCase), "", 1), failedCase + ": missing-terminal"},
		{"open-package", strings.TrimSuffix(failingBaseline(), eventLine("fail", oldPackage, "")), "package terminal"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			args := baselineArgs(t, t.TempDir(), tc.log)
			rows, stderr := invoke(t, 2, append(args, "--inventory-only")...)
			if len(rows) != 0 || !strings.Contains(stderr, tc.diagnostic) {
				t.Fatalf("unexpected inventory response: %v / %q", rows, stderr)
			}
		})
	}
}

func TestReceiptBindsTheHistoricalChildren(t *testing.T) {
	child := caseLog(oldPackage, failedCase+"/child", "fail")
	baseline := packageLog(oldPackage, "fail", eventLine("run", oldPackage, failedCase)+child+
		eventLine("fail", oldPackage, failedCase)+caseLog(oldPackage, skippedCase, "skip"))
	dir := t.TempDir()
	args := baselineArgs(t, dir, strings.Replace(baseline, child, "", 1))
	args = append(args, "--inventory-only", "--baseline-sha256", fmt.Sprintf("%x", sha256.Sum256([]byte(baseline))))
	rows, stderr := invokeRaw(t, 2, args...)
	if len(rows) != 0 || !strings.Contains(stderr, "baseline stdout does not match the retained SHA-256") {
		t.Fatalf("changed historical log emitted %v / %q", rows, stderr)
	}
	writeFixture(t, dir, "baseline.jsonl", baseline)
	rows, _ = invokeRaw(t, 0, args...)
	wantOutcomes(t, rows, "UNKNOWN", "inventory-only", "UNKNOWN", "inventory-only")
}

func TestReceiptMissingEvidence(t *testing.T) {
	rows, _, _ := compareFixture(t, 2, defaultMap()[1:], passingCandidate())
	wantOutcomes(t, rows, "UNKNOWN", "absent-mapping", "PASS", "passed")
	rows, files, _ := compareFixture(t, 2, defaultMap(), packageLog(otherPackage, "pass", caseLog(otherPackage, failedCase, "pass")))
	wantOutcomes(t, rows, "UNKNOWN", "wrong-package", "UNKNOWN", "missing-observation")
	if rows[0]["current_package"] != newPackage || !reflect.DeepEqual(rows[0]["current_files"], []any{files[0]}) {
		t.Fatalf("wrong package row lost evidence: %v", rows[0])
	}
	for _, tc := range []struct{ status, events string }{
		{"missing-start", eventLine("pass", newPackage, failedCase)},
		{"missing-terminal", eventLine("run", newPackage, failedCase)},
		{"missing-start", caseLog(newPackage, failedCase+"/child", "pass")},
	} {
		t.Run(tc.status, func(t *testing.T) {
			log := packageLog(newPackage, "pass", tc.events+caseLog(newPackage, skippedCase, "pass"))
			rows, _, _ := compareFixture(t, 2, defaultMap(), log)
			wantOutcomes(t, rows, "UNKNOWN", tc.status, "PASS", "passed")
		})
	}
}

func TestReceiptIdentifiesCasesWithAnEmptyCurrentLog(t *testing.T) {
	rows, files, _ := compareFixture(t, 2, defaultMap(), "")
	wantOutcomes(t, rows, "UNKNOWN", "empty-current-log", "UNKNOWN", "empty-current-log")
	for _, row := range rows {
		if !reflect.DeepEqual(row["current_files"], []any{files[0]}) {
			t.Fatalf("empty current log was not identified: %v", row)
		}
	}
}

func TestReceiptPreservesObservationsBesideUnavailableInput(t *testing.T) {
	for _, status := range []string{"empty-current-log", "unavailable-current-log"} {
		t.Run(status, func(t *testing.T) {
			candidate := packageLog(newPackage, "pass", caseLog(newPackage, failedCase, "pass"))
			args, files := comparisonArgs(t, defaultMap(), candidate, "")
			if status == "unavailable-current-log" {
				if err := os.Remove(files[1]); err != nil {
					t.Fatal(err)
				}
			}
			rows, stderr := invoke(t, 2, args...)
			wantOutcomes(t, rows, "PASS", "passed", "UNKNOWN", status)
			if !reflect.DeepEqual(rows[0]["current_files"], []any{files[0]}) ||
				!reflect.DeepEqual(rows[1]["current_files"], []any{files[1]}) || !strings.Contains(stderr, files[1]) {
				t.Fatalf("the receipt lost evidence or the missing source: %v / %q", rows, stderr)
			}
		})
	}
}

func TestReceiptPackageFailure(t *testing.T) {
	mappings := defaultMap()
	mappings[1] = mappingRow(skippedCase, otherPackage, skippedCase)
	independent := packageLog(otherPackage, "pass", caseLog(otherPackage, skippedCase, "pass"))
	args, files := comparisonArgs(t, mappings,
		packageLog(newPackage, "fail", caseLog(newPackage, failedCase, "pass"))+independent)
	proof := writeFixture(t, filepath.Dir(files[0]), "approval.json", `[{
		"baseline_package":"example.org/project/internal/api","baseline_test":"TestReadsApproval",
		"current_package":"example.org/project/internal/api/tests/approvals","current_test":"TestReadsApproval",
		"baseline_revision":"`+testBaselineRevision+`","current_revision":"`+testCurrentRevision+`",
		"equivalence":"https://example.org/reviews/approval-move"
	}]`)
	rows, _ := invoke(t, 2, append(args, "--replacement-evidence", proof,
		"--baseline-revision", testBaselineRevision, "--current-revision", testCurrentRevision)...)
	wantOutcomes(t, rows, "UNKNOWN", "unexplained-package-failure", "PASS", "passed")

	rows, _, _ = compareFixture(t, 1, defaultMap(), packageLog(newPackage, "fail",
		caseLog(newPackage, failedCase, "pass")+caseLog(newPackage, skippedCase, "fail")))
	wantOutcomes(t, rows, "PASS", "passed", "FAIL", "failed")
	rows, _, _ = compareFixture(t, 1, defaultMap(), packageLog(newPackage, "fail",
		caseLog(newPackage, failedCase, "fail")+caseLog(newPackage, skippedCase, "skip")))
	wantOutcomes(t, rows, "FAIL", "failed", "SKIP", "skipped")
}

func TestReceiptNestedOutcomes(t *testing.T) {
	for _, tc := range []struct{ action, verdict, status string }{
		{"skip", "SKIP", "descendant-skipped"}, {"fail", "FAIL", "descendant-failed"},
	} {
		t.Run(tc.action, func(t *testing.T) {
			log := packageLog(newPackage, "pass", eventLine("run", newPackage, failedCase)+
				caseLog(newPackage, failedCase+"/child/grandchild", tc.action)+eventLine("pass", newPackage, failedCase)+
				caseLog(newPackage, skippedCase, "pass"))
			rows, _, _ := compareFixture(t, 1, defaultMap(), log)
			wantOutcomes(t, rows, tc.verdict, tc.status, "PASS", "passed")
		})
	}
}

func TestReceiptReplacementNeedsSeparateEvidence(t *testing.T) {
	replacement := "TestReadsWithoutTheOriginalAssertion"
	log := packageLog(newPackage, "pass",
		caseLog(newPackage, replacement, "pass")+caseLog(newPackage, skippedCase, "pass"))
	for name, claim := range map[string]string{
		"unreviewed text": "These tests exercise unrelated behaviors",
		"borrowed link":   "https://example.org/reviews/42",
	} {
		t.Run(name, func(t *testing.T) {
			mappings := defaultMap()
			mappings[0] = mappingRow(failedCase, newPackage, replacement)
			mappings[0]["equivalence"] = claim
			rows, _, _ := compareFixture(t, 2, mappings, log)
			wantOutcomes(t, rows, "UNKNOWN", "unsupported-replacement", "PASS", "passed")
		})
	}
}

func TestReceiptReplacementMatchesReviewedPairAndRevisions(t *testing.T) {
	const (
		baselineRevision = "0123456789abcdef0123456789abcdef01234567"
		currentRevision  = "89abcdef0123456789abcdef0123456789abcdef"
		reference        = "https://example.org/reviews/42"
	)
	mappings := defaultMap()
	replacement := "TestRecordsApprovedResult"
	mappings[0] = mappingRow(failedCase, newPackage, replacement)
	renamed := packageLog(newPackage, "pass", caseLog(newPackage, replacement, "pass")+caseLog(newPackage, skippedCase, "pass"))
	rows, _, _ := compareFixture(t, 2, mappings, renamed)
	wantOutcomes(t, rows, "UNKNOWN", "unsupported-replacement", "PASS", "passed")
	t.Run("map as evidence", func(t *testing.T) {
		mapped := defaultMap()
		mapped[0] = mappingRow(failedCase, newPackage, replacement)
		for _, row := range mapped {
			row["baseline_revision"] = baselineRevision
			row["current_revision"] = currentRevision
			row["equivalence"] = reference
		}
		args, files := comparisonArgs(t, mapped, renamed)
		path := filepath.Join(filepath.Dir(files[0]), "map.json")
		rows, stderr := invoke(t, 2, append(args, "--replacement-evidence", path,
			"--baseline-revision", baselineRevision, "--current-revision", currentRevision)...)
		if len(rows) != 0 || !strings.Contains(stderr, "must be separate files") {
			t.Fatalf("map treated as evidence: rows %v, stderr %q", rows, stderr)
		}
	})
	for _, tc := range []struct {
		name, key, wrongValue string
		log                   string
		exit                  int
		verdict, status       string
	}{
		{name: "approved", log: renamed, exit: 0, verdict: "PASS", status: "passed"},
		{name: "no receipt", log: passingCandidate(), exit: 2, verdict: "UNKNOWN", status: "missing-observation"},
		{"wrong baseline package", "baseline_package", otherPackage, renamed, 2, "UNKNOWN", "unsupported-replacement"},
		{"wrong baseline test", "baseline_test", skippedCase, renamed, 2, "UNKNOWN", "unsupported-replacement"},
		{"wrong current package", "current_package", otherPackage, renamed, 2, "UNKNOWN", "unsupported-replacement"},
		{"wrong current test", "current_test", skippedCase, renamed, 2, "UNKNOWN", "unsupported-replacement"},
		{"wrong baseline revision", "baseline_revision", currentRevision, renamed, 2, "UNKNOWN", "unsupported-replacement"},
		{"wrong current revision", "current_revision", baselineRevision, renamed, 2, "UNKNOWN", "unsupported-replacement"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			approval := mappingRow(failedCase, newPackage, replacement)
			approval["baseline_revision"] = baselineRevision
			approval["current_revision"] = currentRevision
			approval["equivalence"] = reference
			if tc.key != "" {
				approval[tc.key] = tc.wrongValue
			}
			data, err := json.Marshal([]map[string]string{approval})
			if err != nil {
				t.Fatal(err)
			}
			args, files := comparisonArgs(t, mappings, tc.log)
			path := writeFixture(t, filepath.Dir(files[0]), "replacement-evidence.json", string(data))
			rows, _ := invoke(t, tc.exit, append(args, "--replacement-evidence", path,
				"--baseline-revision", baselineRevision, "--current-revision", currentRevision)...)
			wantOutcomes(t, rows, tc.verdict, tc.status, "PASS", "passed")
			if got := rows[0]["equivalence"]; tc.key == "" && got != reference || tc.key != "" && got != nil {
				t.Fatalf("wrong equivalence evidence on row: %v", rows[0])
			}
		})
	}
}

func TestReceiptMappingOverlap(t *testing.T) {
	for _, target := range []string{failedCase, failedCase + "/child"} {
		mappings := defaultMap()
		mappings[1] = mappingRow(skippedCase, newPackage, target)
		rows, _, _ := compareFixture(t, 2, mappings, passingCandidate())
		wantOutcomes(t, rows, "UNKNOWN", "ambiguous-mapping", "UNKNOWN", "ambiguous-mapping")
	}
}

func TestReceiptMultipleLogs(t *testing.T) {
	passing := passingCandidate()
	failed := packageLog(newPackage, "fail", caseLog(newPackage, failedCase, "fail"))
	duplicate := packageLog(newPackage, "fail", caseLog(newPackage, failedCase, "fail")+
		caseLog(newPackage, failedCase, "pass")+caseLog(newPackage, skippedCase, "pass"))
	for _, logs := range [][]string{{passing, failed}, {duplicate}} {
		rows, _, _ := compareFixture(t, 2, defaultMap(), logs...)
		wantOutcomes(t, rows, "UNKNOWN", "ambiguous-observation", "PASS", "passed")
	}
	joined, _, _ := compareFixture(t, 2, defaultMap(), passing+failed)
	wantOutcomes(t, joined, "UNKNOWN", "ambiguous-observation", "UNKNOWN", "unproven-current-run")
	rows, _, _ := compareFixture(t, 2, defaultMap(), passing, eventLine("start", newPackage, ""))
	wantOutcomes(t, rows, "UNKNOWN", "incomplete-package", "UNKNOWN", "incomplete-package")
	rows, files, _ := compareFixture(t, 0, defaultMap(),
		packageLog(newPackage, "pass", caseLog(newPackage, failedCase, "pass")),
		packageLog(newPackage, "pass", caseLog(newPackage, skippedCase, "pass")))
	wantOutcomes(t, rows, "PASS", "passed", "PASS", "passed")
	if !reflect.DeepEqual(rows[0]["current_files"], []any{files[0]}) || !reflect.DeepEqual(rows[1]["current_files"], []any{files[1]}) {
		t.Fatalf("log identities were not kept separate: %v", rows)
	}
}

func TestReceiptMalformedAndReusedInput(t *testing.T) {
	for _, tc := range []struct{ trailing, diagnostic string }{
		{`{"Action":`, "unterminated JSON line"}, {"{\"daemon_go_batch\":[]}\n", "valid unbatched Go test event"},
		{"{\"Action\":\"fail\",\"Action\":\"pass\",\"Package\":\"example.org/p\"}\n", "duplicate JSON field"},
	} {
		rows, _, stderr := compareFixture(t, 2, defaultMap(), passingCandidate()+tc.trailing)
		if len(rows) != 0 || !strings.Contains(stderr, tc.diagnostic) {
			t.Fatalf("malformed input emitted %v / %q", rows, stderr)
		}
	}
	mappings := defaultMap()
	mappings[0] = mappingRow(failedCase, oldPackage, passedCase)
	mappings[0]["equivalence"] = "review-42"
	for _, reused := range []string{failingBaseline(), passingCandidate() + strings.ReplaceAll(failingBaseline(), `":"`, `": "`)} {
		args, files := comparisonArgs(t, mappings, reused)
		writeFixture(t, filepath.Dir(files[0]), filepath.Base(files[0]), reused)
		rows, stderr := invoke(t, 2, args...)
		if len(rows) != 0 || !strings.Contains(stderr, "baseline") {
			t.Fatalf("reused baseline emitted %v / %q", rows, stderr)
		}
	}
}

func TestReceiptRejectsFilteredHistoricalRun(t *testing.T) {
	filtered := packageLog(oldPackage, "fail", caseLog(oldPackage, failedCase, "fail")+
		caseLog(oldPackage, skippedCase, "skip"))
	mappings := []map[string]string{mappingRow(failedCase, oldPackage, failedCase),
		mappingRow(skippedCase, oldPackage, skippedCase)}
	args, files := comparisonArgs(t, mappings, filtered)
	writeFixture(t, filepath.Dir(files[0]), filepath.Base(files[0]), filtered)
	rows, stderr := invoke(t, 2, args...)
	if len(rows) != 0 || !strings.Contains(stderr, "baseline package receipt for "+oldPackage) {
		t.Fatalf("filtered baseline replay emitted %v / %q", rows, stderr)
	}
}

func TestReceiptRejectsUnreviewedPackageMove(t *testing.T) {
	mappings := []map[string]string{mappingRow(failedCase, otherPackage, failedCase)}
	candidate := packageLog(otherPackage, "pass", caseLog(otherPackage, failedCase, "pass"))
	rows, _, _ := compareFixture(t, 2, mappings, candidate)
	wantOutcomes(t, rows, "UNKNOWN", "unsupported-replacement", "UNKNOWN", "absent-mapping")
}

func TestReceiptRequiresHistoricallyFailingSubtests(t *testing.T) {
	child := failedCase + "/child"
	baseline := packageLog(oldPackage, "fail", eventLine("run", oldPackage, failedCase)+
		caseLog(oldPackage, child, "fail")+eventLine("fail", oldPackage, failedCase)+
		caseLog(oldPackage, skippedCase, "skip"))
	mappings := []map[string]string{mappingRow(failedCase, oldPackage, failedCase),
		mappingRow(skippedCase, oldPackage, skippedCase)}
	candidate := packageLog(oldPackage, "pass", caseLog(oldPackage, failedCase, "pass")+
		caseLog(oldPackage, skippedCase, "pass"))
	args, files := comparisonArgs(t, mappings, candidate)
	writeFixture(t, filepath.Dir(files[0]), "baseline.jsonl", baseline)
	rows, _ := invoke(t, 2, args...)
	wantOutcomes(t, rows, "UNKNOWN", "missing-historical-subtest", "PASS", "passed")
	if !reflect.DeepEqual(rows[0]["missing_historical_subtests"], []any{child}) {
		t.Fatalf("missing historical subtest was not identified: %v", rows[0])
	}
	for _, tc := range []struct{ action, result string }{{"fail", "fail"}, {"skip", "pass"}} {
		candidate := packageLog(oldPackage, tc.result, caseLog(oldPackage, failedCase, tc.action)+
			caseLog(oldPackage, skippedCase, "pass"))
		writeFixture(t, filepath.Dir(files[0]), filepath.Base(files[0]),
			strings.ReplaceAll(candidate, "1970-01-01T00:00:00Z", "1970-01-01T00:01:00Z"))
		rows, _ := invoke(t, 2, args...)
		wantOutcomes(t, rows, "UNKNOWN", "missing-historical-subtest", "PASS", "passed")
		if rows[0]["observed_current_verdict"] != strings.ToUpper(tc.action) {
			t.Fatalf("the observed %s was lost when its historical child was missing: %v", tc.action, rows[0])
		}
		if !reflect.DeepEqual(rows[0]["missing_historical_subtests"], []any{child}) {
			t.Fatalf("missing historical subtest was not identified after %s: %v", tc.action, rows[0])
		}
	}
	complete := packageLog(oldPackage, "pass", eventLine("run", oldPackage, failedCase)+
		caseLog(oldPackage, child, "pass")+eventLine("pass", oldPackage, failedCase)+
		caseLog(oldPackage, skippedCase, "pass"))
	writeFixture(t, filepath.Dir(files[0]), filepath.Base(files[0]),
		strings.ReplaceAll(complete, "1970-01-01T00:00:00Z", "1970-01-01T00:01:00Z"))
	rows, _ = invoke(t, 0, args...)
	wantOutcomes(t, rows, "PASS", "passed", "PASS", "passed")
}

func TestReceiptOnlyCreditsTheSubtestNamedInReviewedEvidence(t *testing.T) {
	baseline := packageLog(oldPackage, "fail", eventLine("run", oldPackage, failedCase)+
		caseLog(oldPackage, failedCase+"/old", "fail")+caseLog(oldPackage, failedCase+"/other", "fail")+
		eventLine("fail", oldPackage, failedCase)+caseLog(oldPackage, skippedCase, "skip"))
	candidate := packageLog(oldPackage, "pass", eventLine("run", oldPackage, failedCase)+
		caseLog(oldPackage, failedCase+"/replacement", "pass")+eventLine("pass", oldPackage, failedCase)+
		caseLog(oldPackage, skippedCase, "pass"))
	args, files := comparisonArgs(t, defaultMap(), candidate)
	dir := filepath.Dir(files[0])
	writeFixture(t, dir, "baseline.jsonl", baseline)
	proof := writeFixture(t, dir, "approval.json", `[{
		"baseline_package":"example.org/project/internal/api","baseline_test":"TestRecordsResult",
		"current_package":"example.org/project/internal/api","current_test":"TestRecordsResult",
		"baseline_revision":"`+testBaselineRevision+`","current_revision":"`+testCurrentRevision+`",
		"equivalence":"https://example.org/reviews/retired-assertion",
		"replaces_subtests":["TestRecordsResult/old"]
	}]`)
	rows, _ := invoke(t, 2, append(args, "--replacement-evidence", proof,
		"--baseline-revision", testBaselineRevision, "--current-revision", testCurrentRevision)...)
	wantOutcomes(t, rows, "UNKNOWN", "missing-historical-subtest", "PASS", "passed")
	if !reflect.DeepEqual(rows[0]["missing_historical_subtests"], []any{"TestRecordsResult/other"}) {
		t.Fatalf("reviewed evidence covered the wrong subtest: %v", rows[0])
	}
}

func TestReceiptIdentifiesSubstitutedBaselineRoot(t *testing.T) {
	dir := t.TempDir()
	substitute := "TestNeverRanInTheOriginalBaseline"
	modified := strings.ReplaceAll(failingBaseline(), failedCase, substitute)
	args := baselineArgs(t, dir, modified)
	rows, stderr := invoke(t, 2, append(args, "--inventory-only")...)
	if len(rows) != 0 || !strings.Contains(stderr, "missing "+oldPackage+" "+failedCase) ||
		!strings.Contains(stderr, "unexpected "+oldPackage+" "+substitute) {
		t.Fatalf("baseline substitution emitted %v / %q", rows, stderr)
	}
}

func TestReceiptRejectsCachedPackage(t *testing.T) {
	for _, tc := range []struct {
		name   string
		output []string
	}{
		{"unpadded", []string{"ok\t" + newPackage + "\t(cached)\n"}},
		{"padded", []string{"ok  \t" + newPackage + "\t(cached)\n"}},
		{"coverage", []string{"ok  \t" + newPackage + "\t(cached)\tcoverage: 100.0% of statements\n"}},
		{"split", []string{"ok  \t", newPackage + "\t(cached)\n"}},
		{"after_unterminated_output", []string{"noise", "ok  \t" + newPackage + "\t(cached)\n"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			events := caseLog(newPackage, failedCase, "pass") + caseLog(newPackage, skippedCase, "skip") +
				outputEvent(newPackage, "PASS\n")
			for _, output := range tc.output {
				events += outputEvent(newPackage, output)
			}
			candidate := eventLine("start", newPackage, "") + events + eventLine("pass", newPackage, "")
			args, _ := comparisonArgs(t, defaultMap(), candidate)
			args, records := fixtureRunEvidence(t, args, []string{"go", "test", "-json", "./..."})
			rows, _ := invokeRaw(t, 2, withRunEvidence(t, args, records)...)
			wantOutcomes(t, rows, "UNKNOWN", "unproven-current-run", "UNKNOWN", "unproven-current-run")
		})
	}
}

func TestReceiptRejectsReplayWithoutPackageStart(t *testing.T) {
	_, replay, _ := strings.Cut(failingBaseline(), "\n")
	rows, _, _ := compareFixture(t, 2, defaultMap(), replay)
	wantOutcomes(t, rows, "UNKNOWN", "incomplete-package", "UNKNOWN", "incomplete-package")
}

func TestReceiptRequiresCompleteUncachedPackageEvidence(t *testing.T) {
	for _, verdict := range []string{"pass", "fail"} {
		t.Run(verdict, func(t *testing.T) {
			started := eventLine("start", newPackage, "") +
				caseLog(newPackage, failedCase, verdict) + caseLog(newPackage, skippedCase, "skip")
			rows, _, _ := compareFixture(t, 2, defaultMap(), started)
			wantOutcomes(t, rows, "UNKNOWN", "incomplete-package", "UNKNOWN", "incomplete-package")
			for _, tail := range []string{
				eventLine(verdict, newPackage, ""),
				outputEvent(newPackage, "ok  \t"+newPackage+"\t0.125s\n") + eventLine("fail", newPackage, ""),
			} {
				args, _ := comparisonArgs(t, defaultMap(), started+tail)
				rows, _ := invokeRaw(t, 2, args...)
				wantOutcomes(t, rows, "UNKNOWN", "unproven-current-run", "UNKNOWN", "unproven-current-run")
			}
		})
	}
}

func TestReceiptRejectsBorrowedStartAfterTestEvents(t *testing.T) {
	candidate := strings.Replace(passingCandidate(), "1970-01-01T00:00:00Z", "1970-01-01T00:02:00Z", 1)
	rows, _, _ := compareFixture(t, 2, defaultMap(), candidate)
	wantOutcomes(t, rows, "UNKNOWN", "incomplete-package", "UNKNOWN", "incomplete-package")
}

func TestReceiptUsesFinalPackageSummary(t *testing.T) {
	events := caseLog(newPackage, failedCase, "pass") + caseLog(newPackage, skippedCase, "pass") +
		outputEvent(newPackage, "ok  \t"+newPackage+"\t(cached)\n")
	rows, _, _ := compareFixture(t, 0, defaultMap(), packageLog(newPackage, "pass", events))
	wantOutcomes(t, rows, "PASS", "passed", "PASS", "passed")
}

func TestReceiptKeepsSummaryCoverageContinuation(t *testing.T) {
	for _, tc := range []struct {
		name, timing, continuation string
		code                       int
		verdict, status            string
	}{
		{"cached", "(cached)", "0.125s", 2, "UNKNOWN", "unproven-current-run"},
		{"fresh", "0.125s", "(cached)", 0, "PASS", "passed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			prefix := "ok  \t" + newPackage + "\t" + tc.timing + "\tcoverage: "
			fragments := outputEvent(newPackage, prefix+strings.Repeat("x", 1024-len(prefix))) +
				outputEvent(newPackage, "ok  \t"+newPackage+"\t"+tc.continuation+"\n")
			log := eventLine("start", newPackage, "") + caseLog(newPackage, failedCase, "pass") +
				caseLog(newPackage, skippedCase, "pass") + fragments + eventLine("pass", newPackage, "")
			command := []string{"go", "test", "-json"}
			if tc.name == "fresh" {
				command = append(command, "-count=1")
			}
			command = append(command, "./...")
			args, _ := comparisonArgs(t, defaultMap(), log)
			args, records := fixtureRunEvidence(t, args, command)
			rows, _ := invokeRaw(t, tc.code, withRunEvidence(t, args, records)...)
			wantOutcomes(t, rows, tc.verdict, tc.status, tc.verdict, tc.status)
		})
	}
}
