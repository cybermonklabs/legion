//go:build testhooks

package checks_test

import (
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/checks"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/checkkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues/issuekit"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
)

func TestTheCheckRowsAgreeWithDeployProgram(t *testing.T) {
	t.Parallel()
	holdStringCheckRows(t, storetest.Open(t), "deploys_program_check", "program", delivery.DeployProgramForTest.MatchString,
		"", "a", "-", "0", "qa-2", strings.Repeat("a", 64), strings.Repeat("a", 65), "Qa", "qa_2", "qa/2", "qa\n")
}

func TestTheCheckRowsAgreeWithDeployInput(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	generations := []storetest.CheckRow{{Name: "null", Values: map[string]any{"generation": nil}, Go: true}}
	for _, generation := range []int64{math.MinInt64, -1, 0, 1, 2, math.MaxInt64} {
		generations = append(generations, storetest.CheckRow{Name: strconv.FormatInt(generation, 10), Values: map[string]any{"generation": generation}, Go: delivery.ValidDeployGenerationForTest(generation)})
	}
	storetest.HoldCheckRows(t, db, "deploys_generation_check", generations)
	digest := strings.Repeat("a", 64)
	holdStringCheckRows(t, db, "deploys_image_digest_check", "image_digest", delivery.DeployImageDigestForTest.MatchString,
		"sha256:"+digest, "sha256:"+digest[1:], "sha256:"+digest+"a", "sha256:"+strings.ToUpper(digest), "sha512:"+digest, digest, "", "sha256:"+digest+"\n")
	holdStringCheckRows(t, db, "deploys_config_fingerprint_check", "config_fingerprint", delivery.ValidDeployFingerprintForTest,
		"", " ", "a", strings.Repeat("a", delivery.DeployFingerprintMaxForTest), strings.Repeat("a", delivery.DeployFingerprintMaxForTest+1),
		strings.Repeat("é", delivery.DeployFingerprintMaxForTest), strings.Repeat("é", delivery.DeployFingerprintMaxForTest+1))
}

func TestTheCheckRowsAgreeWithTheDeliveryModes(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	for _, check := range []string{"comment_mentions_delivery_check", "comment_deliveries_delivery_check", "message_deliveries_delivery_check"} {
		holdStringCheckRows(t, db, check, "delivery", listenerwire.IsDeliveryMode, "btw", "aside", "steer", "", "Btw", "normal")
	}
}

func TestTheCheckRowsAgreeWithValidMessageUrgency(t *testing.T) {
	t.Parallel()
	holdStringCheckRows(t, storetest.Open(t), "message_deliveries_urgency_check", "urgency", conversationkit.ValidMessageUrgencyForTest,
		slices.Concat(pmdoc.AskUrgencyChoices, []string{"", "Low", "medium"})...)
}

func TestTheCheckRowsAgreeWithParseIssuePriority(t *testing.T) {
	t.Parallel()
	rows := make([]storetest.CheckRow, 0, 7)
	for _, value := range []int{-1, 0, 1, 2, 3, 4} {
		raw := strconv.Itoa(value)
		_, _, err := issuekit.ParseIssuePriorityForTest(json.RawMessage(raw))
		rows = append(rows, storetest.CheckRow{Name: raw, Values: map[string]any{"priority": value}, Go: err == nil})
	}
	_, _, err := issuekit.ParseIssuePriorityForTest(json.RawMessage("null"))
	rows = append(rows, storetest.CheckRow{Name: "null", Values: map[string]any{"priority": nil}, Go: err == nil})
	storetest.HoldCheckRows(t, storetest.Open(t), "issues_priority_check", rows)
}

func TestTheCheckRowsAgreeWithCheckResultInput(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	valid := checkkit.CheckResultInputForTest{Check: "done", Commit: apitest.HeadCommit, Verdict: "fail"}
	holdStringCheckRows(t, db, "check_results_verdict_check", "verdict", func(value string) bool {
		input := valid
		input.Verdict = value
		return checkkit.CheckResultInputRefusalForTest(input) == nil
	}, "pass", "fail", "", "Pass", "could_not_run")
	for _, column := range []string{"failed", "skipped", "excluded"} {
		var rows []storetest.CheckRow
		for _, value := range []int{-1, 0, 1, 2147483647} {
			input := valid
			switch column {
			case "failed":
				input.Failed = value
			case "skipped":
				input.Skipped = value
			case "excluded":
				input.Excluded = value
			}
			rows = append(rows, storetest.CheckRow{Name: strconv.Itoa(value), Values: map[string]any{column: value}, Go: checkkit.CheckResultInputRefusalForTest(input) == nil})
		}
		storetest.HoldCheckRows(t, db, "check_results_"+column+"_check", rows)
	}
	var rows []storetest.CheckRow
	for _, verdict := range []string{"pass", "fail"} {
		for _, counts := range [][3]int{{0, 0, 0}, {1, 0, 0}, {0, 1, 0}, {0, 0, 1}} {
			input := valid
			input.Verdict, input.Failed, input.Skipped, input.Excluded = verdict, counts[0], counts[1], counts[2]
			rows = append(rows, storetest.CheckRow{
				Name:   fmt.Sprintf("%s failed=%d skipped=%d excluded=%d", verdict, counts[0], counts[1], counts[2]),
				Values: map[string]any{"verdict": verdict, "failed": counts[0], "skipped": counts[1], "excluded": counts[2]},
				Go:     checkkit.CheckResultInputRefusalForTest(input) == nil,
			})
		}
	}
	storetest.HoldCheckRows(t, db, "check_results_check", rows)
	holdStringCheckRows(t, db, "check_results_request_id_check", "request_id", func(value string) bool {
		input := valid
		input.RequestID = value
		return checkkit.CheckResultInputRefusalForTest(input) == nil
	}, "", "step/run-1", "delivery/outbox:42", "job/1", "step/", "step/run 1", "Step/run-1",
		"step/"+strings.Repeat("a", 128), "step/"+strings.Repeat("a", 129))
	yes, no := true, false
	rows = nil
	for _, verdict := range []string{"pass", "fail"} {
		for _, ran := range []*bool{nil, &yes, &no} {
			input := valid
			input.Verdict, input.Ran = verdict, ran
			name, stored := verdict+" ran=null", any(nil)
			if ran != nil {
				name, stored = fmt.Sprintf("%s ran=%t", verdict, *ran), *ran
			}
			rows = append(rows, storetest.CheckRow{Name: name, Values: map[string]any{"verdict": verdict, "ran": stored}, Go: checkkit.CheckResultInputRefusalForTest(input) == nil})
		}
	}
	storetest.HoldCheckRows(t, db, "check_results_ran_check", rows)
}

func TestTheCheckRowsAgreeWithValidSpecCheckResultInput(t *testing.T) {
	t.Parallel()
	holdStringCheckRows(t, storetest.Open(t), "spec_check_results_verdict_check", "verdict", func(verdict string) bool {
		input := checks.SpecCheckResultInputForTest{Check: "done", Commit: apitest.HeadCommit, Verdict: verdict}
		return checks.ValidSpecCheckResultInputForTest(input) == nil
	}, "pass", "fail", "could_not_run", "", "Pass", "skipped")
}

func holdStringCheckRows(t *testing.T, db *store.Store, check, column string, accepts func(string) bool, values ...string) {
	t.Helper()
	storetest.HoldCheckRows(t, db, check, storetest.StringCheckRows(column, accepts, values...))
}
