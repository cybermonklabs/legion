//go:build testhooks

package cireconcile

import (
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cistore"
)

// A head whose reconcile pass read failed waits out its backoff, and a verify request for an
// episode marked given up is deleted unread. After ResetForTest, the very next pass reads the
// failed head at once without waiting out the backoff, and the verify loop reads the previously
// given-up head at once. Negative control: no reset, and both wait or are skipped unread.
func TestReconcilerResetForTestReadsAReusedHeadAtOnce(t *testing.T) {
	t.Parallel()
	h := newVerifyHarness(t, verdictAppID)
	advance := h.clockAt(time.Now())

	// 1. A head whose reconcile pass read fails enters headWaits with a backoff of verifyRetry.
	h.listHead()
	h.github.answerStatus(checkRunsPath, http.StatusBadGateway)
	h.pass()
	if line := h.passLine(); number(t, line, "heads_failed") != 1 {
		t.Fatalf("pass after failed read logged %v, want heads_failed = 1", line)
	}

	// 2. A second head's verify request meets a permanent 404 failure and is marked gaveUp.
	verifyPull := head(77)
	verifyRunsPath := runsOf(verifyPull)
	verifyRun := runAt(verifyPull, 7701, "ci-ok", "completed", "success", "2026-11-22T00:05:00Z")
	h.github.setCheckRuns(gitHubRepository, verifyPull.sha, verifyRun)
	h.post("check_run", webhookFor("check_run", verifyRun, verifyPull.number), "verify-reset-1")
	request := h.waitForRequestOf(verifyPull.sha, 0)

	js, err := h.bus.Conn.JetStream()
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	kv, err := js.KeyValue(bus.CIStateBucket)
	if err != nil {
		t.Fatalf("bind the CI bucket: %v", err)
	}
	requestKey := "verify." + cistore.Key(request.Head.Owner, request.Head.Repo, request.Head.Number, request.Head.SHA)
	asked, err := kv.Get(requestKey)
	if err != nil {
		t.Fatalf("read the verify request: %v", err)
	}

	h.github.answerStatus(verifyRunsPath, http.StatusNotFound)
	h.verifyPass()
	if lines := h.lines(verifyGaveUp); len(lines) != 1 {
		t.Fatalf("verify read answered 404 logged %d give-ups, want 1", len(lines))
	}

	// Restore GitHub answers for both heads, rewrite the same-episode verify request, and reset
	// the reconciler without advancing the fake clock past verifyRetry.
	h.github.answerStatus(checkRunsPath, 0)
	h.github.setCheckRuns(gitHubRepository, headSHA, checkRun(1, "ci-ok", "completed", "success", otherApp, "2026-11-22T00:06:00Z"))
	h.github.answerStatus(verifyRunsPath, 0)

	rewritten, err := kv.Put(requestKey, asked.Value())
	if err != nil {
		t.Fatalf("rewrite the verify request: %v", err)
	}
	h.waitForRequestOf(verifyPull.sha, rewritten-1)

	if err := h.reconciler.ResetForTest(h.ctx); err != nil {
		t.Fatalf("ResetForTest: %v", err)
	}
	advance(time.Second)

	beforePass := h.github.count()
	h.pass()
	if asked := h.github.sincePath(beforePass, checkRunsPath); len(asked) == 0 {
		t.Errorf("pass after ResetForTest did not read the previously failed head at once (pass line: %v)", h.passLine())
	}

	beforeVerify := h.github.count()
	h.verifyPass()
	if asked := h.github.sincePath(beforeVerify, verifyRunsPath); len(asked) == 0 {
		t.Errorf("verify pass after ResetForTest did not read the previously given-up head at once")
	}
}
