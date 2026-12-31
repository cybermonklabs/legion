//go:build testhooks

package cireconcile

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/cirecord"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/duty"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/duty/dutytest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/githubapp"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const (
	hungHeads     int64 = 50000
	answeredHeads int64 = 60000
	stampedHeads  int64 = 62000
	heldHeads     int64 = 65000
	cleanupHeads  int64 = 70000
)

func hangsHungHeads(path string, _ time.Time) simFault {
	if sha := commitOf(path); sha != "" && sha < head(answeredHeads).sha {
		return hangs
	}
	return noFault
}

type verifyLoop struct {
	r        *Reconciler
	clock    *clocktest.Fake
	run      *dutytest.Run
	wait     dutytest.Wait
	returned chan struct{}
}

func (s *verifySim) verifyLoops() []*verifyLoop {
	s.t.Helper()
	loops := make([]*verifyLoop, len(s.processes))
	for process, r := range s.processes {
		if _, _, err := r.GitHub.RepositoryTokenWithStatuses(s.h.ctx, gitHubOwner, gitHubName); err != nil {
			s.t.Fatalf("mint the installation token process %d's answers share: %v", process, err)
		}
		loop := &verifyLoop{r: r, clock: clocktest.New(s.clock.Now()), returned: make(chan struct{}, 1)}
		loop.run = dutytest.RunWoken(s.t, dutytest.Loop{
			Name: fmt.Sprintf("process %d's CI verify loop", process),
			Build: func(context.Context) duty.WokenLoop {
				return duty.WokenLoop{MinGap: VerifyInterval, Clock: loop.clock, Pass: func(ctx context.Context) time.Time {
					next := r.Verify(ctx)
					loop.returned <- struct{}{}
					s.clock.wake()
					return next
				}}
			},
			Register: s.t.Cleanup,
		})
		loop.waits(s.t)
		loops[process] = loop
	}
	return loops
}

func (l *verifyLoop) waits(t *testing.T) {
	t.Helper()
	l.wait = l.run.Next(t, "the verify loop's next wait")
	if !l.wait.OK {
		t.Fatal("the verify loop rests with no pass due; want a next pass after every pass")
	}
}

func (l *verifyLoop) begin(t *testing.T, at time.Time) {
	t.Helper()
	l.clock.Set(at)
	l.run.Release(t)
}

func (s *verifySim) beginPass(loop *verifyLoop) {
	s.t.Helper()
	s.listedBy(loop.r)
	testwait.Until(s.t, "a listing by the process about to take the lease that holds no answered verify request", func() (contracts.CIHead, bool) {
		writer, err := loop.r.Open()
		if err != nil {
			return contracts.CIHead{}, false
		}
		requests, err := writer.VerifyRequests(s.h.ctx)
		for _, request := range requests {
			if _, answered := s.answers.at(s.answers.verified, request.Head); answered {
				return request.Head, false
			}
		}
		return contracts.CIHead{}, err == nil
	})
	s.clock.mu.Lock()
	s.clock.waiting, s.clock.bound = -1, nil
	s.clock.mu.Unlock()
	loop.begin(s.t, s.clock.Now())
}

func (s *verifySim) contend(loops []*verifyLoop) {
	s.t.Helper()
	var passing *verifyLoop
	for {
		s.arrive()
		now := s.clock.Now()
		if s.withinTheBound(s.tested) == 0 && !now.Before(s.arrivalsUntil) {
			return
		}
		var next *verifyLoop
		for _, loop := range loops {
			if loop != passing && (next == nil || loop.wait.At.Before(next.wait.At)) {
				next = loop
			}
		}
		switch {
		case next.wait.At.After(now):
			s.clock.Set(s.nextMoment(next.wait.At, passing != nil))
		case passing == nil:
			s.turn++
			s.beginPass(next)
			passing = next
		default:
			s.turn++
			next.begin(s.t, now)
			testwait.Receive(s.t, "the verify pass that finds the lease held", next.returned)
			next.waits(s.t)
		}
		if passing != nil && !s.clock.quiet(s.t, passing.returned) {
			passing.waits(s.t)
			passing = nil
		}
	}
}

func (s *verifySim) nextMoment(at time.Time, passing bool) time.Time {
	for _, arrival := range s.arrivals {
		if arrival.next.Before(s.arrivalsUntil) && arrival.next.Before(at) {
			at = arrival.next
		}
	}
	if passing {
		if due := s.clock.Armed()[0]; due.Before(at) {
			at = due
		}
	}
	return at
}

func (s *verifySim) arriveEvery(every time.Duration, write func(at time.Time)) {
	if every > 0 {
		s.arrivals = append(s.arrivals, &simArrival{next: s.clock.Now(), every: every, write: write})
	}
}

func (s *verifySim) settledEvery(every time.Duration, first int64) {
	next := first
	s.arriveEvery(every, func(at time.Time) {
		pull := head(next)
		next++
		s.settle(pull, "open")
		s.askAt(at, openKind, pull)
	})
}

func (s *verifySim) askCleanups(at time.Time, first int64) {
	s.t.Helper()
	former, closed := head(first), head(first+1)
	s.h.storeRow(gitHubRepository, former.number, head(former.number+100000).sha, longAgo, "")
	s.h.storeFormer(gitHubRepository, former.number, former.sha)
	s.h.requestVerifyClaimed(ciHeadOf(former), "a-former-heads-claim")
	s.row(closed, "closed")
	s.askReadsAt(at, closed)
}

func (s *verifySim) stampedBefore(first int64, count int) {
	s.t.Helper()
	for _, asked := range s.opened(first, count, "open", openKind) {
		request := s.h.waitListed(asked.head, asked.revision)
		s.h.putRecordAt(gitHubOwner, gitHubName, asked.pull, s.h.completedRecord())
		writer, err := s.h.openWriter(s.clock.Now)()
		if err != nil {
			s.t.Fatalf("bind the writer that stamps the request of #%d before the pass: %v", asked.pull.number, err)
		}
		if stamped, err := writer.MarkVerified(s.h.ctx, request.Head, request.Revision, request.Stream); err != nil || !stamped {
			s.t.Fatalf("stamp the request of #%d before the pass: stamped %t, %v; the state needs its stamp written", asked.pull.number, stamped, err)
		}
	}
}

func TestRequestsAreAnsweredWithinTheBoundWhileTheOtherProcessOnTheLeaseFails(t *testing.T) {
	t.Parallel()
	const (
		ranOut     = "ci verify did not answer a verify request: the verify request ran out of time"
		notWritten = "ci verify did not answer a verify request: a write of what GitHub answered did not land"
	)
	for _, row := range []struct {
		name                       string
		failing, answered, cleanup time.Duration
		writesFail                 bool
	}{
		{name: "every read hangs, 3 requests a minute", failing: 20 * time.Second},
		{name: "every read hangs, 10 requests a minute", failing: 6 * time.Second},
		{name: "every read hangs beside cleanups that need none, 3 requests a minute", failing: 20 * time.Second, cleanup: 4 * time.Second},
		{name: "every read hangs beside cleanups that need none, 10 requests a minute", failing: 6 * time.Second, cleanup: 4 * time.Second},
		{name: "four reads in five hang, 3 requests a minute", failing: 25 * time.Second, answered: 100 * time.Second},
		{name: "three reads in four hang, 10 requests a minute", failing: 8 * time.Second, answered: 24 * time.Second},
		{name: "GitHub answers and every write fails, 3 requests a minute", failing: 20 * time.Second, writesFail: true},
		{name: "GitHub answers and every write fails, 10 requests a minute", failing: 6 * time.Second, writesFail: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := newVerifySim(t, 2)
			failure := ranOut
			if row.writesFail {
				failure = notWritten
				s.gitHub.latency = 7 * time.Second
				s.h.failWrites(math.MaxInt)
			} else {
				hanging := &simSends{base: s.gitHub, sim: s.clock, fault: hangsHungHeads}
				s.processes[0].GitHub = s.h.github.clientAt(s.gitHubAt, nil, githubapp.WithHTTPClient(&http.Client{Transport: hanging}))
			}
			s.arrivalsUntil = s.start.Add(11 * time.Minute)
			s.settledEvery(row.failing, hungHeads)
			s.settledEvery(row.answered, answeredHeads)
			cleanups := cleanupHeads
			s.arriveEvery(row.cleanup, func(at time.Time) {
				s.askCleanups(at, cleanups)
				cleanups += 2
			})

			s.contend(s.verifyLoops())

			s.longestWaits()
			if failed := len(s.h.lines(failure)); failed == 0 {
				t.Fatalf("the failing process logged no %q; the state needs its attempts to fail", failure)
			}
			s.answers.mu.Lock()
			served := len(s.answers.served[0])
			s.answers.mu.Unlock()
			if want := row.answered > 0 || row.cleanup > 0; (served > 0) != want {
				t.Fatalf("the failing process answered or cleaned up %d requests; the state needs some: %t", served, want)
			}
			if ended := len(s.h.lines(verifyFormerFoundEnded)); (ended > 0) != (row.cleanup > 0) {
				t.Fatalf("the failing process ended %d former heads' requests; the state needs some: %t", ended, row.cleanup > 0)
			}
		})
	}
}

type unwrittenAnswers struct{ Writer }

func (unwrittenAnswers) MarkVerified(context.Context, contracts.CIHead, uint64, int64) (bool, error) {
	return false, errors.New("the bucket did not take the answer")
}

func (unwrittenAnswers) MarkHeld(context.Context, contracts.CIHead, uint64, int64) (bool, error) {
	return false, errors.New("the bucket did not take the hold")
}

func (s *verifySim) leaveAnswersUnwritten() {
	r := s.processes[0]
	opened := r.Open
	r.Open = func() (Writer, error) {
		writer, err := opened()
		return unwrittenAnswers{Writer: writer}, err
	}
}

type slowThenFailedStop struct {
	Writer
	slow *slowThenDropped
}

func (w slowThenFailedStop) RetireVerify(context.Context, contracts.CIVerifyRequest) (retirementOutcome, uint64, error) {
	return cirecord.RetirementRefused, 0, w.slow.fail()
}

type leasedPass struct {
	name                                    string
	hung, answered, stamped, held, cleanups int
	arrange                                 func(t *testing.T, s *verifySim)
}

func (p leasedPass) run(t *testing.T) (began, ended, due time.Time) {
	t.Helper()
	s := newVerifySim(t, 1)
	s.sends.fault = hangsHungHeads
	s.opened(hungHeads, p.hung, "open", openKind)
	s.opened(answeredHeads, p.answered, "open", openKind)
	s.stampedBefore(stampedHeads, p.stamped)
	s.heldThroughout(heldHeads, p.held, "open", openHeldKind)
	for i := range int64(p.cleanups) {
		s.askCleanups(s.clock.Now(), cleanupHeads+2*i)
	}
	if p.arrange != nil {
		p.arrange(t, s)
	}
	loop := s.verifyLoops()[0]
	began = s.clock.Now()
	s.beginPass(loop)
	for s.clock.quiet(t, loop.returned) {
		s.clock.Set(s.clock.Armed()[0])
	}
	loop.waits(t)
	if held, err := duty.LeaseHeld(s.h.ctx, s.h.pool, VerifyLease); err != nil || held {
		t.Fatalf("verify lease held after the pass = %t, %v; want it free", held, err)
	}
	ended = s.clock.Now()
	if !ended.After(began) {
		t.Fatalf("the pass took no time on the pace clock; the state needs its end after its start, %v", began)
	}
	return began, ended, loop.wait.At
}

func TestAVerifyPassThatFailsAtLeastAsOftenAsGitHubAnswersRestsAnIntervalAfterItsEnd(t *testing.T) {
	t.Parallel()
	for _, pass := range []leasedPass{
		{name: "the only read hangs", hung: 1},
		{name: "one read hangs beside one answer", hung: 1, answered: 1},
		{name: "one read hangs beside two cleanups that need none", hung: 1, cleanups: 1},
		{name: "what GitHub answered is not written", answered: 1, arrange: func(_ *testing.T, s *verifySim) {
			s.h.failWrites(1)
		}},
		{name: "the answer is not written", answered: 1, arrange: func(_ *testing.T, s *verifySim) {
			s.leaveAnswersUnwritten()
		}},
		{name: "the held answer is not written", held: 1, arrange: func(_ *testing.T, s *verifySim) {
			s.leaveAnswersUnwritten()
		}},
		{name: "the head's row is not read under its lock", answered: 1, arrange: func(t *testing.T, s *verifySim) {
			dropped := &slowThenDropped{bound: s.clock.Fake, failOn: 2, calls: map[string]int{head(answeredHeads).sha: 0}}
			s.processes[0].Pool = storetest.Traced(t, s.h.pool, dropped, nil)
		}},
		{name: "a read request's row is not read after six seconds", arrange: func(t *testing.T, s *verifySim) {
			s.quietHeads(answeredHeads, 1)
			dropped := &slowThenDropped{bound: s.clock.Fake, failOn: 1, delay: 6 * time.Second, calls: map[string]int{head(answeredHeads).sha: 0}}
			s.processes[0].Pool = storetest.Traced(t, s.h.pool, dropped, nil)
		}},
		{name: "a former head's stop is not written after six seconds, beside a closed head's cleanup", cleanups: 1, arrange: func(_ *testing.T, s *verifySim) {
			r := s.processes[0]
			opened, slow := r.Open, &slowThenDropped{bound: s.clock.Fake, delay: 6 * time.Second}
			r.Open = func() (Writer, error) {
				writer, err := opened()
				return slowThenFailedStop{Writer: writer, slow: slow}, err
			}
		}},
		{name: "the request an earlier answer left is not deleted after six seconds", stamped: 1, arrange: func(_ *testing.T, s *verifySim) {
			r := s.processes[0]
			opened, slow := r.Open, &slowThenDropped{bound: s.clock.Fake, delay: 6 * time.Second}
			r.Open = func() (Writer, error) {
				writer, err := opened()
				return slowThenFailedDelete{Writer: writer, slow: slow}, err
			}
		}},
		{name: "one read hangs beside one answer and the request an earlier answer left", hung: 1, answered: 1, stamped: 1},
	} {
		t.Run(pass.name, func(t *testing.T) {
			t.Parallel()
			began, ended, due := pass.run(t)
			if want := ended.Add(5 * time.Second); !due.Equal(want) {
				t.Fatalf("the pass ended %v after it began and the next is due %v after that end; want 5s after it, so the other process can take the lease",
					ended.Sub(began), due.Sub(ended))
			}
		})
	}
}

func TestAVerifyPassKeepsItsCadenceWhereItAnsweredMoreThanFailedOrNothingFailed(t *testing.T) {
	t.Parallel()
	for _, pass := range []leasedPass{
		{name: "one read hangs beside one answer and one held answer", hung: 1, answered: 1, held: 1},
		{name: "the request an earlier answer left is deleted", stamped: 1, arrange: func(t *testing.T, s *verifySim) {
			r := s.processes[0]
			opened := r.Open
			r.Open = func() (Writer, error) {
				writer, err := opened()
				if err != nil {
					return nil, err
				}
				return &proofWriter{Writer: writer, deleteRequest: func(ctx context.Context, request contracts.CIVerifyRequest) error {
					if reads := s.h.github.sincePath(0, runsOf(head(stampedHeads))); len(reads) != 0 {
						t.Errorf("deleting the answered request repeated its check-run GET: %+v", reads)
					}
					s.clock.Advance(time.Second)
					return writer.DoneVerifying(ctx, request)
				}}, nil
			}
		}},
		{name: "GitHub's rate limit stops the only read", answered: 1, arrange: func(_ *testing.T, s *verifySim) {
			s.h.github.rateLimitNext(runsOf(head(answeredHeads)))
		}},
		{name: "GitHub's rate limit stops the only read after the head's row was not read", answered: 1, arrange: func(t *testing.T, s *verifySim) {
			dropped := &slowThenDropped{bound: s.clock.Fake, failOn: 1, delay: 6 * time.Second, calls: map[string]int{head(answeredHeads).sha: 0}}
			s.processes[0].Pool = storetest.Traced(t, s.h.pool, dropped, nil)
			s.h.github.rateLimitNext(runsOf(head(answeredHeads)))
		}},
		{name: "the only read is given up for good", answered: 1, arrange: func(_ *testing.T, s *verifySim) {
			s.h.github.answerStatus(runsOf(head(answeredHeads)), http.StatusNotFound)
		}},
	} {
		t.Run(pass.name, func(t *testing.T) {
			t.Parallel()
			began, ended, due := pass.run(t)
			if want := began.Add(5 * time.Second); !due.Equal(want) {
				t.Fatalf("the pass ended %v after it began and the next is due %v after it began; want 5s after it began", ended.Sub(began), due.Sub(began))
			}
		})
	}
}
