package connwait_test

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/connwait"
)

var bounds = connwait.Bounds{First: time.Second, Later: 2 * time.Second}

func requestOn(ctx context.Context) context.Context {
	accesslog.HandlerOn("/r", http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { ctx = r.Context() }),
		nil, slog.New(slog.DiscardHandler), nil).ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(ctx, http.MethodGet, "/r", nil))
	return ctx
}

func request(t *testing.T) (context.Context, *accesslog.Timing) {
	t.Helper()
	ctx := requestOn(t.Context())
	timing := accesslog.TimingOf(ctx)
	if timing == nil {
		t.Fatal("a served request carries no timing")
	}
	return ctx, timing
}

func refusedAfter(t *testing.T, wait context.Context, want time.Duration, later bool) {
	t.Helper()
	began := time.Now()
	<-wait.Done()
	if took := time.Since(began); took != want {
		t.Errorf("the wait ended after %s, want %s", took, want)
	}
	refused, ok := connwait.Refused(wait.Err())
	if !ok {
		t.Fatalf("the wait ended with %v, want a refusal", wait.Err())
	}
	if refused.Later != later {
		t.Errorf("the refusal is of a later wait: %t, want %t", refused.Later, later)
	}
	if errors.Is(wait.Err(), context.Canceled) || errors.Is(wait.Err(), context.DeadlineExceeded) {
		t.Errorf("the refusal %v reads as a context's end", wait.Err())
	}
}

func stillWaits(t *testing.T, wait context.Context, passed time.Duration) {
	t.Helper()
	time.Sleep(passed)
	synctest.Wait()
	if err := wait.Err(); err != nil {
		t.Fatalf("the wait ended after %s with %v, want it to go on", passed, err)
	}
}

func TestAWaitIsRefusedByWhatItsRequestHasDone(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		done  func(*accesslog.Timing)
		after time.Duration
		later bool
	}{
		{name: "no connection yet", done: func(*accesslog.Timing) {}, after: bounds.First},
		{name: "a connection before", done: (*accesslog.Timing).NoteStart, after: bounds.Later, later: true},
		{name: "a commit taken back", done: func(timing *accesslog.Timing) {
			timing.NoteStart()
			timing.NoteCommit()
			timing.TakeBackCommit()
		}, after: bounds.Later, later: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				ctx, timing := request(t)
				row.done(timing)
				wait := connwait.Begin(ctx, timing, bounds, connwait.NewPlaces(1))
				defer wait.End(false)
				refusedAfter(t, wait, row.after, row.later)
			})
		})
	}
}

func TestAWaitOfWorkThatMustNotBeRefusedHasNoBound(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		done func(*accesslog.Timing)
	}{
		{"a commit", (*accesslog.Timing).NoteCommit},
		{"an answer that has begun", (*accesslog.Timing).Unbound},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				ctx, timing := request(t)
				timing.NoteStart()
				wait := connwait.Begin(ctx, timing, bounds, connwait.NewPlaces(1))
				defer wait.End(true)
				stillWaits(t, wait, bounds.First)
				row.done(timing)
				stillWaits(t, wait, 10*bounds.Later)
			})
		})
	}
}

func TestAServedBackgroundRequestWaitsWithoutABound(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ctx := requestOn(accesslog.AsBackground(t.Context()))
		for range 2 {
			wait := connwait.Begin(ctx, accesslog.TimingOf(ctx), bounds, connwait.NewPlaces(1))
			stillWaits(t, wait, 10*bounds.Later)
			wait.End(false)
		}
	})
}

func TestAWaitThatHasItsLongerBoundCountsItFromItsOwnStart(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ctx, timing := request(t)
		wait := connwait.Begin(ctx, timing, bounds, connwait.NewPlaces(1))
		defer wait.End(false)
		stillWaits(t, wait, bounds.First-time.Millisecond)
		timing.NoteStart()
		refusedAfter(t, wait, bounds.Later-bounds.First+time.Millisecond, true)
	})
}

func TestARequestSentForAnotherHasTheBoundThatTheOtherHas(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ctx, timing := request(t)
		timing.NoteStart()
		inner := requestOn(ctx)
		wait := connwait.Begin(inner, accesslog.TimingOf(inner), bounds, connwait.NewPlaces(1))
		defer wait.End(false)
		refusedAfter(t, wait, bounds.Later, true)
	})
}

func TestTheWaitsBeforeARequestsFirstConnectionShareOneBound(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ctx, timing := request(t)
		first := connwait.Begin(ctx, timing, bounds, connwait.NewPlaces(1))
		stillWaits(t, first, 700*time.Millisecond)
		first.End(false)
		time.Sleep(time.Minute)
		second := connwait.Begin(ctx, timing, bounds, connwait.NewPlaces(1))
		refusedAfter(t, second, 300*time.Millisecond, false)
		second.End(false)
		third := connwait.Begin(ctx, timing, bounds, connwait.NewPlaces(1))
		defer third.End(false)
		refusedAfter(t, third, 0, false)
	})
}

func TestALineGivesTheLongestFirstAndLaterWaitThatHadABound(t *testing.T) {
	t.Parallel()
	type steps []func(context.Context, *accesslog.Timing)
	waits := func(passed time.Duration) func(context.Context, *accesslog.Timing) {
		return func(ctx context.Context, timing *accesslog.Timing) {
			wait := connwait.Begin(ctx, timing, bounds, connwait.NewPlaces(1))
			time.Sleep(passed)
			wait.End(true)
		}
	}
	joins := func(ctx context.Context, _ *accesslog.Timing) {
		read := &connwait.Shared{}
		read.Begin(bounds)
		time.Sleep(300 * time.Millisecond)
		_, leave := read.Join(ctx)
		defer leave()
		time.Sleep(600 * time.Millisecond)
		read.End()
	}
	beside := func(ctx context.Context, timing *accesslog.Timing) {
		slower := connwait.Begin(ctx, timing, bounds, connwait.NewPlaces(1))
		waits(400*time.Millisecond)(ctx, timing)
		time.Sleep(500 * time.Millisecond)
		slower.End(true)
	}
	inTwoParts := func(ctx context.Context, timing *accesslog.Timing) {
		read := &connwait.Shared{}
		_, leave := read.Join(ctx)
		defer leave()
		read.Begin(bounds)
		read.Begin(bounds)
		time.Sleep(200 * time.Millisecond)
		read.End()
		time.Sleep(500 * time.Millisecond)
		read.End()
	}
	refused := func(ctx context.Context, timing *accesslog.Timing) {
		for range 2 {
			wait := connwait.Begin(ctx, timing, bounds, connwait.NewPlaces(1))
			<-wait.Done()
			wait.End(false)
		}
	}
	commits := func(_ context.Context, timing *accesslog.Timing) { timing.NoteCommit() }
	answers := func(_ context.Context, timing *accesslog.Timing) { timing.Unbound() }
	for name, row := range map[string]struct {
		does steps
		want string
	}{
		"no wait":                             {nil, ""},
		"three waits":                         {steps{waits(700 * time.Millisecond), waits(900 * time.Millisecond), waits(800 * time.Millisecond)}, "db_first_wait_ms=700 db_later_wait_ms=900"},
		"a refused wait":                      {steps{refused}, "db_first_wait_ms=1000"},
		"two waits side by side":              {steps{beside}, "db_first_wait_ms=400 db_later_wait_ms=900"},
		"a shared read's wait, from its join": {steps{joins}, "db_first_wait_ms=600"},
		"a shared read's two waits":           {steps{inTwoParts}, "db_first_wait_ms=700"},
		"a wait after a commit":               {steps{waits(0), commits, waits(time.Minute)}, ""},
		"a wait once the answer has begun":    {steps{answers, waits(time.Minute)}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				var logged strings.Builder
				accesslog.HandlerOn("/r", http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
					for _, do := range row.does {
						do(r.Context(), accesslog.TimingOf(r.Context()))
					}
				}), nil, slog.New(slog.NewTextHandler(&logged, nil)), nil).
					ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/r", nil))
				var got []string
				for field := range strings.FieldsSeq(logged.String()) {
					if strings.HasPrefix(field, "db_first") || strings.HasPrefix(field, "db_later") {
						got = append(got, field)
					}
				}
				if got := strings.Join(got, " "); got != row.want {
					t.Errorf("the line gives %q, want %q:\n%s", got, row.want, logged.String())
				}
			})
		})
	}
}

func TestARefusedWaitEndsTheLaterWaitsOfItsRequest(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ctx, timing := request(t)
		timing.NoteStart()
		refusedIn := func(ctx context.Context, after time.Duration) {
			t.Helper()
			wait := connwait.Begin(ctx, timing, bounds, connwait.NewPlaces(1))
			defer wait.End(false)
			refusedAfter(t, wait, after, true)
		}
		apart := connwait.Apart(ctx)
		refusedIn(apart, bounds.Later)
		refusedIn(apart, 0)
		refusedIn(connwait.Apart(ctx), bounds.Later)
		refusedIn(ctx, bounds.Later)
		refusedIn(ctx, 0)

		timing.Unbound()
		wait := connwait.Begin(ctx, timing, bounds, connwait.NewPlaces(1))
		defer wait.End(true)
		stillWaits(t, wait, 10*bounds.Later)
	})
}

func TestAWaitOnceTheAnswerHasBegunIsRefusedOnlyAfterARefusal(t *testing.T) {
	t.Parallel()
	refusedOn := func(t *testing.T, ctx context.Context, timing *accesslog.Timing) {
		wait := connwait.Begin(ctx, timing, bounds, connwait.NewPlaces(1))
		defer wait.End(false)
		<-wait.Done()
		if _, refused := connwait.Refused(wait.Err()); !refused {
			t.Errorf("the wait before the answer ended with %v, want a refusal", wait.Err())
		}
	}
	for name, row := range map[string]struct {
		before  func(t *testing.T, ctx context.Context, timing *accesslog.Timing)
		status  int
		refused bool
	}{
		"the refusal of its first wait": {refusedOn, http.StatusTooManyRequests, true},
		"the refusal of a later wait": {func(t *testing.T, ctx context.Context, timing *accesslog.Timing) {
			timing.NoteStart()
			refusedOn(t, ctx, timing)
		}, http.StatusServiceUnavailable, true},
		"the refusal of a wait that its caller ended": {func(_ *testing.T, ctx context.Context, timing *accesslog.Timing) {
			timing.NoteStart()
			_ = connwait.Refuse(ctx)
		}, http.StatusServiceUnavailable, true},
		"an answer without what its refused wait was for": {func(t *testing.T, ctx context.Context, timing *accesslog.Timing) {
			refusedOn(t, connwait.Apart(ctx), timing)
		}, http.StatusOK, false},
		"a failure of its own": {func(*testing.T, context.Context, *accesslog.Timing) {}, http.StatusConflict, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				accesslog.HandlerOn("/r", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					timing := accesslog.TimingOf(r.Context())
					row.before(t, r.Context(), timing)
					w.WriteHeader(row.status)
					wait := connwait.Begin(r.Context(), timing, bounds, connwait.NewPlaces(1))
					defer wait.End(false)
					if _, refused := connwait.Refused(wait.Err()); refused != row.refused {
						t.Fatalf("the wait after the answer began is refused at once: %t, want %t", refused, row.refused)
					}
					if !row.refused {
						stillWaits(t, wait, 10*bounds.Later)
					}
				}), nil, slog.New(slog.DiscardHandler), nil).
					ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/r", nil))
			})
		})
	}
}

func TestAWaitWhoseClientLeavesKeepsTheClientsError(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		client, leave := context.WithCancel(t.Context())
		ctx := requestOn(client)
		wait := connwait.Begin(ctx, accesslog.TimingOf(ctx), bounds, connwait.NewPlaces(1))
		defer wait.End(false)
		leave()
		<-wait.Done()
		if !errors.Is(wait.Err(), context.Canceled) {
			t.Errorf("the wait ended with %v, want the client's cancel", wait.Err())
		}
		ended := connwait.Begin(ctx, accesslog.TimingOf(ctx), bounds, connwait.NewPlaces(1))
		defer ended.End(false)
		if !errors.Is(ended.Err(), context.Canceled) {
			t.Errorf("a wait begun after the client left gives %v, want the client's cancel", ended.Err())
		}
	})
}

func TestARefusedWaitEndsTheWorkBesideIt(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		wait func(ctx context.Context, timing *accesslog.Timing) (wait context.Context, end func())
	}{
		{"a wait of its own", func(ctx context.Context, timing *accesslog.Timing) (context.Context, func()) {
			wait := connwait.Begin(ctx, timing, bounds, connwait.NewPlaces(1))
			return wait, func() { wait.End(false) }
		}},
		{"a shared read's wait", func(ctx context.Context, _ *accesslog.Timing) (context.Context, func()) {
			read := &connwait.Shared{}
			read.Begin(bounds)
			return read.Join(ctx)
		}},
		{"a wait on a context that outlives it", func(ctx context.Context, timing *accesslog.Timing) (context.Context, func()) {
			wait := connwait.Begin(context.WithoutCancel(ctx), timing, bounds, connwait.NewPlaces(1))
			return wait, func() { wait.End(false) }
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				ctx, timing := request(t)
				work, stop := connwait.EndOnRefusal(ctx)
				defer stop()
				beside, stopBeside := context.WithTimeout(work, time.Hour)
				defer stopBeside()
				wait, end := row.wait(work, timing)
				defer end()
				refusedAfter(t, wait, bounds.First, false)
				<-beside.Done()
				if _, refused := connwait.Refused(context.Cause(beside)); !refused {
					t.Errorf("the read beside the refused one ended with the cause %v, want the refusal", context.Cause(beside))
				}
				if err := ctx.Err(); err != nil {
					t.Errorf("the refusal ended the request itself: %v", err)
				}
			})
		})
	}
}

func TestOnlyARefusedWaitEndsTheWorkBesideItAsRefused(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		client, leave := context.WithCancel(t.Context())
		ctx := requestOn(client)
		timing := accesslog.TimingOf(ctx)
		work, stop := connwait.EndOnRefusal(ctx)
		defer stop()
		connwait.Begin(work, timing, bounds, connwait.NewPlaces(1)).End(true)
		timing.NoteCommit()
		wait := connwait.Begin(work, timing, bounds, connwait.NewPlaces(1))
		defer wait.End(false)
		stillWaits(t, wait, 10*bounds.Later)
		if err := work.Err(); err != nil {
			t.Fatalf("a wait after the commit ended the work with %v", err)
		}
		leave()
		<-wait.Done()
		if _, refused := connwait.Refused(context.Cause(work)); refused || !errors.Is(context.Cause(work), context.Canceled) {
			t.Errorf("the work of a client that left ended with the cause %v, want the client's cancel", context.Cause(work))
		}
	})
}

func TestARequestWaitsForItsRecordOnlyUntilAWaitOfItIsRefused(t *testing.T) {
	t.Parallel()
	refuse := func(ctx context.Context) { _ = connwait.Refuse(ctx) }
	for name, row := range map[string]struct {
		before, during func(ctx context.Context)
		leaves         bool
		onItsOwn       bool
		waits          time.Duration
	}{
		"no wait is refused":                          {waits: 3 * time.Second},
		"a wait was refused before":                   {before: refuse},
		"another wait is refused meanwhile":           {during: refuse, waits: time.Second},
		"another wait of a part is refused meanwhile": {during: func(ctx context.Context) { refuse(connwait.Apart(ctx)) }, waits: 3 * time.Second},
		"the client leaves":                           {leaves: true, waits: 3 * time.Second},
		"the server admits no more work":              {before: refuse, onItsOwn: true, waits: 3 * time.Second},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				ctx, leave := context.WithCancel(requestOn(t.Context()))
				defer leave()
				ctx = connwait.WithRecordsBeside(ctx, func(record func()) bool {
					if !row.onItsOwn {
						go record()
					}
					return !row.onItsOwn
				})
				if row.before != nil {
					row.before(ctx)
				}
				if row.during != nil {
					time.AfterFunc(time.Second, func() { row.during(ctx) })
				}
				if row.leaves {
					time.AfterFunc(time.Second, leave)
				}
				began, kept := time.Now(), make(chan error, 1)
				ended := connwait.KeepRecord(ctx, func(record context.Context) {
					if accesslog.TimingOf(record) != nil {
						kept <- errors.New("the record's waits have the bounds of its request")
						return
					}
					select {
					case <-record.Done():
						kept <- record.Err()
					case <-time.After(3 * time.Second):
						kept <- nil
					}
				})
				if waited := time.Since(began); waited != row.waits || ended != (row.waits == 3*time.Second) {
					t.Errorf("the request waited %s for its record, which had ended: %t, want %s", waited, ended, row.waits)
				}
				if err := <-kept; err != nil {
					t.Errorf("the record was not made: %v", err)
				}
			})
		})
	}
}

func TestEachRequestThatJoinsASharedReadHasItsOwnBound(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		read := &connwait.Shared{}
		read.Begin(bounds)
		first, leaveFirst := read.Join(requestOn(t.Context()))
		defer leaveFirst()
		time.Sleep(500 * time.Millisecond)
		second, leaveSecond := read.Join(requestOn(t.Context()))
		defer leaveSecond()
		refusedAfter(t, first, 500*time.Millisecond, false)
		refusedAfter(t, second, 500*time.Millisecond, false)
		unrequested, leave := read.Join(t.Context())
		defer leave()
		stillWaits(t, unrequested, time.Hour)
	})
}

func TestAJoinedRequestsBoundRunsOnlyWhileTheReadWaitsForAConnection(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		read := &connwait.Shared{}
		joined, leave := read.Join(requestOn(t.Context()))
		defer leave()
		stillWaits(t, joined, time.Minute)
		read.Begin(bounds)
		stillWaits(t, joined, 900*time.Millisecond)
		read.End()
		stillWaits(t, joined, time.Minute)
		read.Begin(bounds)
		refusedAfter(t, joined, 100*time.Millisecond, false)
		read.End()
	})
}

func TestARenewalEndsTheBoundOfEachRequestThatJoinedIt(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		read := &connwait.Shared{}
		joined, leave := read.Join(requestOn(t.Context()))
		defer leave()
		read.Begin(bounds)
		read.End()
		connwait.Unbound(read.Carry(t.Context()))
		read.Begin(bounds)
		defer read.End()
		late, leaveLate := read.Join(requestOn(t.Context()))
		defer leaveLate()
		stillWaits(t, joined, time.Minute)
		stillWaits(t, late, time.Minute)
	})
}

func TestAReadInsideASharedReadPassesItsWaitsOn(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		outer, inner := &connwait.Shared{}, &connwait.Shared{}
		ctx := requestOn(t.Context())
		joined, leave := outer.Join(ctx)
		defer leave()
		outerCtx := outer.Carry(ctx)
		inner.Begin(bounds)
		nested, leaveInner := inner.Join(outerCtx)
		if nested != outerCtx {
			t.Error("a shared read waits for another on a context with a bound of its own")
		}
		stillWaits(t, joined, 900*time.Millisecond)
		inner.End()
		stillWaits(t, joined, time.Minute)
		inner.Begin(bounds)
		leaveInner()
		stillWaits(t, joined, time.Minute)
		_, leaveInner = inner.Join(outerCtx)
		defer leaveInner()
		connwait.Unbound(inner.Carry(outerCtx))
		stillWaits(t, joined, time.Minute)
	})
}

func TestAGroupRunsOneReadUnderEachCallersOwnBound(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var reads connwait.Group
		runs, free := 0, make(chan struct{})
		read := func(ctx context.Context) (any, error) {
			runs++
			shared := connwait.SharedOf(ctx)
			shared.Begin(bounds)
			<-free
			shared.End()
			return runs, ctx.Err()
		}
		client, clientLeaves := context.WithCancel(t.Context())
		firstAnswers, first, leaveFirst := reads.DoChan(requestOn(client), "key", read)
		defer leaveFirst()
		synctest.Wait()
		time.Sleep(500 * time.Millisecond)
		answers, second, leaveSecond := reads.DoChan(requestOn(t.Context()), "key", read)
		defer leaveSecond()
		refusedAfter(t, first, 500*time.Millisecond, false)
		clientLeaves()
		stillWaits(t, second, 400*time.Millisecond)
		close(free)
		for _, answered := range []<-chan singleflight.Result{firstAnswers, answers} {
			if got := <-answered; got.Err != nil || got.Val != 1 {
				t.Errorf("the read answered %v, %v, want its first run's answer", got.Val, got.Err)
			}
		}
		again, _, leaveThird := reads.DoChan(requestOn(t.Context()), "key", read)
		defer leaveThird()
		if got := <-again; got.Val != 2 {
			t.Errorf("a caller after the read's end got %v, want a run of its own", got.Val)
		}
	})
}

func TestASharedReadEndsOnceEachRequestThatWaitsForItWasRefused(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		drive func(t *testing.T, join func(context.Context) (context.Context, func()))
		ends  bool
	}{
		{"its one request was refused", func(t *testing.T, join func(context.Context) (context.Context, func())) {
			joined, leave := join(requestOn(t.Context()))
			refusedAfter(t, joined, bounds.First, false)
			leave()
		}, true},
		{"a request that came later still waits", func(t *testing.T, join func(context.Context) (context.Context, func())) {
			first, leaveFirst := join(requestOn(t.Context()))
			time.Sleep(bounds.First / 2)
			_, leaveSecond := join(requestOn(t.Context()))
			t.Cleanup(leaveSecond)
			refusedAfter(t, first, bounds.First/2, false)
			leaveFirst()
		}, false},
		{"work of the server still waits", func(t *testing.T, join func(context.Context) (context.Context, func())) {
			joined, leave := join(requestOn(t.Context()))
			_, leaveWork := join(t.Context())
			t.Cleanup(leaveWork)
			refusedAfter(t, joined, bounds.First, false)
			leave()
		}, false},
		{"the client of its one request left", func(t *testing.T, join func(context.Context) (context.Context, func())) {
			client, leaves := context.WithCancel(t.Context())
			joined, leave := join(requestOn(client))
			leaves()
			<-joined.Done()
			leave()
		}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				var reads connwait.Group
				runs, free := 0, make(chan struct{})
				read := func(ctx context.Context) (any, error) {
					runs++
					run := runs
					shared := connwait.SharedOf(ctx)
					shared.Begin(bounds)
					select {
					case <-ctx.Done():
						shared.End()
					case <-free:
						shared.End()
						connwait.Unbound(ctx)
					}
					return run, ctx.Err()
				}
				var answers []<-chan singleflight.Result
				tc.drive(t, func(ctx context.Context) (context.Context, func()) {
					answered, joined, leave := reads.DoChan(ctx, "key", read)
					synctest.Wait()
					answers = append(answers, answered)
					return joined, leave
				})
				next, _, leaveNext := reads.DoChan(requestOn(t.Context()), "key", read)
				defer leaveNext()
				synctest.Wait()
				close(free)
				for _, answered := range answers {
					if _, ended := connwait.Refused((<-answered).Err); ended != tc.ends {
						t.Errorf("the read ended as one that no request waits for: %t, want %t", ended, tc.ends)
					}
				}
				wantRun := 1
				if tc.ends {
					wantRun = 2
				}
				if got := <-next; got.Err != nil || got.Val != wantRun {
					t.Errorf("a request that came after the refusal got %v, %v, want the answer of run %d", got.Val, got.Err, wantRun)
				}
			})
		})
	}
}

func TestAReadWhoseRequestsWereAllRefusedEndsBeforeItsFirstWriteIsSent(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct {
		start func(*accesslog.Timing)
		after time.Duration
		later bool
	}{
		"a new request":              {func(*accesslog.Timing) {}, bounds.First, false},
		"a request that had started": {(*accesslog.Timing).NoteStart, bounds.Later, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				read := &connwait.Shared{}
				ctx := read.Carry(t.Context())
				asking, timing := request(t)
				row.start(timing)
				joined, leave := read.Join(asking)
				defer leave()
				read.Begin(bounds)
				refusedAfter(t, joined, row.after, row.later)
				read.End()
				wanted, done := connwait.WhileWanted(ctx)
				defer done()
				connwait.Unbound(ctx)
				if refused, ok := connwait.Refused(connwait.EndedOnRefusal(wanted)); !ok || refused.Later != row.later {
					t.Errorf("the read of a request that was told that nothing is stored ended with %v, want a refusal with Later %t", context.Cause(wanted), row.later)
				}
			})
		})
	}
}

func TestASharedReadGoesOnWhileOneRequestWaitsForItWhoeverLeaves(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		read := &connwait.Shared{}
		wanted, done := connwait.WhileWanted(read.Carry(t.Context()))
		defer done()
		read.Begin(bounds)
		refused, leaveRefused := read.Join(requestOn(t.Context()))
		time.Sleep(bounds.First / 2)
		waits, leaveWaiting := read.Join(requestOn(t.Context()))
		defer leaveWaiting()
		client, leaves := context.WithCancel(t.Context())
		_, leaveClient := read.Join(requestOn(client))
		refusedAfter(t, refused, bounds.First/2, false)
		leaves()
		leaveClient()
		leaveRefused()
		if connwait.EndedOnRefusal(wanted) != nil || waits.Err() != nil {
			t.Errorf("a read that one request still waits for ended: %v, %v", context.Cause(wanted), waits.Err())
		}
	})
}

func TestASharedReadThatHasStoredSomethingGoesOnOnceItsRequestsHaveLeft(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		read := &connwait.Shared{}
		ctx := read.Carry(t.Context())
		wanted, done := connwait.WhileWanted(ctx)
		defer done()
		read.Begin(bounds)
		refused, leaveRefused := read.Join(requestOn(t.Context()))
		time.Sleep(bounds.First / 2)
		client, leaves := context.WithCancel(t.Context())
		_, leaveClient := read.Join(requestOn(client))
		refusedAfter(t, refused, bounds.First/2, false)
		read.End()
		connwait.Unbound(ctx)
		leaves()
		leaveClient()
		leaveRefused()
		if connwait.EndedOnRefusal(wanted) != nil {
			t.Errorf("a read that has stored something ended: %v", context.Cause(wanted))
		}
	})
}

func TestAReadThatEndsLateLeavesTheNewerReadToItsCallers(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var reads connwait.Group
		runs, slow, free := 0, make(chan struct{}), make(chan struct{})
		read := func(ctx context.Context) (any, error) {
			runs++
			run := runs
			if run == 1 {
				shared := connwait.SharedOf(ctx)
				shared.Begin(bounds)
				<-ctx.Done()
				shared.End()
				<-slow
				return run, ctx.Err()
			}
			<-free
			return run, nil
		}
		ended, first, leaveFirst := reads.DoChan(requestOn(t.Context()), "key", read)
		refusedAfter(t, first, bounds.First, false)
		leaveFirst()
		second, _, leaveSecond := reads.DoChan(requestOn(t.Context()), "key", read)
		defer leaveSecond()
		synctest.Wait()
		close(slow)
		<-ended
		synctest.Wait()
		third, _, leaveThird := reads.DoChan(requestOn(t.Context()), "key", read)
		defer leaveThird()
		synctest.Wait()
		close(free)
		if two, three := <-second, <-third; two.Val != 2 || three.Val != 2 {
			t.Errorf("the requests after the ended read got the answers of runs %v and %v, want run 2 for both", two.Val, three.Val)
		}
	})
}

func TestWorkBesideTheRequestsJoinsNoReadThatARequestBegan(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var reads connwait.Group
		request, beside := requestOn(t.Context()), connwait.BesideRequests(t.Context())
		runs, free := 0, make(chan struct{})
		count := func(context.Context) (any, error) { runs++; return runs, nil }
		held := func(ctx context.Context) (any, error) { <-free; return count(ctx) }
		answerOf := func(who string, answers <-chan singleflight.Result) any {
			t.Helper()
			synctest.Wait()
			select {
			case got := <-answers:
				return got.Val
			default:
				t.Errorf("%s waits for a read that somebody else began", who)
				return nil
			}
		}

		requests, _, leave := reads.DoChan(request, "key", held)
		defer leave()
		synctest.Wait()
		own, _, leaveOwn := reads.DoChan(beside, "key", count)
		defer leaveOwn()
		if got := answerOf("work beside the requests", own); got != 1 {
			t.Errorf("work beside the requests got the answer of run %v, want 1, its own", got)
		}
		joined, _, leaveJoined := reads.DoChanForAll(beside, "key", count)
		defer leaveJoined()
		close(free)
		for who, answers := range map[string]<-chan singleflight.Result{"the request": requests, "work beside the requests that must not run twice": joined} {
			if got := answerOf(who, answers); got != 2 {
				t.Errorf("%s got the answer of run %v, want 2, the one that the request began", who, got)
			}
		}
	})
}

func TestBoundsThatNoWaitCouldKeepAreRefused(t *testing.T) {
	t.Parallel()
	for _, refused := range []connwait.Bounds{{}, {First: time.Second}, {First: 2 * time.Second, Later: time.Second}, {First: -1, Later: 1}} {
		if refused.Check() == nil {
			t.Errorf("the bounds %+v pass", refused)
		}
	}
	if err := connwait.DefaultBounds.Check(); err != nil {
		t.Errorf("the default bounds: %v", err)
	}
}
