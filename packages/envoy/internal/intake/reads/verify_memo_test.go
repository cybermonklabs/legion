//go:build unix

package reads_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/intake/reads"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAVerifyFailureMemoDoesNotCrossARecreatedStream(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		status  int
		running bool
	}{
		{name: "transient failure", status: http.StatusBadGateway},
		{name: "permanent give-up", status: http.StatusNotFound},
		{name: "running-suite hold", running: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, 1000)
			head := rigHead("widgets", 1)
			r.setMemoHead(head, row.status, row.running)
			old := r.writeMemoVerify(head, 1)
			r.reads.Pass(r.ctx)
			whole := 0
			if row.running {
				whole = 1
			}
			r.requireMemoCalls(head, 1, whole, whole)
			if row.status == http.StatusNotFound {
				r.requireMemoRequestGone(head)
			} else {
				r.requireMemoUnanswered(old)
			}

			// Rebind only the real writer and its request watch, never the Reads instance or its
			// clock. The new bucket repeats the request's head, episode and exact revision.
			r.recreateMemoBucket()
			r.github.AnswerStatus(runPathOf(head), 0)
			fresh := r.writeMemoVerify(head, old.Episode)
			if fresh.Head != old.Head || fresh.Episode != old.Episode || fresh.Revision != old.Revision || fresh.Stream == old.Stream {
				t.Fatalf("the recreated request did not repeat its identity on a different stream: old %+v, new %+v", old, fresh)
			}
			r.reads.Pass(r.ctx)
			r.requireMemoCalls(head, 2, whole+1, whole+1)
			if !row.running {
				r.requireMemoAnswered(fresh)
				return
			}
			r.requireMemoUnanswered(fresh)

			// A running suite still holds the new stream's request, but its rewritten revision
			// must be answered immediately once GitHub has completed that suite.
			r.github.SetCheckSuites(head.Owner, head.Repo, head.SHA)
			refreshed := r.writeMemoVerify(head, fresh.Episode)
			r.reads.Pass(r.ctx)
			r.requireMemoCalls(head, 3, 3, 3)
			r.requireMemoAnswered(refreshed)
		})
	}
}

func TestAVerifyFailureMemoPreservesSameStreamRetryRules(t *testing.T) {
	t.Parallel()
	t.Run("transient backoff survives rewritten revisions and stays capped", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, 1000)
		head := rigHead("widgets", 1)
		r.setMemoHead(head, http.StatusBadGateway, false)
		request := r.writeMemoVerify(head, 1)
		r.reads.Pass(r.ctx)
		r.requireMemoCalls(head, 1, 0, 0)
		r.requireMemoUnanswered(request)
		for index, delay := range []time.Duration{time.Minute, 2 * time.Minute, 4 * time.Minute, 8 * time.Minute, 8 * time.Minute} {
			failedAt := r.clock.Now()
			previous := request
			request = r.writeMemoVerify(head, previous.Episode)
			if request.Stream != previous.Stream || request.Revision <= previous.Revision {
				t.Fatalf("the rewrite did not keep its stream and advance its revision: old %+v, new %+v", previous, request)
			}
			r.reads.Pass(r.ctx)
			r.requireMemoCalls(head, index+1, 0, 0)
			r.requireMemoUnanswered(request)
			r.clock.Set(failedAt.Add(delay - time.Millisecond))
			r.reads.Pass(r.ctx)
			r.requireMemoCalls(head, index+1, 0, 0)
			r.requireMemoUnanswered(request)
			if index == 4 {
				r.github.AnswerStatus(runPathOf(head), 0)
			}
			r.clock.Set(failedAt.Add(delay))
			r.reads.Pass(r.ctx)
			if index == 4 {
				r.requireMemoCalls(head, 6, 1, 1)
				r.requireMemoAnswered(request)
			} else {
				r.requireMemoCalls(head, index+2, 0, 0)
				r.requireMemoUnanswered(request)
			}
		}
	})

	for _, row := range []struct {
		name      string
		status    int
		running   bool
		rewrite   bool
		episode   uint64
		immediate bool
	}{
		{name: "transient failure resets for a new episode", status: http.StatusBadGateway, rewrite: true, episode: 2, immediate: true},
		{name: "permanent give-up survives a rewritten revision", status: http.StatusNotFound, rewrite: true, episode: 1},
		{name: "permanent give-up resets for a new episode", status: http.StatusNotFound, rewrite: true, episode: 2, immediate: true},
		{name: "running-suite hold waits on the same revision", running: true, episode: 1},
		{name: "running-suite hold refreshes for a rewritten revision", running: true, rewrite: true, episode: 1, immediate: true},
		{name: "running-suite hold resets for a new episode", running: true, rewrite: true, episode: 2, immediate: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, 1000)
			head := rigHead("widgets", 1)
			r.setMemoHead(head, row.status, row.running)
			request := r.writeMemoVerify(head, 1)
			started := r.clock.Now()
			r.reads.Pass(r.ctx)
			whole := 0
			if row.running {
				whole = 1
			}
			r.requireMemoCalls(head, 1, whole, whole)
			if row.status == http.StatusNotFound {
				r.requireMemoRequestGone(head)
			} else {
				r.requireMemoUnanswered(request)
			}
			r.github.AnswerStatus(runPathOf(head), 0)
			r.github.SetCheckSuites(head.Owner, head.Repo, head.SHA)
			if row.rewrite {
				previous := request
				request = r.writeMemoVerify(head, row.episode)
				if request.Stream != previous.Stream || request.Revision <= previous.Revision {
					t.Fatalf("the rewrite did not keep its stream and advance its revision: old %+v, new %+v", previous, request)
				}
			}
			r.reads.Pass(r.ctx)
			if row.immediate {
				r.requireMemoCalls(head, 2, whole+1, whole+1)
				r.requireMemoAnswered(request)
				return
			}
			r.requireMemoCalls(head, 1, whole, whole)
			if row.status == http.StatusNotFound {
				r.requireMemoRequestGone(head)
				return
			}
			r.requireMemoUnanswered(request)
			r.clock.Set(started.Add(time.Minute - time.Millisecond))
			r.reads.Pass(r.ctx)
			r.requireMemoCalls(head, 1, whole, whole)
			r.requireMemoUnanswered(request)
			r.clock.Set(started.Add(time.Minute))
			r.reads.Pass(r.ctx)
			r.requireMemoCalls(head, 2, whole+1, whole+1)
			r.requireMemoAnswered(request)
		})
	}

	for _, status := range []int{http.StatusBadGateway, http.StatusNotFound} {
		t.Run("ordinary read remains head-scoped after "+http.StatusText(status), func(t *testing.T) {
			t.Parallel()
			r := newRig(t, 1000)
			head := rigHead("widgets", 1)
			r.setMemoHead(head, status, false)
			r.writeRead(head)
			r.reads.Pass(r.ctx)
			r.requireMemoCalls(head, 1, 0, 0)
			if pending := r.readPending(head); pending != (status == http.StatusBadGateway) {
				t.Fatalf("ordinary read pending after %d = %v", status, pending)
			}
			if status == http.StatusBadGateway {
				r.clock.Advance(time.Minute)
				r.reads.Pass(r.ctx)
				r.requireMemoCalls(head, 2, 0, 0)
				if !r.readPending(head) {
					t.Fatal("the ordinary read was deleted after a second transient failure")
				}
			}
			// Ordinary read requests carry neither stream nor episode. A new bucket must not
			// reset their head's two-minute retry delay or permanent give-up.
			r.recreateMemoBucket()
			r.github.AnswerStatus(runPathOf(head), 0)
			r.writeRead(head)
			r.clock.Advance(time.Minute)
			r.reads.Pass(r.ctx)
			if status == http.StatusNotFound {
				r.requireMemoCalls(head, 1, 0, 0)
			} else {
				r.requireMemoCalls(head, 2, 0, 0)
				if !r.readPending(head) {
					t.Fatal("the ordinary read did not preserve its head's two-minute backoff")
				}
				r.clock.Advance(time.Minute)
				r.reads.Pass(r.ctx)
				r.requireMemoCalls(head, 3, 1, 1)
			}
			if r.readPending(head) {
				t.Fatal("the ordinary read request remained after its retry or remembered give-up")
			}
		})
	}
}

func (r *rig) setMemoHead(head contracts.CIHead, status int, running bool) {
	r.t.Helper()
	r.github.SetCheckRuns(head.Owner, head.Repo, head.SHA,
		checkRun(1, "ci-ok", "completed", "success", otherApp, "2026-11-22T00:05:00Z"))
	r.github.AnswerStatus(runPathOf(head), status)
	if running {
		suite := checkSuite(901, "in_progress", "", actionsApp, "2026-11-22T00:05:01Z")
		suite["latest_check_runs_count"] = float64(1)
		r.github.SetCheckSuites(head.Owner, head.Repo, head.SHA, suite)
	}
}

func (r *rig) writeMemoVerify(head contracts.CIHead, episode uint64) contracts.CIVerifyRequest {
	r.t.Helper()
	value, err := json.Marshal(map[string]any{
		"kind": "verify", "owner": head.Owner, "repo": head.Repo, "number": head.Number, "sha": head.SHA, "generation": episode,
	})
	if err != nil {
		r.t.Fatal(err)
	}
	revision, err := r.ci.Put(verifyRequestKey(head), value)
	if err != nil {
		r.t.Fatalf("write the verify request: %v", err)
	}
	// Read the server's stream identity independently of the request watch, so an old watch
	// cannot make a repeated revision appear to belong to the recreated stream.
	info, err := r.js.StreamInfo("KV_" + bus.CIStateBucket)
	if err != nil {
		r.t.Fatalf("read the CI stream identity: %v", err)
	}
	want := contracts.CIVerifyRequest{Head: head, Revision: revision, Episode: episode, Stream: info.Created.UnixNano()}
	testwait.Until(r.t, "the exact verify request listed on its stream", func() ([]contracts.CIVerifyRequest, bool) {
		writer, err := r.open()
		if err != nil {
			return nil, false
		}
		requests, err := writer.VerifyRequests(r.ctx)
		if err != nil {
			return nil, false
		}
		for _, request := range requests {
			if request == want {
				return requests, true
			}
		}
		return requests, false
	})
	return want
}

func (r *rig) recreateMemoBucket() {
	r.t.Helper()
	if err := r.js.DeleteKeyValue(bus.CIStateBucket); err != nil {
		r.t.Fatalf("delete the CI bucket: %v", err)
	}
	testnats.RecreateKeyValue(r.t, r.js, &nats.KeyValueConfig{
		Bucket: bus.CIStateBucket, Storage: nats.FileStorage, Replicas: 1, TTL: 7 * 24 * time.Hour,
	})
	ci, err := bus.OpenKeyValue(testwait.Context(r.t), r.conn, r.js, bus.CIStateBucket)
	if err != nil {
		r.t.Fatalf("bind the recreated CI bucket: %v", err)
	}
	r.ci = ci
	watch := cistore.NewVerifyWatch(logging.New("writer"))
	r.t.Cleanup(func() { watch.End(testnats.Context(r.t)) })
	r.open = func() (reads.Writer, error) {
		return cistore.OpenWriter(r.conn, r.js, logging.New("writer"), watch, cistore.WithWriterClock(r.clock))
	}
}

func (r *rig) requireMemoCalls(head contracts.CIHead, runs, suites, statuses int) {
	r.t.Helper()
	base := "/repos/" + head.Owner + "/" + head.Repo + "/commits/" + head.SHA + "/"
	for path, want := range map[string]int{"check-runs": runs, "check-suites": suites, "statuses": statuses} {
		if got := r.github.Count(base + path); got != want {
			r.t.Fatalf("GitHub %s calls = %d, want %d", path, got, want)
		}
	}
}

func (r *rig) memoRecord(head contracts.CIHead) (cistore.State, bool) {
	r.t.Helper()
	entry, err := r.ci.Get(cistore.Key(head.Owner, head.Repo, head.Number, head.SHA))
	if errors.Is(err, nats.ErrKeyNotFound) {
		return cistore.State{}, false
	}
	if err != nil {
		r.t.Fatalf("read the head's CI record: %v", err)
	}
	var state cistore.State
	if err := json.Unmarshal(entry.Value(), &state); err != nil {
		r.t.Fatal(err)
	}
	return state, true
}

func (r *rig) requireMemoRequestGone(head contracts.CIHead) {
	r.t.Helper()
	if _, err := r.ci.Get(verifyRequestKey(head)); !errors.Is(err, nats.ErrKeyNotFound) {
		r.t.Fatalf("verify request was not deleted: %v", err)
	}
}

func (r *rig) requireMemoUnanswered(request contracts.CIVerifyRequest) {
	r.t.Helper()
	entry, err := r.ci.Get(verifyRequestKey(request.Head))
	if err != nil {
		r.t.Fatalf("the unanswered verify request was not retained: %v", err)
	}
	if entry.Revision() != request.Revision {
		r.t.Fatalf("surviving request revision = %d, want %d", entry.Revision(), request.Revision)
	}
	if state, ok := r.memoRecord(request.Head); ok && (state.VerifiedRev != 0 || state.VerifyStopped != "") {
		r.t.Fatalf("the held request was answered or stopped: %+v", state)
	}
}

func (r *rig) requireMemoAnswered(request contracts.CIVerifyRequest) {
	r.t.Helper()
	r.requireMemoRequestGone(request.Head)
	state, ok := r.memoRecord(request.Head)
	if !ok || state.VerifiedRev != request.Revision || state.VerifiedStream != request.Stream || len(state.Checks) != 1 {
		r.t.Fatalf("the request was not answered with its own stream, revision and GitHub check: request %+v, record %+v", request, state)
	}
}
