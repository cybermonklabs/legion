package cievents

import (
	"encoding/json"
	"testing"
)

// The last two steps of a theorem-labs/agent-infra job that marks refusals (pull request 20942), as
// GitHub's workflow_job delivery names them: the count step, then the receipt step whose name
// GitHub expanded from the count step's output. The receipts are the ones agent-infra's count step
// gave for a job with two refusals, a clean job and a job that lost a mark
// (joblogrefusals/testdata/agent-infra-marks-*.receipt). owesLog downloads the log of a passing
// job only where its receipt counts a refusal or is not whole.
func TestAgentInfrasReceiptStepDecidesTheDownloadOfAPassingJob(t *testing.T) {
	steps := func(receiptConclusion, receipt string) json.RawMessage {
		raw, err := json.Marshal([]stepRun{
			{Name: "Set up job", Conclusion: "success"},
			{Name: "Run bash .github/scripts/ctx-move.sh read", Conclusion: "success"},
			{Name: "Count the GitHub rate refusals this job's scripts marked", Conclusion: "success"},
			{Name: "github-rate-refusals " + receipt, Conclusion: receiptConclusion},
			{Name: "Complete job", Conclusion: "success"},
		})
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	for _, c := range []struct {
		receipt  string
		owed     bool
		download bool
	}{
		{"2 whole", true, true},
		{"0 whole", false, false},
		{"0 lost", true, true},
		{"unknown", true, true},
	} {
		owed, download, receipt := owesLog("success", steps("success", c.receipt))
		if owed != c.owed || download != c.download || receipt != c.receipt {
			t.Errorf("owesLog(success, receipt step %q) = %v, %v, %q; want %v, %v, %q",
				c.receipt, owed, download, receipt, c.owed, c.download, c.receipt)
		}
	}
}
