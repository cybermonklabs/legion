package cireconcile

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/cievidence"
	"github.com/cybermonklabs/legion/packages/envoy/cirecord"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
)

type slowThenDropped struct {
	mu     sync.Mutex
	bound  *clocktest.Fake
	failOn int
	delay  time.Duration
	calls  map[string]int
	failed int
}

func (s *slowThenDropped) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if !strings.Contains(data.SQL, "from pull_request_heads w") || len(data.Args) != 3 {
		return ctx
	}
	sha, _ := data.Args[2].(string)
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, slow := s.calls[sha]; !slow {
		return ctx
	}
	s.calls[sha]++
	if s.calls[sha] != s.failOn {
		return ctx
	}
	s.failed++
	s.bound.Advance(s.delay)
	_ = conn.Close(ctx)
	return ctx
}

func (s *slowThenDropped) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

type slowThenFailedDelete struct {
	Writer
	slow *slowThenDropped
}

func (s *slowThenDropped) fail() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.failed++
	s.bound.Advance(s.delay)
	return errors.New("the bucket did not take the write")
}

func (w slowThenFailedDelete) DoneReading(context.Context, contracts.CIReadRequest) error {
	return w.slow.fail()
}

func (w slowThenFailedDelete) DoneVerifying(context.Context, contracts.CIVerifyRequest) error {
	return w.slow.fail()
}

type slowThenFailedHold struct {
	Writer
	slow *slowThenDropped
}

func (w slowThenFailedHold) MarkHeld(context.Context, contracts.CIHead, uint64, int64) (bool, error) {
	return false, w.slow.fail()
}

func TestALongAttemptThatFailsOffGitHubIsLimited(t *testing.T) {
	t.Parallel()
	for _, kind := range []struct {
		name    string
		failOn  int
		former  bool
		verify  bool
		deletes bool
		suites  bool
	}{
		{"a read request whose standing query is slow and then fails", 1, false, false, false, false},
		{"a former head's verify request whose retirement check is slow and then fails", 2, true, true, false, false},
		{"a read request whose delete is slow and then fails", 0, false, false, true, false},
		{"a verify request whose delete is slow and then fails", 0, false, true, true, false},
		{"a held verify request whose initial head query is slow and then fails", 1, false, true, false, true},
		{"a verify request whose hold write is slow and then fails", 0, false, true, false, true},
		{"a running suite's retirement query is slow and then fails", 3, false, true, false, true},
	} {
		t.Run(kind.name, func(t *testing.T) {
			t.Parallel()
			h := newVerifyHarness(t, verdictAppID)
			advance := h.clockAt(harnessStart)
			bound := clocktest.New(time.Now())
			h.reconciler.passClock = bound
			slow := []fakePull{head(811), head(812), head(813)}
			younger := []fakePull{head(821), head(822), head(823)}
			tracer := &slowThenDropped{bound: bound, failOn: kind.failOn, delay: 6 * time.Second, calls: map[string]int{}}
			for _, pull := range slow {
				tracer.calls[pull.sha] = 0
			}
			h.reconciler.Pool = storetest.Traced(t, h.pool, tracer, nil)
			opened := h.reconciler.Open
			if kind.deletes {
				h.reconciler.Open = func() (Writer, error) {
					writer, err := opened()
					return slowThenFailedDelete{Writer: writer, slow: tracer}, err
				}
			} else if kind.suites && kind.failOn == 0 {
				h.reconciler.Open = func() (Writer, error) {
					writer, err := opened()
					return slowThenFailedHold{Writer: writer, slow: tracer}, err
				}
			}
			if kind.verify && !kind.former {
				h.askVerify(h.ciBucket(), slow...)
			} else if kind.former {
				for _, pull := range slow {
					h.storeRow(gitHubRepository, pull.number, head(pull.number+100).sha, longAgo, "")
					h.storeFormer(gitHubRepository, pull.number, pull.sha)
					h.requestVerify(ciHeadOf(pull))
				}
			} else {
				h.askRead(slow...)
			}
			if kind.suites {
				for _, pull := range slow {
					suite := checkSuite(pull.number, "in_progress", "", otherApp, "2026-12-01T00:05:01Z")
					suite["latest_check_runs_count"] = 1
					h.github.setCheckSuites(gitHubRepository, pull.sha, suite)
					if kind.failOn == 3 {
						h.storeRow(gitHubRepository, pull.number, pull.sha, longAgo, "")
						h.requestVerifyClaimed(ciHeadOf(pull), "a-running-suite-claim")
					}
				}
			}
			h.verifyPass()
			if tracer.failed != len(slow) {
				t.Fatalf("%d of %d attempts were slow and failed", tracer.failed, len(slow))
			}
			h.reconciler.Open = opened
			writer, err := opened()
			if err != nil {
				t.Fatal(err)
			}
			var queue answerQueue
			if kind.verify {
				h.askVerify(h.ciBucket(), younger...)
				advance(verifyRetry)
				requests, err := writer.VerifyRequests(h.ctx)
				if err != nil {
					t.Fatal(err)
				}
				places, err := writer.VerifyPlaces(h.ctx, requests)
				if err != nil {
					t.Fatal(err)
				}
				queue = h.reconciler.queueRequests(places, nil)
			} else {
				h.askRead(younger...)
				advance(verifyRetry)
				queue = h.reconciler.queueRequests(nil, h.readRequests())
			}
			if len(queue.waiting) != len(slow)+len(younger) {
				t.Fatalf("%d requests wait, want %d", len(queue.waiting), len(slow)+len(younger))
			}
			heads := &headAnswers{running: map[contracts.CIHead]bool{}}
			var order []string
			limited := 0
			for range queue.waiting {
				at := heads.next(&queue, h.reconciler.clock(), true)
				if at < 0 {
					t.Fatalf("no request is due after %v", order)
				}
				taken := queue.take(at)
				queue.start(taken.limited)
				if taken.limited {
					limited++
				}
				order = append(order, taken.head.Number)
			}
			if limited != len(slow) || slices.Index(order, "823") > 4 {
				t.Errorf("the next pass takes up %v with %d limited; want the 3 long-held failures limited and at most %d of them ahead of the younger due requests", order, limited, verifyLimitedPlaces)
			}
		})
	}
}

func TestAQuickStorageFailureIsDueAtTheNextPass(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		verify  bool
		deletes bool
	}{
		{"head query", false, false},
		{"read deletion", false, true},
		{"verify deletion", true, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := newVerifyHarness(t, verdictAppID)
			advance := h.clockAt(harnessStart)
			pull := head(831)
			tracer := &slowThenDropped{bound: clocktest.New(time.Now()), failOn: 1, delay: time.Millisecond, calls: map[string]int{pull.sha: 0}}
			h.reconciler.passClock = tracer.bound
			opened := h.reconciler.Open
			if row.deletes {
				h.reconciler.Open = func() (Writer, error) {
					writer, err := opened()
					return slowThenFailedDelete{Writer: writer, slow: tracer}, err
				}
			} else {
				h.reconciler.Pool = storetest.Traced(t, h.pool, tracer, nil)
			}
			if row.verify {
				h.askVerify(h.ciBucket(), pull)
			} else {
				h.askRead(pull)
			}
			h.verifyPass()
			if tracer.failed != 1 {
				t.Fatalf("%d quick storage failures, want one", tracer.failed)
			}
			h.reconciler.Open, h.reconciler.Pool = opened, h.pool
			advance(VerifyInterval)
			tracer.bound.Advance(VerifyInterval)
			h.verifyPass()
			if row.verify {
				if requests := h.requests(); len(requests) != 0 {
					t.Fatalf("the next pass left the quick failure queued: %+v", requests)
				}
			} else if requests := h.readRequests(); len(requests) != 0 {
				t.Fatalf("the next pass left the quick failure queued: %+v", requests)
			}
		})
	}
	t.Run("same claim rewritten after a refused retirement", func(t *testing.T) {
		t.Parallel()
		h, _, _ := runningSuiteHarness(t)
		h.waitForRequest(0)
		advance := h.clockAt(h.ciClock.Now())
		pull := fakePull{number: 7, sha: headSHA}
		request := h.requestVerifyClaimed(ciHeadOf(pull), "a-refused-claim")
		h.exec(`update pull_request_heads set head_sha = $1 where repo = $2 and number = $3`, head(832).sha, gitHubRepository, pull.number)
		h.storeFormer(gitHubRepository, pull.number, pull.sha)
		bound := clocktest.New(time.Now())
		h.reconciler.passClock = bound
		opened := h.reconciler.Open
		outcome := cirecord.RetirementStopped
		h.reconciler.Open = func() (Writer, error) {
			writer, err := opened()
			return slowRefusedRetirement{Writer: writer, bound: bound, outcome: &outcome}, err
		}
		h.verifyPass()
		failed, held := h.reconciler.heldVerifyFailure(request)
		if outcome != cirecord.RetirementRefused || !held || failed.failures != 0 || !failed.retryAt.After(h.reconciler.clock()) {
			t.Fatalf("the refused retirement left outcome %v and failure %+v (held %v), want a successful hold with a future retry", outcome, failed, held)
		}
		h.reconciler.Open = opened
		kv := h.ciBucket()
		entry, err := kv.Get(verifyRequestKey(request.Head))
		if err != nil {
			t.Fatal(err)
		}
		revision, err := kv.Put(verifyRequestKey(request.Head), entry.Value())
		if err != nil {
			t.Fatal(err)
		}
		fresh := h.waitListed(request.Head, revision)
		if fresh.Revision == request.Revision || fresh.ClaimID != request.ClaimID || fresh.Episode != request.Episode || fresh.Stream != request.Stream {
			t.Fatalf("the rewrite changed more than the revision: old %+v, fresh %+v", request, fresh)
		}
		tracer := &slowThenDropped{bound: bound, failOn: 2, delay: time.Millisecond, calls: map[string]int{pull.sha: 0}}
		h.reconciler.Pool = storetest.Traced(t, h.pool, tracer, nil)
		h.verifyPass()
		if tracer.failed != 1 {
			t.Fatalf("%d quick storage failures, want one", tracer.failed)
		}
		h.reconciler.Pool = h.pool
		h.exec(`update pull_request_heads set head_sha = $1 where repo = $2 and number = $3`, pull.sha, gitHubRepository, pull.number)
		h.github.setCheckSuites(gitHubRepository, pull.sha)
		advance(VerifyInterval)
		bound.Advance(VerifyInterval)
		h.verifyPass()
		if requests := h.requests(); len(requests) != 0 {
			t.Fatalf("the next pass kept the rewritten quick failure behind its predecessor's retry: %+v", requests)
		}
	})
	t.Run("a failed head query keeps the job-list allowance", func(t *testing.T) {
		t.Parallel()
		h := newVerifyHarness(t, verdictAppID)
		advance := h.clockAt(h.ciClock.Now())
		h.listHead()
		h.askRead(fakePull{number: 7, sha: headSHA})
		h.rerunDelivered(rerunFirst())
		h.rerunDelivered(rerunFailedJobs("success"))
		h.rerunListed(rerunFailedJobs("success"))
		h.github.answerStatus(rerunJobsPath, http.StatusBadGateway)
		for attempt := 1; attempt <= 2; attempt++ {
			h.verifyPass()
			advance(verifyRetryAfter(attempt))
		}
		if calls := h.github.countPath(rerunJobsPath); calls != 2 {
			t.Fatalf("before the storage failure the job list was read %d times, want two failed attempts", calls)
		}
		tracer := &slowThenDropped{bound: clocktest.New(time.Now()), failOn: 1, delay: time.Millisecond, calls: map[string]int{headSHA: 0}}
		h.reconciler.passClock = tracer.bound
		h.reconciler.Pool = storetest.Traced(t, h.pool, tracer, nil)
		h.verifyPass()
		if tracer.failed != 1 {
			t.Fatalf("%d head-query failures, want one between the second and third job-list attempts", tracer.failed)
		}
		h.reconciler.Pool = h.pool
		advance(VerifyInterval)
		h.verifyPass()
		if requests, calls := h.readRequests(), h.github.countPath(rerunJobsPath); len(requests) != 0 || calls != 3 {
			t.Fatalf("after the third failed job list %d requests remain and the list was read %d times; want the request answered after three tries", len(requests), calls)
		}
	})
}

type slowRefusedRetirement struct {
	Writer
	bound   *clocktest.Fake
	outcome *retirementOutcome
}

func (w slowRefusedRetirement) RetireVerify(ctx context.Context, request contracts.CIVerifyRequest) (retirementOutcome, uint64, error) {
	w.bound.Advance(6 * time.Second)
	outcome, revision, err := w.Writer.RetireVerify(ctx, request)
	*w.outcome = outcome
	return outcome, revision, err
}

func TestASlowGuardedRetirementRefusalDoesNotLimitTheRequest(t *testing.T) {
	t.Parallel()
	h := newVerifyHarness(t, verdictAppID)
	h.clockAt(harnessStart)
	pull := head(841)
	h.storeRow(gitHubRepository, pull.number, head(842).sha, longAgo, "")
	h.storeFormer(gitHubRepository, pull.number, pull.sha)
	request := h.requestVerify(ciHeadOf(pull))
	bound := clocktest.New(time.Now())
	h.reconciler.passClock = bound
	opened := h.reconciler.Open
	outcome := cirecord.RetirementStopped
	h.reconciler.Open = func() (Writer, error) {
		writer, err := opened()
		return slowRefusedRetirement{Writer: writer, bound: bound, outcome: &outcome}, err
	}
	h.verifyPass()
	if outcome != cirecord.RetirementRefused {
		t.Fatalf("the slow guarded retirement answered %v, want a successful refusal", outcome)
	}
	if failed, held := h.reconciler.heldVerifyFailure(request); !held || failed.limited() || failed.failures != 0 {
		t.Fatalf("the guarded refusal became a failed attempt: %+v, held %v", failed, held)
	}
	if requests := h.requests(); len(requests) != 1 || requests[0] != request {
		t.Fatalf("the guarded refusal changed its queued request: %+v", requests)
	}
}

func TestASuccessfulRequestDeletionClearsStorageFailures(t *testing.T) {
	t.Parallel()
	t.Run("verify answer after a slow initial head query failure", func(t *testing.T) {
		t.Parallel()
		h := newVerifyHarness(t, verdictAppID)
		h.clockAt(harnessStart)
		pull := head(851)
		revision := h.askVerify(h.ciBucket(), pull)[0]
		request := h.waitListed(ciHeadOf(pull), revision)
		tracer := &slowThenDropped{bound: clocktest.New(time.Now()), failOn: 1, delay: 6 * time.Second, calls: map[string]int{pull.sha: 0}}
		h.reconciler.passClock = tracer.bound
		h.reconciler.Pool = storetest.Traced(t, h.pool, tracer, nil)
		h.verifyPass()
		if tracer.failed != 1 {
			t.Fatalf("%d slow storage failures, want one", tracer.failed)
		}
		if requests := h.requests(); len(requests) != 0 {
			t.Fatalf("the successful answer left its request queued: %+v", requests)
		}
		if state := h.stateAt(gitHubRepository, pull.number, pull.sha); state == nil || state.VerifiedRev != revision {
			t.Fatalf("the slow initial query prevented the successful answer: %+v", state)
		}
		if failed, held := h.reconciler.heldVerifyFailure(request); held {
			t.Fatalf("the deleted request kept a failure: %+v", failed)
		}
	})
	for _, verify := range []bool{false, true} {
		name := "read request closed after a storage failure"
		if verify {
			name = "former head retired after a storage failure"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newVerifyHarness(t, verdictAppID)
			advance := h.clockAt(harnessStart)
			pull := head(852)
			failOn := 1
			var request contracts.CIVerifyRequest
			var read contracts.CIReadRequest
			if verify {
				h.storeRow(gitHubRepository, pull.number, head(853).sha, longAgo, "")
				h.storeFormer(gitHubRepository, pull.number, pull.sha)
				request = h.requestVerifyClaimed(ciHeadOf(pull), "an-ended-claim")
				failOn = 2
			} else {
				h.askRead(pull)
				read = h.readRequests()[0]
			}
			tracer := &slowThenDropped{bound: clocktest.New(time.Now()), failOn: failOn, delay: 6 * time.Second, calls: map[string]int{pull.sha: 0}}
			h.reconciler.passClock = tracer.bound
			h.reconciler.Pool = storetest.Traced(t, h.pool, tracer, nil)
			h.verifyPass()
			if tracer.failed != 1 {
				t.Fatalf("%d slow storage failures, want one", tracer.failed)
			}
			failed, held := h.reconciler.heldReadFailure(read)
			if verify {
				failed, held = h.reconciler.heldVerifyFailure(request)
			}
			if !held || !failed.limited() {
				t.Fatalf("the failed attempt kept no limited record: %+v, held %v", failed, held)
			}
			h.reconciler.Pool = h.pool
			if !verify {
				h.exec(`update pull_request_heads set state = 'closed' where repo = $1 and number = $2`, gitHubRepository, pull.number)
			}
			advance(VerifyInterval)
			tracer.bound.Advance(VerifyInterval)
			h.verifyPass()
			if verify {
				if requests := h.requests(); len(requests) != 0 {
					t.Fatalf("the successful retirement left its request queued: %+v", requests)
				}
				failed, held = h.reconciler.heldVerifyFailure(request)
			} else {
				if requests := h.readRequests(); len(requests) != 0 {
					t.Fatalf("the closed head's request stayed queued: %+v", requests)
				}
				failed, held = h.reconciler.heldReadFailure(read)
			}
			if held {
				t.Fatalf("the deleted request kept its previous failure: %+v", failed)
			}
		})
	}
	for _, change := range []string{"revision", "claim", "episode", "stream"} {
		t.Run("verify deletion keeps another "+change+"'s failure", func(t *testing.T) {
			t.Parallel()
			h := newVerifyHarness(t, verdictAppID)
			h.clockAt(harnessStart)
			pull := head(854)
			request := h.requestVerifyClaimed(ciHeadOf(pull), "the-original-claim")
			fresh := request
			switch change {
			case "revision":
				kv := h.ciBucket()
				entry, err := kv.Get(verifyRequestKey(request.Head))
				if err != nil {
					t.Fatal(err)
				}
				revision, err := kv.Put(verifyRequestKey(request.Head), entry.Value())
				if err != nil {
					t.Fatal(err)
				}
				fresh = h.waitListed(request.Head, revision)
			case "claim":
				fresh.ClaimID = "the-next-claim"
			case "episode":
				fresh.Episode++
			case "stream":
				fresh.Stream++
			}
			h.reconciler.rememberFailure(fresh, verifyFailure{storageFailed: true, placeHeld: 6 * time.Second})
			writer, err := h.reconciler.Open()
			if err != nil {
				t.Fatal(err)
			}
			h.reconciler.doneVerifying(h.ctx, writer, request)
			if failed, held := h.reconciler.heldVerifyFailure(fresh); !held || !failed.limited() || failed.revision != fresh.Revision {
				t.Fatalf("deleting the previous request cleared another %s's failure: %+v, held %v", change, failed, held)
			}
		})
	}
	t.Run("read deletion keeps a newer request's failure", func(t *testing.T) {
		t.Parallel()
		h := newVerifyHarness(t, verdictAppID)
		h.clockAt(harnessStart)
		pull := head(855)
		h.askRead(pull)
		request := h.readRequests()[0]
		kv := h.ciBucket()
		entry, err := kv.Get(readRequestKey(request.Head))
		if err != nil {
			t.Fatal(err)
		}
		revision, err := kv.Put(readRequestKey(request.Head), entry.Value())
		if err != nil {
			t.Fatal(err)
		}
		writer, err := h.reconciler.Open()
		if err != nil {
			t.Fatal(err)
		}
		reads, err := writer.ReadRequests(h.ctx)
		if err != nil || len(reads) != 1 || reads[0].Revision != revision {
			t.Fatalf("the rewritten read request is %+v (%v), want revision %d", reads, err, revision)
		}
		fresh := reads[0]
		h.reconciler.readFailed = map[readFailureKey]verifyFailure{
			readFailureIdentity(request): {storageFailed: true, placeHeld: 6 * time.Second},
			readFailureIdentity(fresh):   {storageFailed: true, placeHeld: 6 * time.Second},
		}
		h.reconciler.doneReading(h.ctx, writer, request)
		if failed, held := h.reconciler.heldReadFailure(request); held {
			t.Errorf("deleting the old read request kept its failure: %+v", failed)
		}
		if failed, held := h.reconciler.heldReadFailure(fresh); !held || !failed.limited() {
			t.Fatalf("deleting the old read request cleared its successor's failure: %+v, held %v", failed, held)
		}
		if reads, err := writer.ReadRequests(h.ctx); err != nil || len(reads) != 1 || reads[0] != fresh {
			t.Fatalf("deleting the old read request changed its successor: %+v (%v)", reads, err)
		}
	})
	for _, verify := range []bool{false, true} {
		name := "read give-up keeps its tombstone without a storage failure"
		if verify {
			name = "verify give-up keeps its tombstone without a storage failure"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newVerifyHarness(t, verdictAppID)
			h.clockAt(harnessStart)
			pull := head(856)
			tombstone := verifyFailure{gaveUp: true, failures: 1, storageFailed: true, placeHeld: 6 * time.Second}
			var request contracts.CIVerifyRequest
			var read contracts.CIReadRequest
			if verify {
				request = h.requestVerifyClaimed(ciHeadOf(pull), "a-given-up-claim")
				h.reconciler.rememberFailure(request, tombstone)
			} else {
				h.askRead(pull)
				read = h.readRequests()[0]
				h.reconciler.readFailed = map[readFailureKey]verifyFailure{readFailureIdentity(read): tombstone}
			}
			h.verifyPass()
			failed, held := h.reconciler.heldReadFailure(read)
			if verify {
				if requests := h.requests(); len(requests) != 0 {
					t.Fatalf("the given-up request stayed queued: %+v", requests)
				}
				failed, held = h.reconciler.heldVerifyFailure(request)
			} else if reads := h.readRequests(); len(reads) != 0 {
				t.Fatalf("the given-up read request stayed queued: %+v", reads)
			}
			if !held || !failed.gaveUp || failed.storageFailed || failed.limited() {
				t.Fatalf("the successful delete changed its give-up tombstone or kept a storage failure: %+v, held %v", failed, held)
			}
		})
	}
}

func TestARequestWhoseDeletesLookupFailedIsDeletedAtTheNextPass(t *testing.T) {
	t.Parallel()
	pull := head(833)
	for _, row := range []struct {
		name, key, warning string
		ask                func(h *harness)
		left               func(h *harness) int
	}{
		{
			"read deletion", readRequestKey(ciHeadOf(pull)), "ci verify did not delete a read request",
			func(h *harness) { h.askRead(pull) },
			func(h *harness) int { return len(h.readRequests()) },
		},
		{
			"verify deletion", verifyRequestKey(ciHeadOf(pull)), "ci verify did not delete a verify request",
			func(h *harness) { h.askVerify(h.ciBucket(), pull) },
			func(h *harness) int { return len(h.requests()) },
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			lookups := testnats.StartFailedLookups(t, testnats.URL(t), "$KV."+cievidence.BucketName+"."+row.key)
			h := newVerifyHarnessOn(t, verdictAppID, lookups.URL())
			advance := h.clockAt(harnessStart)
			bound := clocktest.New(time.Now())
			h.reconciler.passClock = bound
			row.ask(h)

			lookups.Fail()
			h.verifyPass()
			lookups.Mend(t)

			lines := h.lines(row.warning)
			if len(lines) != 1 || lines[0]["level"] != "WARN" || lines[0]["sha"] != pull.sha || !strings.Contains(fmt.Sprint(lines[0]["error"]), testnats.LookupFailed) {
				t.Fatalf("the pass whose delete's lookup failed logged %v, want one WARN naming the head and %q:\n%s", lines, testnats.LookupFailed, h.logs.String())
			}
			if left := row.left(h); left != 1 {
				t.Fatalf("after the delete whose lookup failed %d requests are listed, want the one that stays", left)
			}
			advance(VerifyInterval)
			bound.Advance(VerifyInterval)
			h.verifyPass()
			if left := row.left(h); left != 0 {
				t.Fatalf("the next pass left %d requests, want none:\n%s", left, h.logs.String())
			}
		})
	}
}
