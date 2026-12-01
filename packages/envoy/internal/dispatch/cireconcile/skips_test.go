package cireconcile

import (
	"testing"
)

// No bucket yet, no pass: a pass that runs before the listener has made envoy_ci_state binds no
// writer, says so and reads GitHub nothing -- there is nowhere to put what it would read, nor any
// record to ask about -- and leaves the unread head unread, so the pass after the listener has made
// the bucket records the head and settles it.
//
// Each pass binds once and keeps nothing: the bus dials a replacement when nats.go gives up on
// a connection, and a writer held from an earlier pass would write through the connection it
// gave up on, so every later pass would read GitHub in full and record nothing until a restart.
func TestNoBucketYetNoPass(t *testing.T) {
	t.Parallel()
	h := newHarnessBeforeTheListener(t, reviewerAppID)
	h.listHead()
	h.github.setCheckRuns(gitHubRepository, headSHA,
		checkRun(1, "ci-ok", "completed", "success", otherApp, "2026-11-05T03:01:00Z"),
	)
	// A pass runs on the test's own goroutine, so a plain count is read and written by one.
	binds := 0
	bind := h.reconciler.Open
	h.reconciler.Open = func() (Writer, error) {
		binds++
		return bind()
	}

	h.pass()

	if bound := h.lines("ci reconcile pass bound no CI record writer"); len(bound) != 1 {
		t.Fatalf("the pass logged %d lines saying it bound no writer, want one:\n%s", len(bound), h.logs.String())
	}
	if lines := h.lines("ci reconcile pass"); len(lines) != 0 {
		t.Fatalf("a pass that bound no writer logged a pass line: %v", lines)
	}
	if sent := h.github.count(); sent != 0 {
		t.Fatalf("a pass that bound no writer sent GitHub %d requests: %+v", sent, h.github.received())
	}
	if binds != 1 {
		t.Fatalf("the pass called Open %d times, want once", binds)
	}
	if read := h.ciReadSHA(gitHubRepository, 7); read != "" {
		t.Fatalf("a pass that bound no writer stamped the head read at %s", read)
	}

	// The listener boots and the bucket arrives with it, on its own clock: its store makes the
	// bucket here on a fixture's connection (startListener), as `envoy-infra buckets` makes a
	// deployment's before its listener starts.
	h.startListener()
	settlements := h.subscribe()

	h.pass()

	settled := h.settlement(settlements, "after the listener made the bucket")
	if settled.SHA != headSHA || settled.Passed.Count != 1 {
		t.Fatalf("settlement = %+v, want the head settled on its one passing check", settled)
	}
	state, _, ok := h.record()
	if !ok {
		t.Fatal("the head has no record after the pass that bound the writer")
	}
	if _, held := state.Checks["ci-ok"]; !held {
		t.Fatalf("the record holds %+v, want ci-ok", state.Checks)
	}

	h.pass()

	if binds != 3 {
		t.Fatalf("Open was called %d times over three passes, want once a pass: a pass that kept the writer it bound would write through a connection the client may have replaced", binds)
	}
}
