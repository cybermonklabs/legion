//go:build testhooks

package docs

import (
	"context"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

func TestEachFaultFailsItsCase(t *testing.T) {
	if os.Getenv("PART7_FAULT") != "" {
		t.Skip("this is the process of one fault")
	}
	slots := make(chan struct{}, 4)
	for _, row := range [][2]string{
		{"the-limit-stands-only-in-the-timer", "TestAtMostFourSettlementsRunHoweverTheyStart"},
		{"a-settlement-without-a-slot-holds-up-writes", "TestASettlementWithoutAPlaceHoldsUpNoWriteOfItsIssue"},
		{"the-stop-passes-the-limit-by", "TestAStoppingProcessSettlesFourAtATimeAndLeavesTheRestToTheNext"},
		{"the-stop-drops-what-is-left", "TestAStoppingProcessSettlesFourAtATimeAndLeavesTheRestToTheNext"},
		{"a-slot-is-kept-before-10-s", "TestABusyIssueLeavesPlacesForTheSettlementsOfOthers"},
		{"one-owner-keeps-several-slots", "TestABusyIssueLeavesPlacesForTheSettlementsOfOthers"},
		{"an-overtaken-settlement-loses-its-place", "TestAnOvertakenSettlementLeavesItsPlaceToTheDocumentsNextOne"},
		{"an-overtaken-settlement-loses-its-place", "TestADocumentWrittenEveryThreeSecondsOnABusyIssueIsSettled"},
		{"settlements-wait-outside-the-8", "TestSettlementsAndWritesTogetherWaitForOtherProcessesOnEightConnections"},
		{"a-close-waits-without-limit", "TestAnIssuesCloseWaitsThreeSecondsInAllForItsSettlements"},
		{"the-closing-step-waits-with-a-connection", "TestAClosingDocumentWaitsForItsSettlementWithoutAConnectionAndHoldsUpNoOtherIssue"},
		{"the-closing-step-holds-up-other-issues", "TestAClosingDocumentWaitsForItsSettlementWithoutAConnectionAndHoldsUpNoOtherIssue"},
		{"a-stop-counts-as-a-failure", "TestASettlementStoppedBeforeItsChangeLeavesTheDocumentOpen"},
		{"a-stop-counts-as-a-failure", "TestASettlementThatNeedsFiveTimesTheLimitEndsAtItsFourthTry"},
		{"the-same-time-each-try", "TestEachProcessGivesTheNextTryMoreTime"},
		{"the-same-time-each-try", "TestASettlementThatNeedsFiveTimesTheLimitEndsAtItsFourthTry"},
		{"the-count-is-lost-with-the-process", "TestEachProcessGivesTheNextTryMoreTime"},
		{"it-tries-again-after-2-s", "TestASettlementThatNeedsFiveTimesTheLimitEndsAtItsFourthTry"},
		{"an-edit-brings-the-next-try-forward", "TestASettlementThatNeedsFiveTimesTheLimitEndsAtItsFourthTry"},
		{"a-stopped-try-forgets-the-first-edit", "TestASettlementThatNeedsFiveTimesTheLimitEndsAtItsFourthTry"},
		{"a-stop-counts-only-where-a-row-stands", "TestAStopIsCountedWhileTheDocumentsEditsWaitToBeStored"},
		{"the-deadline-holds-after-a-change", "TestASettlementPastTheLimitAfterItsChangeStoresItsVersion"},
		{"the-deadline-holds-in-the-last-write", "TestASettlementPastTheLimitInItsLastWriteStoresItsVersion"},
		{"the-5-s-stop-holds-after-a-change", "TestASettlementPastTheLimitAfterItsChangeStoresItsVersion"},
		{"the-5-s-stop-holds-in-the-last-write", "TestASettlementPastTheLimitInItsLastWriteStoresItsVersion"},
		{"the-deadline-does-not-grow", "TestTheDeadlineOfASettlementGrowsWithItsDocument"},
		{"an-edit-is-acknowledged-before-it-is-stored", "TestADocumentWhoseDatabaseStopsAnsweringLoadsAgainWithEachEditOnce"},
		{"the-document-stays-open-after-the-second-limit", "TestADocumentWhoseDatabaseStopsAnsweringLoadsAgainWithEachEditOnce"},
		{"a-settlement-waits-right-behind-the-running-one", "TestASettlementThatNeedsFiveTimesTheLimitEndsAtItsFourthTry"},
		{"a-page-that-leaves-brings-the-next-try-forward", "TestASettlementThatNeedsFiveTimesTheLimitEndsAtItsFourthTry"},
		{"an-edit-ends-a-try-after-a-stop", "TestEachProcessGivesTheNextTryMoreTime"},
		{"an-error-keeps-the-old-time-of-the-first-edit", "TestAnErrorAfterAStoppedTryKeepsItsTwoSeconds"},
		{"a-close-lets-writes-go-first", "TestAnIssuesCloseDoesNotWaitToTryTheLock"},
		{"a-close-whose-wait-is-spent-tries-nothing", "TestACloseWhoseWaitIsSpentSettlesWhatIsFree"},
		{"no-longest-wait", "TestADocumentTypedInWithoutAPauseGetsAVersionEachMinute"},
		{"an-edit-ends-the-settlement", "TestADocumentTypedInWithoutAPauseGetsAVersionEachMinute"},
	} {
		t.Run(row[0]+"/"+row[1], func(t *testing.T) {
			t.Parallel()
			slots <- struct{}{}
			defer func() { <-slots }()
			ctx, cancel := context.WithTimeout(context.Background(), 6*time.Minute)
			defer cancel()
			child := exec.CommandContext(ctx, os.Args[0], "-test.run=^"+row[1]+"$", "-test.v", "-test.count=1", "-test.timeout=5m")
			child.Env = append(os.Environ(), "PART7_FAULT="+row[0], "TEST_TOTAL_SHARDS=")
			out, err := child.CombinedOutput()
			var kept []string
			for line := range strings.Lines(string(out)) {
				if (strings.Contains(line, "_test.go:") && !strings.Contains(line, "cloned from")) || strings.Contains(line, "--- FAIL") || strings.HasPrefix(line, "panic") {
					kept = append(kept, strings.TrimRight(line, "\n"))
				}
			}
			if len(kept) > 12 {
				kept = kept[:12]
			}
			if err == nil {
				t.Errorf("FAULT NOT CAUGHT: %s passes with %s", row[1], row[0])
				return
			}
			t.Logf("FAULT CAUGHT (%v):\n%s", err, strings.Join(kept, "\n"))
		})
	}
}
