package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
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
		packages := make(map[string]bool)
		for _, line := range bytes.Split(raw, []byte{'\n'}) {
			var event struct{ Action, Package, Test string }
			if json.Unmarshal(line, &event) != nil {
				continue
			}
			if event.Action == "start" {
				packages[event.Package] = true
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
		var resolved []string
		for pkg := range packages {
			resolved = append(resolved, pkg)
		}
		slices.Sort(resolved)
		records = append(records, runEvidence{StdoutSHA256: digest, StdoutMember: fmt.Sprintf("out/%d.jsonl", len(records)),
			Revision: revision, Tree: testBaselineRevision, Toolchain: "go1.27.4", Args: command,
			Packages: resolved, GoFlags: &goFlags, Exit: &exit, Selection: selection})
	}
	return args, records
}

func withRunEvidence(t *testing.T, args []string, records []runEvidence) []string {
	t.Helper()
	var encoded bytes.Buffer
	gz := gzip.NewWriter(&encoded)
	archive := tar.NewWriter(gz)
	add := func(name string, data []byte) {
		if err := archive.WriteHeader(&tar.Header{Name: name, Mode: 0o600, Size: int64(len(data)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := archive.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	seen := make(map[[sha256.Size]byte]bool)
	index := 0
	for i, arg := range args {
		if arg != "--current" {
			continue
		}
		output, err := os.ReadFile(args[i+1])
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		digest := sha256.Sum256(output)
		if seen[digest] {
			continue
		}
		seen[digest] = true
		add(fmt.Sprintf("out/%d.jsonl", index), output)
		index++
	}
	for index, record := range records {
		data, err := json.Marshal(record)
		if err != nil {
			t.Fatal(err)
		}
		add(fmt.Sprintf("out/%d.runner.json", index), data)
	}
	if err := archive.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	data := encoded.Bytes()
	return append(args, "--current-evidence", writeFixture(t, t.TempDir(), "runner.tar.gz", string(data)),
		"--current-evidence-publication", "fixture-pod", "--current-evidence-sha256", fmt.Sprintf("%x", sha256.Sum256(data)))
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
	lookup := func(pod, revision, tree string) (string, error) {
		if pod != "fixture-pod" || !validRevision(revision) || tree != testBaselineRevision {
			t.Fatalf("unexpected runner publication query for %s at %s, tree %s", pod, revision, tree)
		}
		index := slices.Index(args, "--current-evidence-sha256")
		if index < 0 {
			t.Fatal("test fixture did not supply a digest")
		}
		return args[index+1], nil
	}
	if got := runWithPublication(args, &stdout, &stderr, lookup); got != code {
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

func TestReceiptRejectsArchiveWithoutPublication(t *testing.T) {
	args, _ := comparisonArgs(t, defaultMap(), passingCandidate())
	args, records := fixtureRunEvidence(t, args, []string{"go", "test", "-json", "-count=1", "./..."})
	args = withRunEvidence(t, args, records)
	args = args[:slices.Index(args, "--current-evidence-publication")]
	rows, stderr := invokeRaw(t, 2, args...)
	if len(rows) != 0 || !strings.Contains(stderr, "one --current-evidence archive per --current-evidence-publication") {
		t.Fatalf("unpublished archive emitted %v / %q", rows, stderr)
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
		{"wrong selection", "unproven-current-run", "unproven-current-run", func(r *runEvidence) {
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
		{"contradictory package", "unproven-current-run", "unproven-current-run", func(r *runEvidence) {
			r.Args = []string{"go", "test", "-json", "-count=1", "./internal/unrelated"}
		}},
		{"contradictory run", "unproven-current-run", "unproven-current-run", func(r *runEvidence) {
			r.Args = []string{"go", "test", "-json", "-count=1", "-run", "^TestUnrelated$", "./..."}
		}},
		{"contradictory skip", "unproven-current-run", "unproven-current-run", func(r *runEvidence) {
			r.Args = []string{"go", "test", "-json", "-count=1", "-skip", "^TestRecordsResult$", "./..."}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			args, _ := comparisonArgs(t, defaultMap(), passingCandidate())
			args, records := fixtureRunEvidence(t, args, []string{"go", "test", "-json", "-count=1", "./..."})
			tc.mutate(&records[0])
			rows, stderr := invokeRaw(t, 2, withRunEvidence(t, args, records)...)
			if tc.name == "wrong bytes" {
				if len(rows) != 0 || !strings.Contains(stderr, "runner receipt does not match the archived stdout SHA-256") {
					t.Fatalf("contradictory primary receipt got %v / %q", rows, stderr)
				}
				return
			}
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
				!reflect.DeepEqual(rows[1]["current_files"], []any{files[0], files[1]}) ||
				!reflect.DeepEqual(rows[1]["missing_current_tests"], []any{skippedCase}) || !strings.Contains(stderr, files[1]) {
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
		"equivalence":"https://example.org/reviews/approval-move",
		"required_current_tests":["TestReadsApproval"]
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
			proof := make(map[string]any, len(approval)+1)
			for key, value := range approval {
				proof[key] = value
			}
			proof["required_current_tests"] = []string{approval["current_test"]}
			data, err := json.Marshal([]map[string]any{proof})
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
	failingChild := failedCase + "/child"
	pairFailure := packageLog(newPackage, "fail", eventLine("run", newPackage, failedCase)+
		caseLog(newPackage, failingChild, "fail")+eventLine("fail", newPackage, failedCase))
	rowsWithFailure, failedFiles, _ := compareFixture(t, 2, defaultMap(), passing, pairFailure)
	wantOutcomes(t, rowsWithFailure, "UNKNOWN", "ambiguous-observation", "UNKNOWN", "ambiguous-observation")
	wantCurrentOmission(t, rowsWithFailure[1], skippedCase, failedFiles)
	witnesses, _ := rowsWithFailure[0]["observed_current_failures"].([]any)
	if len(witnesses) != 2 ||
		witnesses[0].(map[string]any)["test"] != failedCase ||
		witnesses[1].(map[string]any)["test"] != failingChild ||
		witnesses[1].(map[string]any)["file"] != failedFiles[1] {
		t.Fatalf("ambiguous runs hid failing tests: %v", rowsWithFailure[0])
	}
	failed := packageLog(newPackage, "fail", caseLog(newPackage, failedCase, "fail"))
	duplicate := packageLog(newPackage, "fail", caseLog(newPackage, failedCase, "fail")+
		caseLog(newPackage, failedCase, "pass")+caseLog(newPackage, skippedCase, "pass"))
	rows, failedFiles, _ := compareFixture(t, 2, defaultMap(), passing, failed)
	wantOutcomes(t, rows, "UNKNOWN", "ambiguous-observation", "UNKNOWN", "ambiguous-observation")
	wantCurrentOmission(t, rows[1], skippedCase, failedFiles)
	rows, _, _ = compareFixture(t, 2, defaultMap(), duplicate)
	wantOutcomes(t, rows, "UNKNOWN", "ambiguous-observation", "PASS", "passed")
	joined, _, _ := compareFixture(t, 2, defaultMap(), passing+failed)
	wantOutcomes(t, joined, "UNKNOWN", "ambiguous-observation", "UNKNOWN", "unproven-current-run")
	rows, _, _ = compareFixture(t, 2, defaultMap(), passing, eventLine("start", newPackage, ""))
	wantOutcomes(t, rows, "UNKNOWN", "incomplete-package", "UNKNOWN", "incomplete-package")
	args, files := comparisonArgs(t, defaultMap(),
		packageLog(newPackage, "pass", caseLog(newPackage, failedCase, "pass")),
		packageLog(newPackage, "pass", caseLog(newPackage, skippedCase, "pass")))
	args, records := fixtureRunEvidence(t, args, []string{"go", "test", "-json", "-count=1", "./..."})
	rows, _ = invokeRaw(t, 2, withRunEvidence(t, args, records)...)
	wantOutcomes(t, rows, "UNKNOWN", "ambiguous-observation", "UNKNOWN", "ambiguous-observation")
	wantCurrentOmission(t, rows[0], failedCase, files)
	wantCurrentOmission(t, rows[1], skippedCase, files)
	records[0].Args = []string{"go", "test", "-json", "-count=1", "-run", "^" + failedCase + "$", "./..."}
	records[1].Args = []string{"go", "test", "-json", "-count=1", "-run", "^" + skippedCase + "$", "./..."}
	rows, _ = invokeRaw(t, 0, withRunEvidence(t, args, records)...)
	wantOutcomes(t, rows, "PASS", "passed", "PASS", "passed")
	if !reflect.DeepEqual(rows[0]["current_files"], []any{files[0]}) || !reflect.DeepEqual(rows[1]["current_files"], []any{files[1]}) {
		t.Fatalf("log identities were not kept separate: %v", rows)
	}

	observed := packageLog(newPackage, "fail", caseLog(newPackage, failedCase, "fail")+caseLog(newPackage, skippedCase, "skip"))
	omitted := packageLog(newPackage, "pass", caseLog(newPackage, passedCase, "pass"))
	rows, files, _ = compareFixture(t, 2, defaultMap(), observed, omitted)
	wantOutcomes(t, rows, "UNKNOWN", "ambiguous-observation", "UNKNOWN", "ambiguous-observation")
	wantCurrentOmission(t, rows[0], failedCase, files)
	wantCurrentOmission(t, rows[1], skippedCase, files)
}

func TestReceiptSelectedOmissionLeavesNegativeUnresolved(t *testing.T) {
	for _, observed := range []struct {
		action, packageAction, verdict, status string
	}{
		{"fail", "fail", "FAIL", "failed"},
		{"skip", "pass", "SKIP", "skipped"},
	} {
		for _, count := range []int{1, 2} {
			for _, omissionFirst := range []bool{false, true} {
				for _, selection := range []struct {
					name, flag, pattern string
					omitsSelected       bool
				}{
					{name: "full", omitsSelected: true},
					{"run selects", "-run", "^(" + failedCase + "|" + skippedCase + ")$", true},
					{"run excludes", "-run", "^" + skippedCase + "$", false},
					{"skip excludes", "-skip", "^" + failedCase + "$", false},
				} {
					name := fmt.Sprintf("%s/count=%d/omission-first=%t/%s", observed.action, count, omissionFirst, selection.name)
					t.Run(name, func(t *testing.T) {
						var logs []string
						for index := range count {
							logs = append(logs, packageLog(newPackage, observed.packageAction, caseLog(newPackage, failedCase, observed.action)+
								caseLog(newPackage, skippedCase, "pass")+outputEvent(newPackage, fmt.Sprintf("observation %d\n", index))))
						}
						omitted := packageLog(newPackage, "pass", caseLog(newPackage, skippedCase, "pass"))
						omissionIndex := len(logs)
						if omissionFirst {
							omissionIndex = 0
						}
						logs = slices.Insert(logs, omissionIndex, omitted)
						args, files := comparisonArgs(t, defaultMap(), logs...)
						command := []string{"go", "test", "-json", "-count=1"}
						args, records := fixtureRunEvidence(t, args, append(slices.Clone(command), "./..."))
						if selection.flag != "" {
							records[omissionIndex].Args = append(command, selection.flag, selection.pattern, "./...")
						}
						exit, verdict, status := 1, observed.verdict, observed.status
						if selection.omitsSelected {
							exit, verdict, status = 2, "UNKNOWN", "ambiguous-observation"
						}
						rows, _ := invokeRaw(t, exit, withRunEvidence(t, args, records)...)
						wantOutcomes(t, rows, verdict, status, "PASS", "passed")
						var observedFiles, terminals []any
						for index, file := range files {
							if index != omissionIndex {
								observedFiles = append(observedFiles, file)
								terminals = append(terminals, map[string]any{"test": failedCase, "file": file, "line": float64(4), "verdict": observed.verdict})
							}
						}
						if selection.omitsSelected {
							wantCurrentOmission(t, rows[0], failedCase, files)
						} else if rows[0]["missing_current_tests"] != nil || !reflect.DeepEqual(rows[0]["current_files"], observedFiles) {
							t.Fatalf("an explicit exclusion was reported as missing: %v", rows[0])
						}
						if selection.omitsSelected || count == 2 {
							if got := rows[0]["observed_current_terminals"]; !reflect.DeepEqual(got, terminals) {
								t.Fatalf("terminal evidence = %v, want %v", got, terminals)
							}
						}
					})
				}
			}
		}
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
	freshPrefix := strings.ReplaceAll(passingCandidate(), "1970-01-01T00:00:00Z", "1970-01-01T00:01:00Z")
	for _, reused := range []string{failingBaseline(), freshPrefix + strings.ReplaceAll(failingBaseline(), `":"`, `": "`)} {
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
		"subtest_replacements":[{"historical_test":"TestRecordsResult/old","current_test":"TestRecordsResult/replacement"}]
	}]`)
	rows, _ := invoke(t, 2, append(args, "--replacement-evidence", proof,
		"--baseline-revision", testBaselineRevision, "--current-revision", testCurrentRevision)...)
	wantOutcomes(t, rows, "UNKNOWN", "missing-historical-subtest", "PASS", "passed")
	if !reflect.DeepEqual(rows[0]["missing_historical_subtests"], []any{"TestRecordsResult/other"}) {
		t.Fatalf("reviewed evidence covered the wrong subtest: %v", rows[0])
	}

	unbound := writeFixture(t, dir, "unbound.json", `[{
		"baseline_package":"example.org/project/internal/api","baseline_test":"TestRecordsResult",
		"current_package":"example.org/project/internal/api","current_test":"TestRecordsResult",
		"baseline_revision":"`+testBaselineRevision+`","current_revision":"`+testCurrentRevision+`",
		"equivalence":"https://example.org/reviews/retired-assertion",
		"replaces_subtests":["TestRecordsResult/old"]
	}]`)
	rows, _ = invoke(t, 2, append(args, "--replacement-evidence", unbound,
		"--baseline-revision", testBaselineRevision, "--current-revision", testCurrentRevision)...)
	if !reflect.DeepEqual(rows[0]["missing_historical_subtests"], []any{"TestRecordsResult/old", "TestRecordsResult/other"}) {
		t.Fatalf("credited a waived subtest with no approved current observation: %v", rows[0])
	}

	candidate = strings.ReplaceAll(candidate, "/replacement", "/unrelated")
	writeFixture(t, dir, filepath.Base(files[0]),
		strings.ReplaceAll(candidate, "1970-01-01T00:00:00Z", "1970-01-01T00:01:00Z"))
	rows, _ = invoke(t, 2, append(args, "--replacement-evidence", proof,
		"--baseline-revision", testBaselineRevision, "--current-revision", testCurrentRevision)...)
	if !reflect.DeepEqual(rows[0]["missing_current_tests"], []any{"TestRecordsResult/replacement"}) ||
		!reflect.DeepEqual(rows[0]["missing_historical_subtests"], []any{"TestRecordsResult/old", "TestRecordsResult/other"}) {
		t.Fatalf("failed to identify the missing historical and replacement assertions: %v", rows[0])
	}
}

func TestReceiptRejectsDuplicateNestedReplacementFields(t *testing.T) {
	const replacement = `"historical_test":"TestRecordsResult/old","current_test":"TestRecordsResult/replacement"`
	for _, tc := range []struct{ name, field, prefix, metadata string }{
		{"valid", "", "", ""},
		{"unused numeric metadata", "", "", `,"metadata":{"value":1e400}`},
		{"historical_test", "historical_test", `"historical_test":"TestRecordsResult/other",`, ""},
		{"current_test", "current_test", `"current_test":"TestRecordsResult/other",`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			history := packageLog(oldPackage, "fail", eventLine("run", oldPackage, failedCase)+
				caseLog(oldPackage, failedCase+"/old", "fail")+eventLine("fail", oldPackage, failedCase)+
				caseLog(oldPackage, skippedCase, "skip"))
			current := packageLog(newPackage, "pass", eventLine("run", newPackage, failedCase)+
				caseLog(newPackage, failedCase+"/replacement", "pass")+eventLine("pass", newPackage, failedCase)+
				caseLog(newPackage, skippedCase, "pass"))
			args, files := comparisonArgs(t, defaultMap(), current)
			dir := filepath.Dir(files[0])
			writeFixture(t, dir, "baseline.jsonl", history)
			proof := writeFixture(t, dir, "approval.json", `[{
				"baseline_package":"example.org/project/internal/api",
				"baseline_test":"TestRecordsResult",
				"current_package":"example.org/project/internal/api",
				"current_test":"TestRecordsResult",
				"baseline_revision":"`+testBaselineRevision+`",
				"current_revision":"`+testCurrentRevision+`",
				"equivalence":"https://example.org/reviews/retired-assertion",
				"required_current_tests":["TestRecordsResult/replacement"],
				"subtest_replacements":[{`+tc.prefix+replacement+`}]`+tc.metadata+`
			}]`)
			args = append(args, "--replacement-evidence", proof, "--baseline-revision", testBaselineRevision)
			if tc.field == "" {
				rows, _ := invoke(t, 0, args...)
				wantOutcomes(t, rows, "PASS", "passed", "PASS", "passed")
			} else {
				rows, stderr := invoke(t, 2, args...)
				if len(rows) != 0 || !strings.Contains(stderr, "duplicate") || !strings.Contains(stderr, tc.field) {
					t.Fatalf("duplicate nested %s emitted %v / %q", tc.field, rows, stderr)
				}
			}
		})
	}
}

func TestReceiptRequiresReviewedCurrentObservations(t *testing.T) {
	for _, tc := range []struct {
		name, verdict, status string
		code                  int
		second                bool
	}{
		{"filtered parent", "UNKNOWN", "missing-replacement-observation", 2, false},
		{"both reviewed assertions", "PASS", "passed", 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const successor = "TestReadsBothLists"
			events := eventLine("run", newPackage, successor) + caseLog(newPackage, successor+"/one", "pass")
			if tc.second {
				events += caseLog(newPackage, successor+"/two", "pass")
			}
			candidate := packageLog(newPackage, "pass", caseLog(newPackage, failedCase, "pass")+
				events+eventLine("pass", newPackage, successor))
			mappings := []map[string]string{mappingRow(failedCase, newPackage, failedCase), mappingRow(skippedCase, newPackage, successor)}
			args, files := comparisonArgs(t, mappings, candidate)
			approval := writeFixture(t, filepath.Dir(files[0]), "approval.json", `[{
				"baseline_package":"example.org/project/internal/api","baseline_test":"TestReadsApproval",
				"current_package":"example.org/project/internal/api","current_test":"TestReadsBothLists",
				"baseline_revision":"`+testBaselineRevision+`","current_revision":"`+testCurrentRevision+`",
				"equivalence":"https://example.org/reviews/both-lists",
				"required_current_tests":["TestReadsBothLists/one","TestReadsBothLists/two"]
			}]`)
			rows, _ := invoke(t, tc.code, append(args, "--replacement-evidence", approval,
				"--baseline-revision", testBaselineRevision, "--current-revision", testCurrentRevision)...)
			wantOutcomes(t, rows, "PASS", "passed", tc.verdict, tc.status)
			if !tc.second && !reflect.DeepEqual(rows[1]["missing_current_tests"], []any{successor + "/two"}) {
				t.Fatalf("did not identify the missing replacement assertion: %v", rows[1])
			}
		})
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

func TestReceiptDoesNotCreditAnUnchangedRootFromAChildSelector(t *testing.T) {
	child := failedCase + "/one"
	current := packageLog(newPackage, "pass", eventLine("run", newPackage, failedCase)+
		caseLog(newPackage, child, "pass")+eventLine("pass", newPackage, failedCase))
	args, _ := comparisonArgs(t, defaultMap(), current)
	args, records := fixtureRunEvidence(t, args, []string{"go", "test", "-json", "-count=1", "-run", "^" + failedCase + "$/^one$", "./..."})
	rows, _ := invokeRaw(t, 2, withRunEvidence(t, args, records)...)
	wantOutcomes(t, rows, "UNKNOWN", "filtered-current-test", "UNKNOWN", "missing-observation")
}

func TestReceiptRequiresFullSelectionOfEachReviewedSubtree(t *testing.T) {
	const target = "TestSuccessor"
	for _, tc := range []struct {
		name, scope, selector string
		replaces              bool
		want                  string
	}{
		{"moved root", target, "^TestSuccessor$/^group$/^one$", false, "missing-replacement-observation"},
		{"required subtree", target + "/group", "^TestSuccessor$/^group$/^one$", false, "missing-replacement-observation"},
		{"subtest replacement", target + "/group", "^TestSuccessor$/^group$/^one$", true, "missing-historical-subtest"},
		{"full selection", target, "^TestSuccessor$", true, "passed"},
		{"full required subtree", target + "/group", "^TestSuccessor$/^group$", false, "passed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			current := packageLog(otherPackage, "pass", eventLine("run", otherPackage, target)+
				eventLine("run", otherPackage, target+"/group")+caseLog(otherPackage, target+"/group/one", "pass")+
				eventLine("pass", otherPackage, target+"/group")+eventLine("pass", otherPackage, target))
			args, files := comparisonArgs(t, []map[string]string{mappingRow(failedCase, otherPackage, target)}, current)
			dir := filepath.Dir(files[0])
			subtests := ""
			if tc.replaces {
				writeFixture(t, dir, "baseline.jsonl", packageLog(oldPackage, "fail",
					eventLine("run", oldPackage, failedCase)+caseLog(oldPackage, failedCase+"/old", "fail")+
						eventLine("fail", oldPackage, failedCase)+caseLog(oldPackage, skippedCase, "skip")))
				subtests = `,"subtest_replacements":[{"historical_test":"TestRecordsResult/old","current_test":"TestSuccessor/group"}]`
				if tc.want != "passed" {
					tc.scope = target + "/group/one"
				}
			}
			approval := writeFixture(t, dir, "approval.json", `[{
				"baseline_package":"example.org/project/internal/api","baseline_test":"TestRecordsResult",
				"current_package":"example.org/project/internal/api/tests/approvals","current_test":"TestSuccessor",
				"baseline_revision":"`+testBaselineRevision+`","current_revision":"`+testCurrentRevision+`",
				"equivalence":"https://example.org/reviews/successor",
				"required_current_tests":["`+tc.scope+`"]`+subtests+`}]`)
			args = append(args, "--replacement-evidence", approval, "--baseline-revision", testBaselineRevision)
			args, records := fixtureRunEvidence(t, args, []string{"go", "test", "-json", "-count=1", "-run", tc.selector, "./..."})
			rows, _ := invokeRaw(t, 2, withRunEvidence(t, args, records)...)
			verdict := "UNKNOWN"
			if tc.want == "passed" {
				verdict = "PASS"
			}
			wantOutcomes(t, rows, verdict, tc.want, "UNKNOWN", "absent-mapping")
		})
	}
}

func TestReceiptPreservesTerminalEventsWhenRunsDisagree(t *testing.T) {
	child := failedCase + "/child"
	logs := []string{
		passingCandidate(),
		packageLog(newPackage, "pass", eventLine("run", newPackage, failedCase)+
			caseLog(newPackage, child, "skip")+eventLine("pass", newPackage, failedCase)),
		packageLog(newPackage, "fail", caseLog(newPackage, failedCase, "fail")),
	}
	args, files := comparisonArgs(t, defaultMap(), logs...)
	args, records := fixtureRunEvidence(t, args, []string{"go", "test", "-json", "-count=1", "./..."})
	for i := 1; i < len(records); i++ {
		records[i].Args = []string{"go", "test", "-json", "-count=1", "-run", "^" + failedCase + "$", "./..."}
	}
	rows, _ := invokeRaw(t, 2, withRunEvidence(t, args, records)...)
	wantOutcomes(t, rows, "UNKNOWN", "ambiguous-observation", "PASS", "passed")
	events, _ := rows[0]["observed_current_terminals"].([]any)
	want := []struct{ file, test, verdict string }{
		{files[0], failedCase, "PASS"}, {files[1], failedCase, "PASS"},
		{files[1], child, "SKIP"}, {files[2], failedCase, "FAIL"},
	}
	if len(events) != len(want) {
		t.Fatalf("terminal evidence missing from the disagreement: %v", rows[0])
	}
	for i, event := range events {
		got := event.(map[string]any)
		if got["file"] != want[i].file || got["test"] != want[i].test ||
			got["verdict"] != want[i].verdict || got["line"].(float64) <= 0 {
			t.Fatalf("terminal %d = %v, want %+v with a line", i, got, want[i])
		}
	}
}

func TestReceiptAgreesOnCompleteNegativeRuns(t *testing.T) {
	const first, second = failedCase + "/first", failedCase + "/second"
	observed := func(pkg, root, a, b string) string {
		log := eventLine("run", pkg, failedCase) + caseLog(pkg, first, a)
		if b != "" {
			log += caseLog(pkg, second, b)
		}
		return log + eventLine(root, pkg, failedCase)
	}
	for _, tc := range []struct {
		name, root, a, b, otherRoot, otherA, otherB, want, status string
		filtered                                                  bool
	}{
		{"fail agreement", "fail", "fail", "pass", "fail", "fail", "pass", "FAIL", "failed", false},
		{"skip agreement", "skip", "skip", "pass", "skip", "skip", "pass", "SKIP", "skipped", false},
		{"different root terminal", "fail", "fail", "pass", "skip", "skip", "pass", "UNKNOWN", "ambiguous-observation", false},
		{"different child terminal", "fail", "fail", "pass", "fail", "pass", "fail", "UNKNOWN", "ambiguous-observation", false},
		{"omitted child", "fail", "fail", "pass", "fail", "fail", "", "UNKNOWN", "ambiguous-observation", false},
		{"both omit the same child", "fail", "fail", "", "fail", "fail", "", "UNKNOWN", "ambiguous-observation", false},
		{"partial selector", "fail", "fail", "pass", "fail", "fail", "pass", "UNKNOWN", "ambiguous-observation", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			run := func(root, a, b, annotation string) string {
				packageTerminal := "pass"
				if root == "fail" {
					packageTerminal = "fail"
				}
				return packageLog(newPackage, packageTerminal, observed(newPackage, root, a, b)+
					caseLog(newPackage, skippedCase, "pass")+outputEvent(newPackage, annotation))
			}
			args, files := comparisonArgs(t, defaultMap(), run(tc.root, tc.a, tc.b, "first run\n"),
				run(tc.otherRoot, tc.otherA, tc.otherB, "second run\n"))
			baseline := packageLog(oldPackage, "fail", observed(oldPackage, "fail", "fail", "skip")+
				caseLog(oldPackage, skippedCase, "skip"))
			history := writeFixture(t, filepath.Dir(files[0]), "baseline.jsonl", baseline)
			command := []string{"go", "test", "-json", "-count=1", "./..."}
			args, records := fixtureRunEvidence(t, args, command)
			if tc.filtered {
				records[1].Args = []string{"go", "test", "-json", "-count=1", "-skip", "^TestRecordsResult$/^unused$", "./..."}
			}
			exit := 1
			if tc.want == "UNKNOWN" {
				exit = 2
			}
			rows, _ := invokeRaw(t, exit, withRunEvidence(t, args, records)...)
			wantOutcomes(t, rows, tc.want, tc.status, "PASS", "passed")
			if rows[0]["baseline_file"] != history || rows[0]["baseline_package"] != oldPackage ||
				rows[0]["baseline_line"] != float64(10) || rows[0]["baseline_verdict"] != "fail" ||
				!reflect.DeepEqual(rows[0]["current_files"], []any{files[0], files[1]}) {
				t.Fatalf("receipt identities changed: %v", rows[0])
			}
			if tc.want == "UNKNOWN" {
				return
			}
			var want []any
			for _, file := range files {
				want = append(want,
					map[string]any{"test": failedCase, "file": file, "line": float64(10), "verdict": tc.want},
					map[string]any{"test": first, "file": file, "line": float64(5), "verdict": tc.want},
					map[string]any{"test": second, "file": file, "line": float64(8), "verdict": "PASS"})
			}
			if got := rows[0]["observed_current_terminals"]; !reflect.DeepEqual(got, want) {
				t.Fatalf("terminal evidence = %v, want %v", got, want)
			}
		})
	}
}

func TestReceiptRetainsPartialNegativeObservationWithoutCredit(t *testing.T) {
	for _, action := range []string{"fail", "skip"} {
		t.Run(action, func(t *testing.T) {
			verdict := strings.ToUpper(action)
			packageTerminal := "pass"
			if action == "fail" {
				packageTerminal = "fail"
			}
			current := packageLog(newPackage, packageTerminal, caseLog(newPackage, failedCase, action)+
				caseLog(newPackage, skippedCase, "pass"))
			args, files := comparisonArgs(t, defaultMap(), current)
			args, records := fixtureRunEvidence(t, args, []string{
				"go", "test", "-json", "-count=1", "-skip", "^" + failedCase + "$/^unused$", "./...",
			})
			rows, _ := invokeRaw(t, 2, withRunEvidence(t, args, records)...)
			wantOutcomes(t, rows, "UNKNOWN", "filtered-current-test", "PASS", "passed")
			terminals := []any{map[string]any{"test": failedCase, "file": files[0], "line": float64(4), "verdict": verdict}}
			if rows[0]["observed_current_verdict"] != verdict || !reflect.DeepEqual(rows[0]["observed_current_terminals"], terminals) {
				t.Fatalf("the filtered %s lost its observed terminal: %v", action, rows[0])
			}
		})
	}
}

func TestReceiptDoesNotReplaceAChildWithTheCurrentRoot(t *testing.T) {
	const prefix = `[{
		"baseline_package":"example.org/project/internal/api","baseline_test":"TestRecordsResult",
		"current_package":"example.org/project/internal/api","current_test":"TestRecordsResult",
		"baseline_revision":"` + testBaselineRevision + `","current_revision":"` + testCurrentRevision + `",
		"equivalence":"https://example.org/reviews/retired-assertion",
		"subtest_replacements":[{"historical_test":"TestRecordsResult/old","current_test":"TestRecordsResult"}]
	}]`
	args, files := comparisonArgs(t, defaultMap(), passingCandidate())
	dir := filepath.Dir(files[0])
	history := packageLog(oldPackage, "fail", eventLine("run", oldPackage, failedCase)+
		caseLog(oldPackage, failedCase+"/old", "fail")+eventLine("fail", oldPackage, failedCase)+
		caseLog(oldPackage, skippedCase, "skip"))
	writeFixture(t, dir, "baseline.jsonl", history)
	path := writeFixture(t, dir, "root-is-not-child.json", prefix)
	rows, stderr := invoke(t, 2, append(args, "--replacement-evidence", path,
		"--baseline-revision", testBaselineRevision, "--current-revision", testCurrentRevision)...)
	if len(rows) != 0 || !strings.Contains(stderr, "invalid or repeated subtest pair") {
		t.Fatalf("credited a root in place of an old child: %v, %q", rows, stderr)
	}
}

func TestReceiptUsesOneCompleteRenamedRunAlongsideAConsistentPartialRun(t *testing.T) {
	const successor = "TestReadsBothLists"
	run := func(children string) string {
		return packageLog(newPackage, "pass", eventLine("run", newPackage, successor)+children+
			eventLine("pass", newPackage, successor))
	}
	one := caseLog(newPackage, successor+"/one", "pass")
	two := caseLog(newPackage, successor+"/two", "pass")
	mappings := defaultMap()
	mappings[1] = mappingRow(skippedCase, newPackage, successor)
	args, files := comparisonArgs(t, mappings, run(one), run(one+two))
	approval := writeFixture(t, filepath.Dir(files[0]), "approval.json", `[{
		"baseline_package":"example.org/project/internal/api","baseline_test":"TestReadsApproval",
		"current_package":"example.org/project/internal/api","current_test":"TestReadsBothLists",
		"baseline_revision":"`+testBaselineRevision+`","current_revision":"`+testCurrentRevision+`",
		"equivalence":"https://example.org/reviews/both-lists",
		"required_current_tests":["TestReadsBothLists/one","TestReadsBothLists/two"]
	}]`)
	args = append(args, "--replacement-evidence", approval,
		"--baseline-revision", testBaselineRevision, "--current-revision", testCurrentRevision)
	args, records := fixtureRunEvidence(t, args, []string{"go", "test", "-json", "-count=1", "./..."})
	rows, _ := invokeRaw(t, 2, withRunEvidence(t, args, records)...)
	wantOutcomes(t, rows, "UNKNOWN", "missing-observation", "UNKNOWN", "ambiguous-observation")
	if !reflect.DeepEqual(rows[1]["missing_current_tests"], []any{successor + "/two"}) {
		t.Fatalf("did not identify the omitted selected replacement %s/two: %v", successor, rows[1])
	}
	records[0].Args = []string{"go", "test", "-json", "-count=1", "-run", "^TestReadsBothLists$/^one$", "./..."}
	rows, _ = invokeRaw(t, 2, withRunEvidence(t, args, records)...)
	wantOutcomes(t, rows, "UNKNOWN", "missing-observation", "PASS", "passed")
}

func wantCurrentOmission(t *testing.T, row map[string]any, name string, files []string) {
	t.Helper()
	wantFiles := make([]any, len(files))
	for i, file := range files {
		wantFiles[i] = file
	}
	if !reflect.DeepEqual(row["missing_current_tests"], []any{name}) ||
		!reflect.DeepEqual(row["current_files"], wantFiles) {
		t.Fatalf("want omitted %s and evidence from %v, got %v", name, files, row)
	}
}

func TestReceiptDistinguishesSelectedLeafFromExcludedWhenAncestorEnds(t *testing.T) {
	const leaf = "TestGate/leaf"
	const selectsLeaf = "^TestGate$/^leaf$"
	const excludesLeaf = "^TestGate$/^other$"
	passed := packageLog(newPackage, "pass", eventLine("run", newPackage, "TestGate")+
		caseLog(newPackage, leaf, "pass")+eventLine("pass", newPackage, "TestGate"))
	for _, tc := range []struct {
		name, terminal, selector, verdict, status string
		lone                                      bool
	}{
		{"excluded", "skip", excludesLeaf, "PASS", "passed", false},
		{"selected", "skip", selectsLeaf, "UNKNOWN", "ambiguous-observation", false},
		{"excluded-after-parent-pass", "pass", excludesLeaf, "PASS", "passed", false},
		{"selected-missing-after-parent-pass", "pass", selectsLeaf, "UNKNOWN", "ambiguous-observation", false},
		{"lone-selected-ancestor-skip", "skip", selectsLeaf, "UNKNOWN", "missing-start", true},
		{"excluded-after-parent-fail", "fail", excludesLeaf, "PASS", "passed", false},
		{"selected-ancestor-fail", "fail", selectsLeaf, "UNKNOWN", "ambiguous-observation", false},
		{"lone-selected-ancestor-fail", "fail", selectsLeaf, "UNKNOWN", "missing-start", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			packageTerminal := "pass"
			if tc.terminal == "fail" {
				packageTerminal = "fail"
			}
			logs := []string{packageLog(newPackage, packageTerminal, caseLog(newPackage, "TestGate", tc.terminal))}
			if !tc.lone {
				logs = append(logs, passed)
			}
			args, files := comparisonArgs(t, []map[string]string{mappingRow(failedCase, newPackage, leaf)}, logs...)
			approval := writeFixture(t, filepath.Dir(files[0]), "approval.json", `[{
				"baseline_package":"example.org/project/internal/api",
				"baseline_test":"TestRecordsResult",
				"current_package":"example.org/project/internal/api",
				"current_test":"TestGate/leaf",
				"baseline_revision":"`+testBaselineRevision+`",
				"current_revision":"`+testCurrentRevision+`",
				"equivalence":"https://example.org/reviews/gate",
				"required_current_tests":["TestGate/leaf"]
			}]`)
			args = append(args, "--replacement-evidence", approval, "--baseline-revision", testBaselineRevision)
			command := []string{"go", "test", "-json", "-count=1", "-run"}
			args, records := fixtureRunEvidence(t, args, append(slices.Clone(command), selectsLeaf, "."))
			records[0].Args = append(slices.Clone(command), tc.selector, ".")
			rows, _ := invokeRaw(t, 2, withRunEvidence(t, args, records)...)
			wantOutcomes(t, rows, tc.verdict, tc.status, "UNKNOWN", "absent-mapping")
			if tc.verdict == "UNKNOWN" {
				wantCurrentOmission(t, rows[0], leaf, files)
			}
			if (tc.terminal == "skip" || tc.terminal == "fail") && tc.verdict == "UNKNOWN" {
				verdict := strings.ToUpper(tc.terminal)
				want := []any{map[string]any{"test": "TestGate", "verdict": verdict, "file": files[0], "line": float64(4)}}
				if tc.lone {
					if rows[0]["observed_current_verdict"] != verdict {
						t.Fatalf("receipt lost the observed ancestor verdict %s: %v", verdict, rows[0])
					}
				} else {
					want = append(want, map[string]any{"test": leaf, "verdict": "PASS", "file": files[1], "line": float64(5)})
				}
				if !reflect.DeepEqual(rows[0]["observed_current_terminals"], want) {
					t.Fatalf("receipt did not identify the observed terminals: %v", rows[0])
				}
			}
		})
	}
}

func TestReceiptRequiresPassingObservedAncestorsForMappedLeaf(t *testing.T) {
	const root, apparentParent, leaf = "TestGate", "TestGate/group", "TestGate/group/leaf"
	const selector = "^TestGate$/^group$/^leaf$"
	run := func(verdict string) string {
		return eventLine("run", newPackage, root) + caseLog(newPackage, leaf, "pass") + eventLine(verdict, newPackage, root)
	}
	passed := run("pass")
	for _, tc := range []struct {
		name, body, packageAction, observed string
		rootLine, leafLine                  float64
		anotherPass                         bool
	}{
		{"pass", passed, "pass", "", 0, 0, false},
		{"literal slash after disjoint prefix", eventLine("run", newPackage, root) + caseLog(newPackage, apparentParent, "skip") +
			caseLog(newPackage, leaf, "pass") + eventLine("pass", newPackage, root), "pass", "", 0, 0, false},
		{"literal slash before disjoint prefix", eventLine("run", newPackage, root) + caseLog(newPackage, leaf, "pass") +
			caseLog(newPackage, apparentParent, "skip") + eventLine("pass", newPackage, root), "pass", "", 0, 0, false},
		{"fail", run("fail"), "fail", "FAIL", 7, 5, false},
		{"skip", run("skip"), "pass", "SKIP", 7, 5, false},
		{"fail alongside another pass", run("fail"), "fail", "FAIL", 7, 5, true},
		{"skip alongside another pass", run("skip"), "pass", "SKIP", 7, 5, true},
		{"parent reruns after failing", run("fail") + caseLog(newPackage, root, "pass"), "pass", "", 0, 5, false},
		{"parent reruns after skipping", run("skip") + caseLog(newPackage, root, "pass"), "pass", "", 0, 5, false},
		{"enclosing failure after missing inner terminal", eventLine("run", newPackage, root) +
			eventLine("run", newPackage, apparentParent) + caseLog(newPackage, leaf, "pass") +
			eventLine("fail", newPackage, root), "fail", "FAIL", 8, 6, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logs := []string{packageLog(newPackage, tc.packageAction, tc.body)}
			if tc.anotherPass {
				logs = append(logs, packageLog(newPackage, "pass", passed))
			}
			args, files := comparisonArgs(t, []map[string]string{mappingRow(failedCase, newPackage, leaf)}, logs...)
			approval := writeFixture(t, filepath.Dir(files[0]), "approval.json", `[{
				"baseline_package":"example.org/project/internal/api",
				"baseline_test":"TestRecordsResult",
				"current_package":"example.org/project/internal/api",
				"current_test":"TestGate/group/leaf",
				"baseline_revision":"`+testBaselineRevision+`",
				"current_revision":"`+testCurrentRevision+`",
				"equivalence":"https://example.org/reviews/gate",
				"required_current_tests":["TestGate/group/leaf"]
			}]`)
			args = append(args, "--replacement-evidence", approval, "--baseline-revision", testBaselineRevision)
			args, records := fixtureRunEvidence(t, args, []string{"go", "test", "-json", "-count=1", "-run", selector, "."})
			rows, _ := invokeRaw(t, 2, withRunEvidence(t, args, records)...)
			if tc.leafLine == 0 {
				wantOutcomes(t, rows, "PASS", "passed", "UNKNOWN", "absent-mapping")
				return
			}
			wantOutcomes(t, rows, "UNKNOWN", "ambiguous-observation", "UNKNOWN", "absent-mapping")
			var want []any
			if tc.rootLine != 0 {
				want = append(want, map[string]any{"test": root, "verdict": tc.observed, "file": files[0], "line": tc.rootLine})
			}
			want = append(want, map[string]any{"test": leaf, "verdict": "PASS", "file": files[0], "line": tc.leafLine})
			if tc.anotherPass {
				want = append(want, map[string]any{"test": leaf, "verdict": "PASS", "file": files[1], "line": float64(5)})
			} else if tc.observed != "" && rows[0]["observed_current_verdict"] != tc.observed {
				t.Fatalf("receipt lost the enclosing test's %s: %v", tc.observed, rows[0])
			}
			if tc.observed == "" && rows[0]["observed_current_verdict"] != nil {
				t.Fatalf("receipt assigned a verdict to a repeated enclosing test: %v", rows[0])
			}
			if !reflect.DeepEqual(rows[0]["observed_current_terminals"], want) || rows[0]["missing_current_tests"] != nil {
				t.Fatalf("receipt did not distinguish an observed ancestor from a missing leaf: %v", rows[0])
			}
		})
	}
}

func TestReceiptDistinguishesSelectedMissingFromExcludedNativeChild(t *testing.T) {
	const (
		pkg     = "example.test/actualframes"
		missing = "TestSuccessor/group/one"
	)
	full, err := os.ReadFile("testdata/renamed-full.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, fixture, fullSelector, otherSelector, verdict, status string
	}{
		{"excluded", "excluded", "^TestSuccessor$", "^TestSuccessor$/^group$/^two$", "PASS", "passed"},
		{"selected-missing", "selected-missing", "^TestSuccessor$", "^TestSuccessor$/^group$/^(one|two)$", "UNKNOWN", "ambiguous-observation"},
		{"selected-missing-from-broad-run", "selected-missing", "^TestSuccessor$/^group$/^(one|two)$", "^TestSuccessor$", "UNKNOWN", "ambiguous-observation"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			other, err := os.ReadFile("testdata/renamed-" + tc.fixture + ".jsonl")
			if err != nil {
				t.Fatal(err)
			}
			args, files := comparisonArgs(t, []map[string]string{mappingRow(failedCase, pkg, "TestSuccessor")},
				string(full), string(other))
			approval := writeFixture(t, filepath.Dir(files[0]), "approval.json", `[{
				"baseline_package":"example.org/project/internal/api",
				"baseline_test":"TestRecordsResult",
				"current_package":"example.test/actualframes",
				"current_test":"TestSuccessor",
				"baseline_revision":"`+testBaselineRevision+`",
				"current_revision":"`+testCurrentRevision+`",
				"equivalence":"https://example.org/reviews/successor",
				"required_current_tests":["TestSuccessor/group"]
			}]`)
			args = append(args, "--replacement-evidence", approval, "--baseline-revision", testBaselineRevision)
			nativeGo := []string{"go", "test", "-mod=readonly", "-p=1", "-parallel=1", "-tags=testhooks",
				"-count=1", "-json", "-timeout=20m", "-run"}
			args, records := fixtureRunEvidence(t, args, append(slices.Clone(nativeGo), tc.fullSelector, "."))
			records[1].Args = append(slices.Clone(nativeGo), tc.otherSelector, ".")
			rows, _ := invokeRaw(t, 2, withRunEvidence(t, args, records)...)
			wantOutcomes(t, rows, tc.verdict, tc.status, "UNKNOWN", "absent-mapping")
			if tc.verdict == "UNKNOWN" {
				wantCurrentOmission(t, rows[0], missing, files)
			}
		})
	}
}

func TestReceiptUsesCompleteRunBesideAFilteredUnchangedRoot(t *testing.T) {
	one := caseLog(newPackage, failedCase+"/one", "pass")
	old := caseLog(newPackage, failedCase+"/old", "pass")
	start := eventLine("run", newPackage, failedCase)
	end := eventLine("pass", newPackage, failedCase)
	complete := packageLog(newPackage, "pass", start+one+old+end+caseLog(newPackage, skippedCase, "pass"))
	partial := packageLog(newPackage, "pass", start+one+end)
	args, files := comparisonArgs(t, defaultMap(), complete, partial)
	args, records := fixtureRunEvidence(t, args, []string{"go", "test", "-json", "-count=1", "./..."})
	t.Run("excluded", func(t *testing.T) {
		records[1].Args = []string{"go", "test", "-json", "-count=1", "-run", "^TestRecordsResult$/^one$", "./..."}
		rows, _ := invokeRaw(t, 0, withRunEvidence(t, args, records)...)
		wantOutcomes(t, rows, "PASS", "passed", "PASS", "passed")
	})
	t.Run("selected-missing", func(t *testing.T) {
		records[1].Args = []string{"go", "test", "-json", "-count=1", "-run", "^TestRecordsResult$/^(one|old)$", "./..."}
		rows, _ := invokeRaw(t, 2, withRunEvidence(t, args, records)...)
		wantOutcomes(t, rows, "UNKNOWN", "ambiguous-observation", "PASS", "passed")
		wantCurrentOmission(t, rows[0], failedCase+"/old", files)
	})
}

func TestReceiptUsesCompleteRunBesideAFilteredHistoricalChild(t *testing.T) {
	const successor = "TestSuccessor"
	run := func(children string) string {
		return packageLog(newPackage, "pass", eventLine("run", newPackage, successor)+children+
			eventLine("pass", newPackage, successor))
	}
	one := caseLog(newPackage, successor+"/one", "pass")
	old := caseLog(newPackage, successor+"/old", "pass")
	mappings := defaultMap()
	mappings[0] = mappingRow(failedCase, newPackage, successor)
	args, files := comparisonArgs(t, mappings, run(one+old), run(one))
	dir := filepath.Dir(files[0])
	writeFixture(t, dir, "baseline.jsonl", packageLog(oldPackage, "fail", eventLine("run", oldPackage, failedCase)+
		caseLog(oldPackage, failedCase+"/old", "fail")+eventLine("fail", oldPackage, failedCase)+caseLog(oldPackage, skippedCase, "skip")))
	approval := writeFixture(t, dir, "approval.json", `[{
		"baseline_package":"example.org/project/internal/api","baseline_test":"TestRecordsResult",
		"current_package":"example.org/project/internal/api","current_test":"TestSuccessor",
		"baseline_revision":"`+testBaselineRevision+`","current_revision":"`+testCurrentRevision+`",
		"equivalence":"https://example.org/reviews/successor",
		"required_current_tests":["TestSuccessor/one"]
	}]`)
	args = append(args, "--replacement-evidence", approval, "--baseline-revision", testBaselineRevision)
	args, records := fixtureRunEvidence(t, args, []string{"go", "test", "-json", "-count=1", "./..."})
	t.Run("excluded", func(t *testing.T) {
		records[1].Args = []string{"go", "test", "-json", "-count=1", "-run", "^TestSuccessor$/^one$", "./..."}
		rows, _ := invokeRaw(t, 2, withRunEvidence(t, args, records)...)
		wantOutcomes(t, rows, "PASS", "passed", "UNKNOWN", "missing-observation")
	})
	t.Run("selected-missing", func(t *testing.T) {
		records[1].Args = []string{"go", "test", "-json", "-count=1", "-run", "^TestSuccessor$/^(one|old)$", "./..."}
		rows, _ := invokeRaw(t, 2, withRunEvidence(t, args, records)...)
		wantOutcomes(t, rows, "UNKNOWN", "ambiguous-observation", "UNKNOWN", "missing-observation")
		wantCurrentOmission(t, rows[0], successor+"/old", files)
	})
}

func TestReceiptChecksAncestorsInFilteredRun(t *testing.T) {
	const root, parent, leaf = "TestGate", "TestGate/group", "TestGate/group/leaf"
	const completeSelector = "^TestGate$/^group$/^leaf$"
	const filteredSelector = completeSelector + "/^one$"
	run := func(rootAction, leafAction, children, sibling string) string {
		packageAction := "pass"
		if rootAction == "fail" {
			packageAction = "fail"
		}
		return packageLog(newPackage, packageAction, eventLine("run", newPackage, root)+
			eventLine("run", newPackage, parent)+eventLine("run", newPackage, leaf)+children+
			eventLine(leafAction, newPackage, leaf)+eventLine("pass", newPackage, parent)+sibling+
			eventLine(rootAction, newPackage, root))
	}
	one, old := caseLog(newPackage, leaf+"/one", "pass"), caseLog(newPackage, leaf+"/old", "pass")
	complete := run("pass", "pass", one+old, "")
	command := []string{"go", "test", "-json", "-count=1", "-run"}
	for _, tc := range []struct {
		name, rootAction, selector string
		reverse                    bool
	}{
		{"pass", "pass", filteredSelector, false},
		{"fail", "fail", filteredSelector, false},
		{"skip", "skip", filteredSelector, false},
		{"fail first", "fail", filteredSelector, true},
		{"skip first", "skip", filteredSelector, true},
		{"leaf skip before enclosing failure", "fail", "^TestGate$/^(group|sibling)$/^leaf$/^one$", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lone := tc.name == "leaf skip before enclosing failure"
			logs := []string{complete, run(tc.rootAction, "pass", one, "")}
			completeIndex, filteredIndex := 0, 1
			if lone {
				logs = []string{run("fail", "skip", "", caseLog(newPackage, root+"/sibling", "fail"))}
				filteredIndex = 0
			} else if tc.reverse {
				logs[0], logs[1] = logs[1], logs[0]
				completeIndex, filteredIndex = 1, 0
			}
			args, files := comparisonArgs(t, []map[string]string{mappingRow(failedCase, newPackage, leaf)}, logs...)
			dir := filepath.Dir(files[0])
			writeFixture(t, dir, "baseline.jsonl", packageLog(oldPackage, "fail", eventLine("run", oldPackage, failedCase)+
				caseLog(oldPackage, failedCase+"/old", "fail")+eventLine("fail", oldPackage, failedCase)+caseLog(oldPackage, skippedCase, "skip")))
			approval := writeFixture(t, dir, "approval.json", `[{
				"baseline_package":"example.org/project/internal/api","baseline_test":"TestRecordsResult",
				"current_package":"example.org/project/internal/api","current_test":"TestGate/group/leaf",
				"baseline_revision":"`+testBaselineRevision+`","current_revision":"`+testCurrentRevision+`",
				"equivalence":"https://example.org/reviews/gate",
				"required_current_tests":["TestGate/group/leaf"]
			}]`)
			args = append(args, "--replacement-evidence", approval, "--baseline-revision", testBaselineRevision)
			args, records := fixtureRunEvidence(t, args, append(slices.Clone(command), completeSelector, "."))
			records[filteredIndex].Args = append(slices.Clone(command), tc.selector, ".")
			rows, _ := invokeRaw(t, 2, withRunEvidence(t, args, records)...)
			if tc.rootAction == "pass" {
				wantOutcomes(t, rows, "PASS", "passed", "UNKNOWN", "absent-mapping")
				return
			}
			rootTerminal := map[string]any{"test": root, "verdict": strings.ToUpper(tc.rootAction), "file": files[filteredIndex], "line": float64(13)}
			filteredLeaf := map[string]any{"test": leaf, "verdict": "PASS", "file": files[filteredIndex], "line": float64(9)}
			want := []any{rootTerminal, filteredLeaf}
			if lone {
				wantOutcomes(t, rows, "UNKNOWN", "missing-historical-subtest", "UNKNOWN", "absent-mapping")
				filteredLeaf["line"], filteredLeaf["verdict"] = float64(6), "SKIP"
				if rows[0]["observed_current_verdict"] != "SKIP" {
					t.Fatalf("receipt lost the leaf's SKIP: %v", rows[0])
				}
			} else {
				wantOutcomes(t, rows, "UNKNOWN", "ambiguous-observation", "UNKNOWN", "absent-mapping")
				want = append(want, map[string]any{"test": leaf + "/one", "verdict": "PASS", "file": files[filteredIndex], "line": float64(7)})
				file := files[completeIndex]
				completeTerminals := []any{
					map[string]any{"test": leaf, "verdict": "PASS", "file": file, "line": float64(12)},
					map[string]any{"test": leaf + "/old", "verdict": "PASS", "file": file, "line": float64(10)},
					map[string]any{"test": leaf + "/one", "verdict": "PASS", "file": file, "line": float64(7)},
				}
				if tc.reverse {
					want = append(want, completeTerminals...)
				} else {
					want = append(completeTerminals, want...)
				}
			}
			if !reflect.DeepEqual(rows[0]["observed_current_terminals"], want) {
				t.Fatalf("receipt did not retain the exact enclosing and leaf terminals: %v", rows[0])
			}
		})
	}
}

func TestReceiptRejectsUnauthenticatedBytesBeforeDecodingArchive(t *testing.T) {
	path := writeFixture(t, t.TempDir(), "corrupt.tar.gz", "not a gzip file")
	_, _, err := readRunArchive(path, strings.Repeat("a", 64))
	if err == nil || !strings.Contains(err.Error(), "does not match the independently retained SHA-256") {
		t.Fatalf("expected authentication before decoding, got %v", err)
	}
}

func TestReceiptRejectsCustomAuditStream(t *testing.T) {
	var entries []podAudit
	if err := json.Unmarshal([]byte(`[{
		"logName":"projects/example-project/logs/custom",
		"protoPayload":{"methodName":"io.k8s.core.v1.pods.create",
		"authenticationInfo":{"principalEmail":"system:serviceaccount:kube-system:job-controller"},
		"response":{"metadata":{"name":"fixture-pod","namespace":"builds","uid":"fixture-uid"}}}
	}]`), &entries); err != nil {
		t.Fatal(err)
	}
	_, err := receiptRunner.publicationDigest(entries, "projects/example-project/logs/cloudaudit.googleapis.com%2Factivity", "builds", "fixture-pod", testCurrentRevision, testBaselineRevision, func(string) ([]byte, error) {
		t.Fatal("opened an object from a custom audit stream")
		return nil, nil
	})
	if err == nil || !strings.Contains(err.Error(), "Admin Activity") {
		t.Fatalf("expected refusal of custom log stream, got %v", err)
	}
}

func TestReceiptChecksManagedPublication(t *testing.T) {
	const (
		logName     = "projects/example-project/logs/cloudaudit.googleapis.com%2Factivity"
		pod         = "fixture-job-pod"
		startPath   = "gs://example-bucket/in/legion-remote-test/src/start-fixture-run.sh#123"
		body        = "echo runner body\n"
		image       = "@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
		digest      = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
		profile     = `{"containers":[{"command":["boot"],"env":[{"name":"BUILD_IO_BUCKET","value":"example-bucket"},{"name":"RT_REF"},{"name":"RT_RUN"},{"name":"RT_STORE_KEY"},{"name":"RT_START"},{"name":"RT_START_SHA256"}],"image":"example/image` + image + `","name":"test"}]}`
		requestJSON = `[{"name":"suite","package":"./internal/dispatch/api/tests","run":"^TestCase$"}]`
	)
	trusted := reviewedRunner{start: sha([]byte("boot")), body: sha([]byte(body)), image: image, profiles: [2]string{sha([]byte(profile))}}
	type fixture struct {
		entries []podAudit
		start   []byte
	}
	makeFixture := func(t *testing.T, changeCommand func(string) string) fixture {
		t.Helper()
		command := captureCommand(testCurrentRevision, testBaselineRevision, encodeCaptureRequests([]byte(requestJSON)))
		if changeCommand != nil {
			command = changeCommand(command)
		}
		start := []byte("export RT_CMD='" + command + "'\n" + body)
		spec := strings.NewReplacer(
			`"name":"RT_REF"}`, `"name":"RT_REF","value":"`+testCurrentRevision+`"}`,
			`"name":"RT_RUN"}`, `"name":"RT_RUN","value":"fixture-run"}`,
			`"name":"RT_STORE_KEY"}`, `"name":"RT_STORE_KEY","value":"fixture-run"}`,
			`"name":"RT_START"}`, `"name":"RT_START","value":"in/legion-remote-test/src/start-fixture-run.sh#example-bucket=123"}`,
			`"name":"RT_START_SHA256"}`, `"name":"RT_START_SHA256","value":"`+sha(start)+`"}`,
		).Replace(profile)
		var events [2]podAudit
		const metadata = `"metadata":{"name":"fixture-job-pod","namespace":"builds","uid":"fixture-uid",
			"labels":{"legion-remote-test/run":"fixture-run"},
			"ownerReferences":[{"kind":"Job","name":"fixture-job","uid":"fixture-job-uid","controller":true}]}`
		const terminal = `"status":{"phase":"Succeeded","containerStatuses":[{"name":"test","imageID":"example/image` + image + `","restartCount":0,
			"state":{"terminated":{"exitCode":0,"message":"LEGION_REMOTE_TEST_EXIT=0\nLEGION_REMOTE_TEST_MANIFEST_SHA256=` + digest + `\nLEGION_REMOTE_TEST_DISPATCHED=1\n"}}}]}`
		raw := `[
			{"logName":"` + logName + `","protoPayload":{"serviceName":"k8s.io","methodName":"io.k8s.core.v1.pods.create",
				"authenticationInfo":{"principalEmail":"system:serviceaccount:kube-system:job-controller"},
				"response":{` + metadata + `,"spec":` + spec + `}}},
			{"logName":"` + logName + `","protoPayload":{"serviceName":"k8s.io","methodName":"io.k8s.core.v1.pods.delete",
				"authenticationInfo":{"principalEmail":"system:serviceaccount:kube-system:generic-garbage-collector"},
				"response":{` + metadata + `,"spec":` + spec + `,` + terminal + `}}}]`
		if err := json.Unmarshal([]byte(raw), &events); err != nil {
			t.Fatal(err)
		}
		return fixture{events[:], start}
	}
	setSpec := func(change func(string) string, both bool) func(*fixture) {
		return func(input *fixture) {
			input.entries[1].Payload.Pod.Spec = json.RawMessage(change(string(input.entries[1].Payload.Pod.Spec)))
			if both {
				input.entries[0].Payload.Pod.Spec = input.entries[1].Payload.Pod.Spec
			}
		}
	}
	for _, tc := range []struct {
		name, diagnostic string
		mutate           func(*fixture)
		command          func(string) string
	}{
		{name: "accepted"},
		{"custom stream", "Admin Activity", func(f *fixture) { f.entries[0].LogName = "projects/example-project/logs/custom" }, nil},
		{"wrong service", "Admin Activity", func(f *fixture) { f.entries[1].Payload.Service = "compute.googleapis.com" }, nil},
		{"wrong creator", "Job controller", func(f *fixture) { f.entries[0].Payload.Actor.Principal = "unrelated" }, nil},
		{"wrong deleter", "garbage collector", func(f *fixture) { f.entries[1].Payload.Actor.Principal = "unrelated" }, nil},
		{"wrong pod", "requested pod", func(f *fixture) { f.entries[1].Payload.Pod.Metadata.Name = "other-pod" }, nil},
		{"wrong UID", "matching successful", func(f *fixture) { f.entries[1].Payload.Pod.Metadata.UID = "other-uid" }, nil},
		{"wrong owner", "one owning Job", func(f *fixture) { f.entries[1].Payload.Pod.Metadata.Owners[0].UID = "other-job" }, nil},
		{"wrong run", "one managed run", func(f *fixture) { f.entries[1].Payload.Pod.Metadata.Labels["legion-remote-test/run"] = "other-run" }, nil},
		{"wrong command", "start command or image", setSpec(func(s string) string { return strings.Replace(s, `"boot"`, `"other-boot"`, 1) }, false), nil},
		{"wrong profile", "execution profile", setSpec(func(s string) string { return strings.Replace(s, "example-bucket", "other-bucket", 1) }, false), nil},
		{"different terminals", "different managed environment", setSpec(func(s string) string { return strings.Replace(s, testCurrentRevision, testBaselineRevision, 1) }, false), nil},
		{"no generation", "no immutable start object", setSpec(func(s string) string { return strings.Replace(s, "example-bucket=123", "example-bucket=", 1) }, true), nil},
		{"start bytes changed", "admitted SHA-256", func(f *fixture) { f.start = append(f.start, 'x') }, nil},
		{"different start body", "start body", func(f *fixture) {
			previous := sha(f.start)
			f.start = append(f.start, 'x')
			setSpec(func(s string) string { return strings.Replace(s, previous, sha(f.start), 1) }, true)(f)
		}, nil},
		{"different capture", "reviewed receipt capture", nil, func(s string) string { return strings.Replace(s, "python3 -I ", "python3 ", 1) }},
		{"noncanonical arguments", "invalid managed capture arguments", nil, func(s string) string { return s + "=" }},
		{"restarted", "did not publish a capture archive digest", func(f *fixture) { f.entries[1].Payload.Pod.Status.ContainerStatuses[0].RestartCount = 1 }, nil},
		{"wrong image", "did not publish a capture archive digest", func(f *fixture) { f.entries[1].Payload.Pod.Status.ContainerStatuses[0].ImageID = "other-image" }, nil},
		{"invalid terminal", "did not publish a capture archive digest", func(f *fixture) {
			f.entries[1].Payload.Pod.Status.ContainerStatuses[0].State.Terminated.Message = "LEGION_REMOTE_TEST_EXIT=0\n"
		}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input := makeFixture(t, tc.command)
			if tc.mutate != nil {
				tc.mutate(&input)
			}
			got, err := trusted.publicationDigest(input.entries, logName, "builds", pod, testCurrentRevision, testBaselineRevision, func(uri string) ([]byte, error) {
				if uri != startPath {
					t.Fatalf("expected generation-pinned start at %q, got %q", startPath, uri)
				}
				return input.start, nil
			})
			if tc.diagnostic == "" {
				if got != digest || err != nil {
					t.Fatalf("publication returned %q / %v, want %q", got, err, digest)
				}
			} else if got != "" || err == nil || !strings.Contains(err.Error(), tc.diagnostic) {
				t.Fatalf("publication returned %q / %v, want refusal containing %q", got, err, tc.diagnostic)
			}
		})
	}
}

func TestReceiptReadsTheArchiveFailureWithoutAnOptionalLocalCopy(t *testing.T) {
	child := failedCase + "/child"
	failed := packageLog(newPackage, "fail", eventLine("run", newPackage, failedCase)+
		caseLog(newPackage, child, "fail")+eventLine("fail", newPackage, failedCase))
	args, files := comparisonArgs(t, defaultMap(), passingCandidate(), failed)
	args, records := fixtureRunEvidence(t, args, []string{"go", "test", "-json", "-count=1", "./..."})
	records[1].Args = []string{"go", "test", "-json", "-count=1", "-run", "^" + failedCase + "$", "./..."}
	args = withRunEvidence(t, args, records)
	remove := slices.Index(args, files[1]) - 1
	args = slices.Delete(args, remove, remove+2)
	rows, _ := invokeRaw(t, 2, args...)
	wantOutcomes(t, rows, "UNKNOWN", "ambiguous-observation", "PASS", "passed")
	failures, _ := rows[0]["observed_current_failures"].([]any)
	if len(failures) != 2 || !strings.HasSuffix(failures[1].(map[string]any)["file"].(string), "#out/1.jsonl") ||
		failures[1].(map[string]any)["test"] != child || failures[1].(map[string]any)["line"] != float64(5) {
		t.Fatalf("the omitted local copy hid the child failure: %v", rows[0])
	}
}

func TestReceiptRejectsSelfPinnedArchiveOnThePublicCommand(t *testing.T) {
	args, files := comparisonArgs(t, defaultMap(), passingCandidate())
	raw, err := os.ReadFile(args[slices.Index(args, "--baseline")+1])
	if err != nil {
		t.Fatal(err)
	}
	args = append(args, "--baseline-sha256", fmt.Sprintf("%x", sha256.Sum256(raw)))
	args, records := fixtureRunEvidence(t, args, []string{"go", "test", "-json", "-count=1", "./..."})
	args = withRunEvidence(t, args, records)
	index := slices.Index(args, "--current-evidence-publication")
	args = slices.Delete(args, index, index+2)
	var out, stderr bytes.Buffer
	if code := run(args, &out, &stderr); code != 2 || out.Len() != 0 || !strings.Contains(stderr.String(), "authenticated publication") {
		t.Fatalf("self-pinned archive covering %s was accepted: exit %d, output %q, error %q", files[0], code, &out, &stderr)
	}
}

func TestReceiptRequiresTheTopLevelTestToEncloseTheLeaf(t *testing.T) {
	const (
		pkg      = "command-line-arguments"
		leaf     = "TestGate/group/leaf"
		selector = "^TestGate$/^group$/^leaf$|^TestLater$"
	)
	for _, tc := range []struct {
		fixture, verdict, status string
	}{
		{"leaf-after-root-failure.jsonl", "UNKNOWN", "ambiguous-observation"},
		{"leaf-enclosed-by-root.jsonl", "PASS", "passed"},
	} {
		t.Run(tc.fixture, func(t *testing.T) {
			stream, err := os.ReadFile(filepath.Join("testdata", tc.fixture))
			if err != nil {
				t.Fatal(err)
			}
			args, files := comparisonArgs(t, []map[string]string{mappingRow(failedCase, pkg, leaf)}, string(stream))
			approval := writeFixture(t, filepath.Dir(files[0]), "approval.json", `[
				{"baseline_package":"example.org/project/internal/api","baseline_test":"TestRecordsResult",
				 "current_package":"command-line-arguments","current_test":"TestGate/group/leaf",
				 "baseline_revision":"`+testBaselineRevision+`","current_revision":"`+testCurrentRevision+`",
				 "equivalence":"https://example.org/reviews/gate","required_current_tests":["TestGate/group/leaf"]}
			]`)
			args = append(args, "--replacement-evidence", approval, "--baseline-revision", testBaselineRevision)
			args, records := fixtureRunEvidence(t, args, []string{"go", "test", "-json", "-count=1", "-run", selector, "."})
			rows, _ := invokeRaw(t, 2, withRunEvidence(t, args, records)...)
			wantOutcomes(t, rows, tc.verdict, tc.status, "UNKNOWN", "absent-mapping")
			if tc.verdict == "UNKNOWN" {
				want := []any{
					map[string]any{"test": "TestGate", "file": files[0], "line": float64(9), "verdict": "FAIL"},
					map[string]any{"test": "TestGate/group/leaf", "file": files[0], "line": float64(15), "verdict": "PASS"},
				}
				if got := rows[0]["observed_current_terminals"]; !reflect.DeepEqual(got, want) {
					t.Fatalf("terminal evidence = %v, want %v", got, want)
				}
			}
		})
	}
}
