package delivery

import (
	"strings"
	"testing"
)

// A pass stop met in the interior scan of the notification stream ends the pass: the pass reads
// no page of a proved prefix after it. Here the interior's object read is the request past the
// pass's budget. The control: with requests to spare, the next pass reads the interior's object,
// whose answer the intake has not applied when the prefix is checked, so the prefix waits; the
// pass after it, once the intake has caught up, reads the same prefix.
func TestAnInteriorPassStopReadsNoPrefixPage(t *testing.T) {
	t.Parallel()
	r := newStepFRig(t, stepFExpiredTTL)
	prefix := r.missedRun(73001, "pass-stop-prefix")
	retained := r.publish(stepFPush("pass-stop-retained"))
	interior := r.missedRun(73002, "pass-stop-interior")
	r.receipt(prefix)
	tail := r.receipt(interior)
	r.waitExpired()
	if state := r.stream(); state.FirstSeq != retained {
		t.Fatalf("the stream's first message is %d, want the retained push %d between the lost prefix and the lost interior copy", state.FirstSeq, retained)
	}
	_, stop := r.start()
	defer stop()
	r.awaitAckFloor(tail)
	if held, _ := r.debts(); held != 2 {
		t.Fatalf("the intake committed %d receipt debts, want the prefix's and the interior's", held)
	}
	const scanLine = `"msg":"dispatch ci loss recovery: scan"`
	r.step.ReadsPerPass = 2
	r.pass(r.stream().Now)
	if got := r.paths(); len(got) != 0 {
		t.Fatalf("a pass of 2 requests, spent on the interior's lookup and mint, read %v", got)
	}
	if strings.Contains(r.stepLogs.String(), scanLine) {
		t.Fatalf("after the interior's pass stop the pass read a prefix page:\n%s", r.stepLogs.String())
	}
	r.step.ReadsPerPass = 0
	r.pass(r.stream().Now)
	r.pass(r.stream().Now)
	if !strings.Contains(r.stepLogs.String(), scanLine) {
		t.Fatalf("control: a pass with requests to spare read no prefix page:\n%s", r.stepLogs.String())
	}
}
