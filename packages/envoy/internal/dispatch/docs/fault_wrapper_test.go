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
		{"a-stopped-try-forgets-the-first-edit", "TestAStoppedDocumentGetsItsNextTryInAMinuteAlsoWhileAPersonTypes"},
		{"an-error-keeps-the-old-time-of-the-first-edit", "TestAnErrorBeforeTheLockOfALateSettlementKeepsItsTwoSeconds"},
		{"none", "TestASettlementThatNeedsFiveTimesTheLimitEndsAtItsFourthTry"},
		{"none", "TestAnErrorAfterAStoppedTryKeepsItsTwoSeconds"},
		{"none", "TestASettlementStoppedBeforeItsChangeLeavesTheDocumentOpen"},
		{"none", "TestAnEditDuringTheSettleDelayStartsTheDelayAgain"},
		{"none", "TestAnErrorBeforeTheLockOfALateSettlementKeepsItsTwoSeconds"},
		{"none", "TestAStoppedDocumentGetsItsNextTryInAMinuteAlsoWhileAPersonTypes"},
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
			if len(kept) == 0 {
				lines := strings.Split(string(out), "\n")
				kept = append(kept, lines[max(0, len(lines)-40):]...)
			}
			if row[0] == "none" {
				for line := range strings.Lines(string(out)) {
					if strings.HasPrefix(line, "docs: ") {
						kept = append(kept, strings.TrimRight(line, "\n"))
					}
				}
				t.Logf("WITHOUT A FAULT (%v):\n%s", err, strings.Join(kept, "\n"))
				return
			}
			if !strings.Contains(string(out), "--- FAIL") && !strings.Contains(string(out), "panic:") {
				t.Errorf("FAULT NOT CAUGHT, NO TEST FAILED (%v): %s with %s", err, row[1], row[0])
				return
			}
			if err == nil {
				t.Errorf("FAULT NOT CAUGHT: %s passes with %s", row[1], row[0])
				return
			}
			t.Logf("FAULT CAUGHT (%v):\n%s", err, strings.Join(kept, "\n"))
		})
	}
}
