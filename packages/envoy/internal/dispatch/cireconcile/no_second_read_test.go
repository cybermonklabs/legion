package cireconcile

import (
	"context"
	"encoding/json"
	"sync"
	"testing"

	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cistore"
)

// A head's read request put again while Dispatch reads the head is deleted after the answer only
// where the answer's boundary, the evidence sequence read before the read, is at or above its seq.
// A redelivery of the head's run puts it again with no new change, at a seq the boundary covers:
// the answer deletes it with the one it listed, and the next three listings read nothing more of
// the head. A new run of the head puts it again for a change committed during the read, at a seq
// past the boundary: it survives the answer and is read once more, as does one that replaces a
// covered request between the writer's read of it and its delete. A renewal held until a newer
// one landed writes nothing over it. A reader's request, which holds no seq, put again after the
// listing survives the answer too.
func TestARequestPutAgainDuringItsReadCostsNoSecondRead(t *testing.T) {
	t.Parallel()
	build := fullRun(gitHubRepository, headSHA, 1, "build", "completed", "success", "2026-11-05T02:00:00Z")
	head := cievidence.Head{Owner: gitHubOwner, Repo: gitHubName, SHA: headSHA}
	setUp := func(t *testing.T) *harness {
		h := newEvidenceHarness(t, evidenceBucket())
		h.grant("statuses", "actions")
		h.github.setRepository(gitHubRepository, gitHubRepository, repositoryID)
		h.github.setCheckRuns(gitHubRepository, headSHA, build)
		h.post("check_run", webhookBody("check_run", build), "d1")
		return h
	}

	t.Run("a renewal the boundary covers", func(t *testing.T) {
		t.Parallel()
		h := setUp(t)
		listed := h.askRevision(head)
		var renewed uint64
		h.afterBoundary(func() {
			h.post("check_run", webhookBody("check_run", build), "d1-redelivered")
			renewed = h.askRevision(head)
		})
		advance := h.clockAt(harnessStart)
		h.verifyPass()
		if renewed <= listed {
			t.Fatalf("the redelivery during the read left the request at %d, want it put again past the listed %d", renewed, listed)
		}
		if h.asked(head) {
			t.Error("the request the redelivery put again during the read outlived the answer that covers it")
		}
		for range 3 {
			advance(ReadRequestInterval)
			h.verifyPass()
		}
		if lines := h.answeredLines(head); len(lines) != 1 {
			t.Fatalf("the head was read %d times, want one read: %v", len(lines), lines)
		}
	})

	t.Run("a renewal past the boundary", func(t *testing.T) {
		t.Parallel()
		h := setUp(t)
		test := fullRun(gitHubRepository, headSHA, 2, "test", "queued", "", "2026-11-05T02:01:00Z")
		h.afterBoundary(func() { h.post("check_run", webhookBody("check_run", test), "d2") })
		advance := h.clockAt(harnessStart)
		h.verifyPass()
		if !h.asked(head) {
			t.Fatal("the answer deleted the request a change committed during the read put again past its boundary")
		}
		h.github.setCheckRuns(gitHubRepository, headSHA, build, test)
		for range 3 {
			advance(ReadRequestInterval)
			h.verifyPass()
		}
		if lines := h.answeredLines(head); len(lines) != 2 || h.asked(head) {
			t.Fatalf("the head was read %d times and still asks %t, want the request past the boundary read once more and then gone: %v",
				len(lines), h.asked(head), lines)
		}
	})

	t.Run("a covered request replaced past the boundary before the delete", func(t *testing.T) {
		t.Parallel()
		h := setUp(t)
		failed := fullRun(gitHubRepository, headSHA, 1, "build", "completed", "failure", "2026-11-05T02:00:00Z")
		// The writer's second delete of the request is the one after it read the redelivery's
		// covered request; a differing completion, which owes a read past the answer, replaces that
		// request before the delete is sent.
		h.hookAskWrites(head, func(op string, n int) {
			if op == "delete" && n == 2 {
				h.post("check_run", webhookBody("check_run", failed), "d2")
			}
		})
		h.afterBoundary(func() { h.post("check_run", webhookBody("check_run", build), "d1-redelivered") })
		advance := h.clockAt(harnessStart)
		h.verifyPass()
		if !h.asked(head) {
			t.Fatal("the answer deleted the request that replaced a covered one past its boundary before the delete")
		}
		for range 3 {
			advance(ReadRequestInterval)
			h.verifyPass()
		}
		if lines := h.answeredLines(head); len(lines) != 2 || h.asked(head) {
			t.Fatalf("the head was read %d times and still asks %t, want the replacing request read once more and then gone: %v",
				len(lines), h.asked(head), lines)
		}
	})

	t.Run("a renewal paused at an older seq", func(t *testing.T) {
		t.Parallel()
		h := setUp(t)
		failed := fullRun(gitHubRepository, headSHA, 1, "build", "completed", "failure", "2026-11-05T02:00:00Z")
		test := fullRun(gitHubRepository, headSHA, 3, "test", "queued", "", "2026-11-05T02:01:00Z")
		// The answer leaves the run's differing completions unresolved, so it renews the request
		// at its own sequence; that renewal is held until a new run's change has renewed it later.
		var newer uint64
		h.hookAskWrites(head, func(op string, n int) {
			if op == "update" && n == 1 {
				h.post("check_run", webhookBody("check_run", test), "d3")
				newer = h.mustEvidenceOf(head).Seq
			}
		})
		h.afterBoundary(func() { h.post("check_run", webhookBody("check_run", failed), "d2") })
		h.clockAt(harnessStart)
		h.verifyPass()
		if request := h.storedRequest(head); newer == 0 || request.Seq != newer {
			t.Fatalf("the request after the paused renewal is %+v, want the newer one at %d", request, newer)
		}
	})

	t.Run("a reader's request put again after the listing", func(t *testing.T) {
		t.Parallel()
		h := newEvidenceHarness(t, evidenceBucket())
		h.grant("statuses", "actions")
		h.github.setRepository(gitHubRepository, gitHubRepository, repositoryID)
		h.github.setCheckRuns(gitHubRepository, headSHA, build)
		h.askRead(head)
		h.afterBoundary(func() {
			h.deleteRequest(head)
			h.askRead(head)
		})
		advance := h.clockAt(harnessStart)
		h.verifyPass()
		if !h.asked(head) {
			t.Fatal("the answer deleted a reader's request put again after its listing")
		}
		for range 3 {
			advance(ReadRequestInterval)
			h.verifyPass()
		}
		if lines := h.answeredLines(head); len(lines) != 2 || h.asked(head) {
			t.Fatalf("the head was read %d times and still asks %t, want the reader's request read once more and then gone: %v",
				len(lines), h.asked(head), lines)
		}
	})
}

// askHooks is the CI state bucket's jetstream handle with the test's hand on the writes of one
// read request's key: before runs ahead of each update and each delete of the key, given which of
// its kind it is, counted from 1.
type askHooks struct {
	jetstream.KeyValue
	key    string
	before func(op string, n int)
	mu     sync.Mutex
	counts map[string]int
}

func (k *askHooks) hand(key, op string) {
	if key != k.key {
		return
	}
	k.mu.Lock()
	k.counts[op]++
	n := k.counts[op]
	k.mu.Unlock()
	k.before(op, n)
}

func (k *askHooks) Update(ctx context.Context, key string, value []byte, revision uint64) (uint64, error) {
	k.hand(key, "update")
	return k.KeyValue.Update(ctx, key, value, revision)
}

func (k *askHooks) Delete(ctx context.Context, key string, opts ...jetstream.KVDeleteOpt) error {
	k.hand(key, "delete")
	return k.KeyValue.Delete(ctx, key, opts...)
}

// hookAskWrites makes every writer the Reconciler binds from now on write the CI state bucket
// through askHooks of head's read request.
func (h *harness) hookAskWrites(head cievidence.Head, before func(op string, n int)) {
	h.t.Helper()
	base, err := bus.OpenKeyValue(h.ctx, h.bus.Connection(), h.bus.JS(), bus.CIStateBucket)
	if err != nil {
		h.t.Fatalf("open the CI bucket: %v", err)
	}
	hooks := &askHooks{KeyValue: base.WatchHandle(), key: cievidence.AskKey(head), before: before, counts: map[string]int{}}
	state := cistore.WithWriterStateBucket(bus.NewKeyValue(base.Legacy(), hooks, base.Streams()))
	h.reconciler.Open = h.openWriterWith(h.ciClock.Now, []cistore.WriterOption{state})
}

// storedRequest is head's read request of the contract as the CI bucket holds it.
func (h *harness) storedRequest(head cievidence.Head) cievidence.ReadRequest {
	h.t.Helper()
	entry, err := h.ci.Get(cievidence.AskKey(head))
	if err != nil {
		h.t.Fatalf("read the request of %s: %v", head, err)
	}
	var request cievidence.ReadRequest
	if err := json.Unmarshal(entry.Value(), &request); err != nil {
		h.t.Fatalf("decode the request of %s: %v", head, err)
	}
	return request
}

// deleteRequest deletes head's read request of the contract, as a reader that asks again does.
func (h *harness) deleteRequest(head cievidence.Head) {
	h.t.Helper()
	if err := h.ci.Delete(cievidence.AskKey(head)); err != nil {
		h.t.Fatalf("delete the request of %s: %v", head, err)
	}
}
