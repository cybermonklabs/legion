package connwait_test

import (
	"context"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/connwait"
)

func wantCounts(t *testing.T, what string, places *connwait.Places, taken, waiting int) {
	t.Helper()
	if got := places.Counts(); got.Taken != taken || got.Waiting != waiting {
		t.Errorf("%s: %d places are taken and %d requests wait for one, want %d and %d", what, got.Taken, got.Waiting, taken, waiting)
	}
}

func holdPlaces(t *testing.T, places *connwait.Places, count int) (giveBack func()) {
	t.Helper()
	for range count {
		ctx, timing := request(t)
		timing.NoteStart()
		if got := connwait.Begin(ctx, timing, bounds, places).End(true); got != places {
			t.Fatal("a wait that got its connection hands over no place")
		}
	}
	return places.GiveBack
}

func TestANewRequestIsLetInOnlyBelowTheSizeAndAStartedOneAlways(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		places := connwait.NewPlaces(2)
		giveBack := holdPlaces(t, places, 2)

		ctx, timing := request(t)
		wait := connwait.Begin(ctx, timing, bounds, places)
		if refused, ok := connwait.Refused(wait.Err()); !ok || refused.Later {
			t.Errorf("a new request beside a full pool ended with %v, want the refusal of a first wait", wait.Err())
		}
		if waited := timing.UnconnectedWait(); wait.End(false) != nil || waited != 0 {
			t.Errorf("a refused wait handed over a place, or counted %s before its end", waited)
		}
		if waited := timing.UnconnectedWait(); waited != bounds.First {
			t.Errorf("the wait in line counts as %s before the first connection, want %s", waited, bounds.First)
		}
		wantCounts(t, "after the refusal", places, 2, 0)

		ctx, timing = request(t)
		timing.NoteStart()
		began := time.Now()
		if connwait.Begin(ctx, timing, bounds, places).End(true) != places || time.Since(began) != 0 {
			t.Errorf("a started request waited %s in line, want none", time.Since(began))
		}
		wantCounts(t, "above the size", places, 3, 0)

		ctx, timing = request(t)
		let := make(chan *connwait.Wait, 1)
		go func() { let <- connwait.Begin(ctx, timing, bounds, places) }()
		synctest.Wait()
		giveBack()
		synctest.Wait()
		wantCounts(t, "at the size", places, 2, 1)
		giveBack()
		if wait := <-let; wait.Err() != nil || wait.End(true) != places {
			t.Errorf("the new request was not let in once a place came free: %v", wait.Err())
		}
		wantCounts(t, "once it is let in", places, 2, 0)
	})
}

func TestARequestThatASharedReadConnectedIsStillANewOne(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		places := connwait.NewPlaces(1)
		holdPlaces(t, places, 1)
		ctx, timing := request(t)
		signIn := &connwait.Shared{}
		_, leave := signIn.Join(ctx)
		signIn.Begin(bounds)
		time.Sleep(bounds.First / 4)
		signIn.End()
		leave()
		began := time.Now()
		wait := connwait.Begin(ctx, timing, bounds, places)
		if refused, ok := connwait.Refused(wait.Err()); !ok || refused.Later || time.Since(began) != bounds.First*3/4 {
			t.Errorf("it waited %s and ended with %v, want the refusal of a first wait after the %s that were left", time.Since(began), wait.Err(), bounds.First*3/4)
		}
		wait.End(false)
	})
}

// TestARefusedRequestIsToldTheSameHoweverItsRefusalReachesItsAnswer: many reads log their refusal and go on, so the
// answer can rest on what the request remembers, or on the refusal of a later wait.
func TestARefusedRequestIsToldTheSameHoweverItsRefusalReachesItsAnswer(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct {
		refuse func(ctx context.Context, timing *accesslog.Timing, places *connwait.Places, signIn *connwait.Shared)
		later  bool
	}{
		"in the line of new requests": {func(ctx context.Context, timing *accesslog.Timing, places *connwait.Places, _ *connwait.Shared) {
			connwait.Begin(ctx, timing, bounds, places).End(false)
		}, false},
		"at a second wait of a read that it shares": {func(_ context.Context, _ *accesslog.Timing, _ *connwait.Places, signIn *connwait.Shared) {
			signIn.Begin(bounds)
			time.Sleep(bounds.First + time.Millisecond)
			signIn.End()
		}, false},
		"at a wait of a read that it shares, once it has started": {func(_ context.Context, timing *accesslog.Timing, _ *connwait.Places, signIn *connwait.Shared) {
			timing.NoteStart()
			signIn.Begin(bounds)
			time.Sleep(bounds.Later + time.Millisecond)
			signIn.End()
		}, true},
	} {
		for of, part := range map[string]func(context.Context) context.Context{
			"the request":                          func(ctx context.Context) context.Context { return ctx },
			"a part of it that answers for itself": connwait.Apart,
		} {
			t.Run(name+", "+of, func(t *testing.T) {
				t.Parallel()
				synctest.Test(t, func(t *testing.T) {
					places := connwait.NewPlaces(1)
					holdPlaces(t, places, 1)
					ctx, timing := request(t)
					ctx = part(ctx)
					signIn := &connwait.Shared{}
					_, leave := signIn.Join(ctx)
					defer leave()
					signIn.Begin(bounds)
					signIn.End()
					row.refuse(ctx, timing, places, signIn)

					again := connwait.Begin(ctx, timing, bounds, places)
					defer again.End(false)
					next := &connwait.Shared{}
					joined, leaveNext := next.Join(ctx)
					defer leaveNext()
					next.Begin(bounds)
					defer next.End()
					for what, err := range map[string]error{
						"what the request remembers": connwait.RefusedBefore(ctx),
						"its next wait":              again.Err(),
						"its wait for another read":  joined.Err(),
					} {
						if refused, ok := connwait.Refused(err); !ok || refused.Later != row.later {
							t.Errorf("%s is %v, want a refusal with Later %t", what, err, row.later)
						}
					}
				})
			})
		}
	}
}

func TestEachReadOfARequestThatStartsLeavesTheLine(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		places := connwait.NewPlaces(1)
		holdPlaces(t, places, 1)
		ctx, timing := request(t)
		let := make(chan *connwait.Wait, 1)
		go func() { let <- connwait.Begin(ctx, timing, bounds, places) }()
		synctest.Wait()
		wantCounts(t, "a read in line", places, 1, 1)
		timing.NoteStart()
		if wait := <-let; wait.Err() != nil || wait.End(true) != places {
			t.Errorf("a read of a request that has started stood in line until %v", wait.Err())
		}
		wantCounts(t, "once its request has started", places, 2, 0)
	})
}

func TestAPlaceIsGivenBackHoweverItsWaitEnds(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		left int
		end  func(places *connwait.Places, leave context.CancelFunc)
	}{
		{name: "the client leaves in line", left: 1, end: func(_ *connwait.Places, leave context.CancelFunc) { leave() }},
		{name: "the client leaves as the place comes free", end: func(places *connwait.Places, leave context.CancelFunc) { leave(); places.GiveBack() }},
		{name: "the place comes free as the client leaves", end: func(places *connwait.Places, leave context.CancelFunc) { places.GiveBack(); leave() }},
		{name: "the place comes free as the bound passes", end: func(places *connwait.Places, _ context.CancelFunc) { time.Sleep(bounds.First); places.GiveBack() }},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				places := connwait.NewPlaces(1)
				holdPlaces(t, places, 1)
				ctx, leave := context.WithCancel(t.Context())
				ctx = requestOn(ctx)
				ended := make(chan struct{})
				go func() {
					defer close(ended)
					connwait.Begin(ctx, accesslog.TimingOf(ctx), bounds, places).End(false)
				}()
				synctest.Wait()
				row.end(places, leave)
				<-ended
				leave()
				wantCounts(t, "at the end", places, row.left, 0)
			})
		})
	}
}

func TestARequestLetInFromTheLineHasTimeToConnect(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct{ before, inLine, left time.Duration }{
		"at the end of its bound":                   {0, bounds.First - time.Millisecond, bounds.First / 2},
		"early in its bound":                        {0, bounds.First / 10, bounds.First * 9 / 10},
		"after a wait that had used a part of it":   {bounds.First * 2 / 10, bounds.First / 10, bounds.First * 7 / 10},
		"after a wait that had used the most of it": {bounds.First * 8 / 10, bounds.First / 10, bounds.First / 2},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				places := connwait.NewPlaces(1)
				giveBack := holdPlaces(t, places, 1)
				ctx, timing := request(t)
				timing.AddUnconnectedWait(row.before)
				let := make(chan *connwait.Wait, 1)
				go func() { let <- connwait.Begin(ctx, timing, bounds, places) }()
				time.Sleep(row.inLine)
				giveBack()
				wait := <-let
				refusedAfter(t, wait, row.left, false)
				wait.End(false)
				wantCounts(t, "once it got no connection", places, 0, 0)
			})
		})
	}
}

func twoPools(own, next int) (first, second *connwait.Places) {
	var set connwait.PlaceSet
	return set.New(own), set.New(next)
}

func onwards(t *testing.T, next *connwait.Places) (context.Context, *accesslog.Timing) {
	t.Helper()
	ctx, timing := request(t)
	return connwait.GoesOnTo(ctx, next), timing
}

func TestANewRequestIsLetInOnlyWhileThePoolThatItGoesOnToHasRoom(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		first, next := twoPools(4, 1)
		giveBack := holdPlaces(t, next, 1)
		ctx, timing := onwards(t, next)
		wait := connwait.Begin(ctx, timing, bounds, first)
		if _, ok := connwait.Refused(wait.Err()); !ok {
			t.Errorf("it was let in beside a full next pool: %v", wait.Err())
		}
		wait.End(false)
		wantCounts(t, "the first pool after the refusal", first, 0, 0)
		wantCounts(t, "the next pool after the refusal", next, 1, 0)

		giveBack()
		ctx, timing = onwards(t, next)
		if connwait.Begin(ctx, timing, bounds, first).End(true) != first {
			t.Error("a new request beside two free pools was not let in")
		}
		wantCounts(t, "the first pool while the request is on its way", first, 1, 0)
		wantCounts(t, "the next pool while the request is on its way", next, 0, 0)
		first.GiveBack()
		if connwait.Begin(ctx, timing, bounds, next).End(true) != next {
			t.Error("a request that has started got no place at the next pool")
		}
		wantCounts(t, "the next pool once it is there", next, 1, 0)
	})
}

// TestOneFreePlaceLetsInOneRequestUntilThatOneNeedsItNoMore lets one of two requests in, which has the next pool's only
// place from then on, and then ends that in each way.
func TestOneFreePlaceLetsInOneRequestUntilThatOneNeedsItNoMore(t *testing.T) {
	t.Parallel()
	type letIn struct {
		ctx    context.Context
		timing *accesslog.Timing
		wait   *connwait.Wait
		leave  context.CancelFunc
		next   *connwait.Places
	}
	for name, row := range map[string]struct {
		end   func(one letIn)
		after time.Duration
	}{
		"it comes there and goes": {func(one letIn) {
			one.wait.End(true).GiveBack()
			connwait.Begin(one.ctx, one.timing, bounds, one.next).End(true).GiveBack()
		}, 0},
		"it ends before it comes there": {func(one letIn) { one.wait.End(true).GiveBack(); one.leave() }, 0},
		"it gets no connection":         {func(one letIn) { one.wait.End(false) }, 0},
		"it takes long to come there":   {func(one letIn) { one.wait.End(true).GiveBack() }, 50 * time.Millisecond},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				first, next := twoPools(4, 1)
				ctx, leave := context.WithCancel(t.Context())
				defer leave()
				ctx = connwait.GoesOnTo(requestOn(ctx), next)
				one := letIn{ctx, accesslog.TimingOf(ctx), nil, leave, next}
				one.wait = connwait.Begin(ctx, one.timing, bounds, first)
				let := make(chan *connwait.Wait, 1)
				go func() {
					ctx, timing := onwards(t, next)
					let <- connwait.Begin(ctx, timing, bounds, first)
				}()
				time.Sleep(50 * time.Millisecond)
				synctest.Wait()
				wantCounts(t, "the next pool while the first request is on its way", next, 0, 1)
				began := time.Now()
				row.end(one)
				if wait := <-let; wait.Err() != nil || time.Since(began) != row.after {
					t.Errorf("the second request waited %s more and ended with %v, want it let in after %s", time.Since(began), wait.Err(), row.after)
				}
				wantCounts(t, "the next pool once the second request is let in", next, 0, 0)
			})
		})
	}
}

func TestAPlaceGoesToTheRequestThatHasWaitedLongestOfThoseThatCanGoOn(t *testing.T) {
	t.Parallel()
	goOn := []bool{true, false, false, true, true, false}
	for name, row := range map[string]struct {
		atNext int
		order  []int
	}{
		"while the next pool has room": {0, []int{0, 1, 2, 3, 4, 5}},
		"while the next pool is full":  {len(goOn), []int{1, 2, 5}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				first, next := twoPools(1, len(goOn))
				giveBack := holdPlaces(t, first, 1)
				holdPlaces(t, next, row.atNext)
				let := make(chan int, len(goOn))
				for nth, goesOn := range goOn {
					go func() {
						ctx, timing := request(t)
						if goesOn {
							ctx = connwait.GoesOnTo(ctx, next)
						}
						wait := connwait.Begin(ctx, timing, bounds, first)
						if wait.Err() == nil {
							let <- nth
						}
						wait.End(wait.Err() == nil)
					}()
					synctest.Wait()
				}
				var order []int
				for range row.order {
					giveBack()
					synctest.Wait()
					if len(let) != 1 {
						t.Fatalf("one free place let %d requests in, want one", len(let))
					}
					order = append(order, <-let)
				}
				if !slices.Equal(order, row.order) {
					t.Errorf("the requests were let in as %v, want %v", order, row.order)
				}
				time.Sleep(bounds.First)
			})
		})
	}
}

// TestNoMoreRequestsComeToASmallPoolThanItHasConnections sends 2,000 requests, most of which go on to a second pool.
func TestNoMoreRequestsComeToASmallPoolThanItHasConnections(t *testing.T) {
	t.Parallel()
	const waiters, firstRead, read = 2000, 20 * time.Millisecond, 50 * time.Millisecond
	bounds := connwait.Bounds{First: time.Hour, Later: time.Hour}
	for name, size := range map[string]struct{ first, next int }{
		"one connection each":         {1, 1},
		"a small pool behind a large": {19, 2},
		"a large pool behind a small": {2, 19},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				first, next := twoPools(size.first, size.next)
				var mu sync.Mutex
				most := 0
				var running sync.WaitGroup
				for nth := range waiters {
					goesOn := nth%10 != 0
					running.Go(func() {
						ctx, timing := request(t)
						if goesOn {
							ctx = connwait.GoesOnTo(ctx, next)
						}
						places := connwait.Begin(ctx, timing, bounds, first).End(true)
						time.Sleep(firstRead)
						places.GiveBack()
						if !goesOn {
							return
						}
						places = connwait.Begin(ctx, timing, bounds, next).End(true)
						mu.Lock()
						most = max(most, next.Counts().Taken)
						mu.Unlock()
						time.Sleep(read)
						places.GiveBack()
					})
					synctest.Wait()
				}
				running.Wait()
				if most > size.next {
					t.Errorf("%d requests that had started were at the next pool at once, want no more than its %d connections", most, size.next)
				}
				wantCounts(t, "the first pool at the end", first, 0, 0)
				wantCounts(t, "the next pool at the end", next, 0, 0)
			})
		})
	}
}

// TestANewRequestHoldsNoPlaceWhileItStandsInAnotherLine fills each of two pools in turn. The new
// request that needs both stands at the full one and leaves the other to others.
func TestANewRequestHoldsNoPlaceWhileItStandsInAnotherLine(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		first, next := twoPools(1, 1)
		leaveFirst := holdPlaces(t, first, 1)
		ctx, timing := onwards(t, next)
		let := make(chan *connwait.Wait)
		go func() { let <- connwait.Begin(ctx, timing, bounds, first) }()
		synctest.Wait()
		wantCounts(t, "the full first pool", first, 1, 1)
		wantCounts(t, "the free next pool", next, 0, 0)

		leaveNext := holdPlaces(t, next, 1)
		leaveFirst()
		synctest.Wait()
		wantCounts(t, "the first pool, now free", first, 0, 0)
		wantCounts(t, "the next pool, now full", next, 1, 1)

		leaveNext()
		wait := <-let
		if wait.Err() != nil {
			t.Fatalf("it was not let in once both were free: %v", wait.Err())
		}
		wantCounts(t, "the first pool once it is let in", first, 1, 0)
		wantCounts(t, "the next pool once it is let in", next, 0, 0)
		wait.End(false)
		wantCounts(t, "the first pool at the end", first, 0, 0)
	})
}

// TestARequestThatStartsInALineGoesOn starts a request through another read of its own while it stands
// at either of its two pools, so it stands in no line from then on.
func TestARequestThatStartsInALineGoesOn(t *testing.T) {
	t.Parallel()
	for name, held := range map[string]int{"at its own pool": 1, "at the pool ahead": 0} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				first, next := twoPools(1, 1)
				holdPlaces(t, first, held)
				holdPlaces(t, next, 1)
				ctx, timing := onwards(t, next)
				let := make(chan *connwait.Wait)
				go func() { let <- connwait.Begin(ctx, timing, bounds, first) }()
				synctest.Wait()
				wantCounts(t, "its pool while it stands", first, held, held)
				wantCounts(t, "the pool ahead while it stands", next, 1, 1-held)
				timing.NoteStart()
				if got := (<-let).End(true); got != first {
					t.Error("the request that has started got no place at its pool")
				}
				wantCounts(t, "its pool", first, held+1, 0)
				wantCounts(t, "the pool ahead", next, 1, 0)
			})
		})
	}
}

func TestARequestWhoseWaitsHaveNoBoundTakesItsPlaceAtOnce(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		places := connwait.NewPlaces(1)
		holdPlaces(t, places, 1)
		ctx, timing := request(t)
		timing.Unbound()
		let := make(chan *connwait.Wait, 1)
		go func() { let <- connwait.Begin(ctx, timing, bounds, places) }()
		synctest.Wait()
		wantCounts(t, "a request without a bound beside a full pool", places, 2, 0)
		places.GiveBack()
		if wait := <-let; wait.End(true) != places {
			t.Errorf("the request without a bound got no place: %v", wait.Err())
		}
	})
}

// TestARequestThatSaysTwiceWhereItGoesOnIsExpectedThereOnce says it as a route does, before its credential is decided and
// again around its handler: the next pool has its place back once the request has come and gone.
func TestARequestThatSaysTwiceWhereItGoesOnIsExpectedThereOnce(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		first, next := twoPools(2, 1)
		ctx, timing := onwards(t, next)
		if got := connwait.Begin(ctx, timing, bounds, first).End(true); got != first {
			t.Fatal("the first request was not let in")
		}
		if got := connwait.Begin(connwait.GoesOnTo(ctx, next), timing, bounds, next).End(true); got != next {
			t.Fatal("the first request did not come to the next pool")
		}
		next.GiveBack()
		ctx, timing = onwards(t, next)
		let := make(chan *connwait.Wait, 1)
		go func() { let <- connwait.Begin(ctx, timing, bounds, first) }()
		synctest.Wait()
		wantCounts(t, "once the next pool is free again", first, 2, 0)
		(<-let).End(false)
	})
}
