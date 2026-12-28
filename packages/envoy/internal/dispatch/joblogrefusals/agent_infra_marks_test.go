package joblogrefusals

import (
	"errors"
	"os"
	"strings"
	"testing"
	"time"
)

// The logs testdata/agent-infra-marks-*.txt are what theorem-labs/agent-infra's own marks
// library (.github/scripts/github-rate-refusal.sh) and its count step (seed.yaml root's last two
// steps) printed, at agent-infra pull request 20942, framed as Actions frames a job's log; each
// .receipt beside a log is the receipt its count step gave. The generator is e2e-gen.sh, named in
// that pull request. These tests read the producer's output with this reader, so a change on
// either side that breaks the contract between them fails here.

// agentInfraLog answers Scan of testdata/agent-infra-marks-<name>.txt and the receipt its count
// step gave.
func agentInfraLog(t *testing.T, name string) ([]Record, string, error) {
	t.Helper()
	log, err := os.Open("testdata/agent-infra-marks-" + name + ".txt")
	if err != nil {
		t.Fatal(err)
	}
	defer log.Close()
	records, scanErr := Scan(log)
	receipt, err := os.ReadFile("testdata/agent-infra-marks-" + name + ".receipt")
	if err != nil {
		t.Fatal(err)
	}
	return records, strings.TrimSpace(string(receipt)), scanErr
}

// A job whose gh read GitHub refused at the installation's limit, and whose App mint GitHub
// answered 429 before the retry it took, holds two records: each with the class and the
// credential its mark names and GitHub's whole request ID, refused when its first print came. The
// copies the count step printed from the marks file add no record, and its receipt, 2 whole,
// covers the log.
func TestAgentInfrasMarksOfTwoRefusalsAreTwoRecordsItsReceiptCovers(t *testing.T) {
	records, receipt, err := agentInfraLog(t, "refused")
	if err != nil {
		t.Fatalf("Scan answered %v", err)
	}
	want := []Record{
		{Class: "primary", Credential: "actions-job-token", Request: "1445:121DD8:F80C44:2C543C7:6B284D79",
			Identity: IdentityRequest, RefusedAt: time.Date(2026, 12, 28, 10, 0, 5, 506500, time.UTC), Line: 5},
		{Class: "secondary", Credential: "app-key:repo-settings-github-app-key", Request: "0C3E:2A1F:9B77D1:A13F0E:6B28A011",
			Identity: IdentityRequest, RefusedAt: time.Date(2026, 12, 28, 10, 0, 11, 1114300, time.UTC), Line: 11},
	}
	if len(records) != len(want) {
		t.Fatalf("Scan answered %d records %+v, want %d", len(records), records, len(want))
	}
	for i, w := range want {
		if got := records[i]; got != w {
			t.Errorf("record %d is %+v, want %+v", i, got, w)
		}
	}
	if receipt != "2 whole" {
		t.Errorf("the count step's receipt is %q, want %q", receipt, "2 whole")
	}
	if err := receiptGap(&receipt, len(records)); err != nil {
		t.Errorf("receiptGap(%q, %d) answered %v, want nil", receipt, len(records), err)
	}
}

// A job whose scripts GitHub refused nothing holds no record, and its receipt, 0 whole, covers the
// log: the count step's own script, which names the marks and the loss token, is no print.
func TestAgentInfrasCleanJobHoldsNoRecordAndAWholeReceipt(t *testing.T) {
	records, receipt, err := agentInfraLog(t, "clean")
	if err != nil {
		t.Fatalf("Scan answered %v", err)
	}
	if len(records) != 0 {
		t.Errorf("Scan answered %+v, want no record", records)
	}
	if receipt != "0 whole" {
		t.Errorf("the count step's receipt is %q, want %q", receipt, "0 whole")
	}
	if err := receiptGap(&receipt, len(records)); err != nil {
		t.Errorf("receiptGap(%q, 0) answered %v, want nil", receipt, err)
	}
}

// A job whose marks file could not keep a mark says so: the library's loss token and the count
// step's make Scan answer ErrMarksLost, the refusal the log still names stays a record, and the
// receipt, 0 lost, is a gap.
func TestAgentInfrasLostMarkIsErrMarksLostAndALostReceipt(t *testing.T) {
	records, receipt, err := agentInfraLog(t, "lost")
	if !errors.Is(err, ErrMarksLost) {
		t.Fatalf("Scan answered %v, want ErrMarksLost", err)
	}
	if len(records) != 1 || records[0].Request != "1445:121DD8:F80C44:2C543C7:6B284D79" || records[0].Class != "primary" {
		t.Errorf("Scan answered %+v, want the one primary refusal of request 1445:121DD8:F80C44:2C543C7:6B284D79", records)
	}
	if receipt != "0 lost" {
		t.Errorf("the count step's receipt is %q, want %q", receipt, "0 lost")
	}
	if err := receiptGap(&receipt, len(records)); err == nil {
		t.Errorf("receiptGap(%q, %d) answered nil, want the lost receipt's gap", receipt, len(records))
	}
}
