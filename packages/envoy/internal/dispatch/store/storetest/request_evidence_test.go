//go:build testhooks

package storetest

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

const functionEvidenceChildEnv = "STORETEST_FUNCTION_EVIDENCE_CHILD"

func evidenceChild(t *testing.T, test, directory string, env ...string) (passed bool, exits int, output string) {
	t.Helper()
	stdout, stderr, err := testwait.RunChild(t, os.Args[0], indexCheckChildTimeout, "^"+test+"$", append(env, evidenceVariable+"="+directory)...)
	if exited := (*exec.ExitError)(nil); errors.As(err, &exited) {
		exits = exited.ExitCode()
	} else if err != nil {
		t.Fatalf("run the child: %v", err)
	}
	return strings.Contains(stdout, "--- PASS: "+test+" ("), exits, stdout + stderr
}

func readEvidenceFile(t *testing.T, directory, name string) indexEvidence {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(directory, "*", "*.json"))
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 1 || filepath.Base(files[0]) != name {
		t.Fatalf("the process wrote %q, want one %s in a directory of its own", files, name)
	}
	for path, want := range map[string]os.FileMode{filepath.Dir(files[0]): 0o700, files[0]: 0o600} {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if got := info.Mode().Perm(); got != want {
			t.Errorf("%s has the mode %o, want %o: it holds arguments", path, got, want)
		}
	}
	text, err := os.ReadFile(files[0])
	if err != nil {
		t.Fatal(err)
	}
	var evidence indexEvidence
	if err := json.Unmarshal(text, &evidence); err != nil {
		t.Fatalf("read the evidence: %v", err)
	}
	return evidence
}

func TestAProcessWritesTheEvidenceOfItsJudgementWhereItIsAskedTo(t *testing.T) {
	t.Parallel()
	pool := Open(t).Pool
	requirePolicyOn(t, pool, "issues")
	requireJudgedProcesses(t, pool)
	directory := t.TempDir()

	passed, exits, output := evidenceChild(t, "TestAProcessEndsWithOneWhereARequestLosesAnIndexChild", directory, indexCheckChildEnv+"="+lostIssueControl)

	if !passed || exits != 1 {
		t.Fatalf("the child ended with %d, its test passed: %t, want a pass and the 1 of its lost index:\n%s", exits, passed, output)
	}
	evidence := readEvidenceFile(t, directory, "process.json")
	if evidence.Judged != processEnd || evidence.Error != "" || evidence.Calibration.Mode != calibrationMode || len(evidence.Calibration.Proved) == 0 {
		t.Errorf("the evidence is of %q, error %q, calibrated by %+v, want the end of the process with its controls", evidence.Judged, evidence.Error, evidence.Calibration)
	}
	if evidence.Rows["issues"] < seededRows || len(evidence.OneRow) == 0 || evidence.Settings["plan_cache_mode"] != "force_generic_plan" {
		t.Errorf("the evidence holds %d rows of issues, %d tables of one row and the settings %v, want all three", evidence.Rows["issues"], len(evidence.OneRow), evidence.Settings)
	}
	if len(evidence.Statements) != 1 {
		t.Fatalf("the evidence holds %d statements, want the one that the child sent", len(evidence.Statements))
	}
	statement := evidence.Statements[0]
	if statement.SQL != controlStatements(t)[lostIssueControl] || statement.Role != "dispatch_app" || !slices.Equal(statement.Routes, []string{sendingRoute}) ||
		!strings.Contains(statement.Place, "store.SendRequestStatementForTest (testhooks.go:") {
		t.Errorf("the evidence holds %q as %s on %q at %q, want the whole text with its role, route and production sender", statement.SQL, statement.Role, statement.Routes, statement.Place)
	}
	for role, plans := range map[string][]planEvidence{"owner": statement.OwnerPlans, "request": statement.RequestPlans} {
		if len(plans) != 2 || plans[0].Bitmaps != "off" || plans[1].Bitmaps != "on" {
			t.Fatalf("the evidence holds %d plans of the %s, want one without bitmap scans and one with them", len(plans), role)
		}
		var read []struct{ Plan planNode }
		if err := json.Unmarshal(plans[0].Plan, &read); err != nil || len(read) != 1 {
			t.Fatalf("read the plan of the %s: %v:\n%s", role, err, plans[0].Plan)
		}
		searches := map[string][]indexSearch{}
		read[0].Plan.search("", "", nil, searches)
		byKey := slices.ContainsFunc(searches["issues"], func(s indexSearch) bool { return slices.Contains(s.columns, "key") })
		if byKey != (role == "owner") {
			t.Errorf("the plan of the %s searches issues by key: %t, want the owner's alone to:\n%s", role, byKey, plans[0].Plan)
		}
	}
	if !slices.ContainsFunc(evidence.Faults, func(f faultEvidence) bool {
		return f.Table == "issues" && slices.Contains(f.Without, "key") && slices.Equal(f.Statements, []int{0})
	}) {
		t.Errorf("the evidence holds the faults %+v, want the lost key of the statement", evidence.Faults)
	}
}

func TestAProcessFailsWhereItCannotWriteTheEvidenceThatItIsAskedFor(t *testing.T) {
	t.Parallel()
	pool := Open(t).Pool
	requirePolicyOn(t, pool, "issues")
	file := filepath.Join(t.TempDir(), "a file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, child := range []struct {
		test, env        string
		passes, atTheEnd bool
	}{
		{test: "TestAProcessEndsWithOneWhereARequestLosesAnIndexChild", env: indexCheckChildEnv + "=" + keptIssueControl, passes: true, atTheEnd: true},
		{test: "TestTheEvidenceOfAFunctionChild", env: functionEvidenceChildEnv + "=1"},
	} {
		t.Run(child.test, func(t *testing.T) {
			t.Parallel()
			if child.atTheEnd {
				requireJudgedProcesses(t, pool)
			}
			passed, exits, output := evidenceChild(t, child.test, file, child.env)
			if passed != child.passes || exits != 1 || !strings.Contains(output, "make the directory of the evidence that "+evidenceVariable+" asks for") {
				t.Errorf("the child ended with %d, its test passed: %t, want 1 and %t for the evidence alone:\n%s", exits, passed, child.passes, output)
			}
		})
	}
}

func TestTheEvidenceOfAFunctionHoldsItsArgumentsAndReads(t *testing.T) {
	t.Parallel()
	SkipWithoutDatabase(t)
	directory := t.TempDir()

	p0 := time.Now()
	passed, exits, output := evidenceChild(t, "TestTheEvidenceOfAFunctionChild", directory, functionEvidenceChildEnv+"=1")
	probeSince("evidence child", p0)
	t.Logf("PROBE child output:\n%s", output)
	if !passed || exits != 0 {
		t.Fatalf("the child ended with %d, its test passed: %t, want a pass and 0:\n%s", exits, passed, output)
	}

	evidence := readEvidenceFile(t, directory, "test-1.json")
	at := slices.IndexFunc(evidence.Statements, func(s statementEvidence) bool { return slices.Equal(s.OwnerFunctions, []string{"arch_beside_one_row"}) })
	if at < 0 {
		t.Fatalf("the evidence holds no call of arch_beside_one_row: %+v", evidence.Statements)
	}
	statement := evidence.Statements[at]
	if len(statement.Arguments) != 1 || statement.Arguments[0].Type != "string" || statement.Arguments[0].Value != searchedWord {
		t.Errorf("the evidence holds the arguments %+v, want the one of the call", statement.Arguments)
	}
	for table, oneRow := range map[string]bool{"issues": false, "key_fill_control": true} {
		if !slices.ContainsFunc(statement.CallReads, func(r readEvidence) bool {
			return r.Table == table && r.WholeScans+r.IndexScans > 0 && (r.OneRow != "") == oneRow
		}) {
			t.Errorf("the evidence holds the reads %+v, want one of %s, one row by its schema: %t", statement.CallReads, table, oneRow)
		}
	}
}

func TestTheEvidenceOfAFunctionChild(t *testing.T) {
	if os.Getenv(functionEvidenceChildEnv) == "" {
		t.Skip(functionEvidenceChildEnv + " is not set: this test is the child of TestTheEvidenceOfAFunctionHoldsItsArgumentsAndReads")
	}
	p0 := time.Now()
	sent := sentOwnerRunControls(t)
	probeSince("evidence child sentOwnerRunControls", p0)
	p0 = time.Now()
	sent.LostIndexes(t, issuesToSearch, ownerRunControls)
	probeSince("evidence child LostIndexes", p0)
}
