//go:build natslive

package store_test

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/fanout/store"
)

// A starting Dispatch answers a project's membership 503 VISIBILITY_NOT_READY with Retry-After: 1
// for up to 2 s, an answer that states no visibility. Partition 0's authority pass reads such a
// project again once Retry-After has passed, within the pass's own time, and takes the answer that
// follows: one such 503, then Dispatch's answer, gives the pass the project's line.
func TestAPassReadsAProjectAgainAfterVisibilityNotReady(t *testing.T) {
	w := startWorld(t)
	owner, _, _ := w.acquire(t, 0, config(0, holderA))
	cipher := startCipher(t, "P01")
	cipher.dispatch.answer("P01", "acme/pub")
	cipher.records.Set("P01", "public", 5)
	a := authorityWriter(t, owner, cipher, store.AuthorityConfig{}, "P01")
	cipher.records.NotReady("P01", 1)
	_, lines := w.visibilityPass(t, "the pass whose first read of P01 Dispatch answered not ready", a)
	requireVisibility(t, "the pass whose first read of P01 Dispatch answered not ready", lines, "P01", "public at 5")
	if n := cipher.records.Requests("P01"); n != 2 {
		t.Fatalf("the pass read P01's visibility %d times, want twice: the not-ready answer and Dispatch's", n)
	}
}

// Two VISIBILITY_NOT_READY answers in a row fail the project's read as any failed read does: the
// pass's line of it names no visibility, and the line written before stands, so the next pass that
// reads Dispatch's answer names it as before.
func TestTwoVisibilityNotReadyAnswersGiveNoLineAndTheWrittenLineStands(t *testing.T) {
	w := startWorld(t)
	owner, _, _ := w.acquire(t, 0, config(0, holderA))
	cipher := startCipher(t, "P01")
	cipher.dispatch.answer("P01", "acme/pub")
	cipher.records.Set("P01", "public", 5)
	a := authorityWriter(t, owner, cipher, store.AuthorityConfig{}, "P01")
	_, lines := w.visibilityPass(t, "pass 1", a)
	requireVisibility(t, "pass 1", lines, "P01", "public at 5")
	cipher.records.NotReady("P01", 2)
	before := cipher.records.Requests("P01")
	_, lines = w.visibilityPass(t, "pass 2, P01 answered not ready twice", a)
	requireVisibility(t, "pass 2, P01 answered not ready twice", lines, "P01", "none")
	if n := cipher.records.Requests("P01") - before; n != 2 {
		t.Fatalf("pass 2 read P01's visibility %d times, want twice: one read and one read again", n)
	}
	_, lines = w.visibilityPass(t, "pass 3", a)
	requireVisibility(t, "pass 3", lines, "P01", "public at 5")
}

// A read again after VISIBILITY_NOT_READY is made only where Retry-After ends before the pass is
// due: with passes every half second, a Retry-After of 1 s would take the pass past its due time,
// so the read fails as any failed read does, with no read again, and the pass names no line of the
// project.
func TestNoReadAgainAfterVisibilityNotReadyCrossesThePassesDueTime(t *testing.T) {
	w := startWorld(t)
	owner, _, _ := w.acquire(t, 0, config(0, holderA))
	cipher := startCipher(t, "P01")
	cipher.dispatch.answer("P01", "acme/pub")
	cipher.records.Set("P01", "public", 5)
	a := authorityWriter(t, owner, cipher, store.AuthorityConfig{PassEvery: 500 * time.Millisecond}, "P01")
	cipher.records.NotReady("P01", 1)
	_, lines := w.visibilityPass(t, "the pass due again in half a second", a)
	requireVisibility(t, "the pass due again in half a second", lines, "P01", "none")
	if n := cipher.records.Requests("P01"); n != 1 {
		t.Fatalf("the pass read P01's visibility %d times, want once: a read again would cross its due time", n)
	}
}
