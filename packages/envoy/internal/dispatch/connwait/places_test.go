package connwait_test

import (
	"context"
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
		if got := connwait.Begin(ctx, timing, bounds, places, nil).End(true); got != places {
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
		wait := connwait.Begin(ctx, timing, bounds, places, nil)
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
		if connwait.Begin(ctx, timing, bounds, places, nil).End(true) != places || time.Since(began) != 0 {
			t.Errorf("a started request waited %s in line, want none", time.Since(began))
		}
		wantCounts(t, "above the size", places, 3, 0)

		ctx, timing = request(t)
		let := make(chan *connwait.Wait, 1)
		go func() { let <- connwait.Begin(ctx, timing, bounds, places, nil) }()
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
		shared := &connwait.Shared{}
		_, leave := shared.Join(ctx)
		shared.Begin(bounds)
		shared.End(true)
		leave()
		if !timing.Connected() {
			t.Fatal("control: the shared read did not connect the request that joined it")
		}
		began := time.Now()
		wait := connwait.Begin(ctx, timing, bounds, places, nil)
		if refused, ok := connwait.Refused(wait.Err()); !ok || refused.Later || time.Since(began) != bounds.First {
			t.Errorf("it waited %s and ended with %v, want the refusal of a first wait after %s", time.Since(began), wait.Err(), bounds.First)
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
			connwait.Begin(ctx, timing, bounds, places, nil).End(false)
		}, false},
		"at a later wait of a read that it shares": {func(_ context.Context, _ *accesslog.Timing, _ *connwait.Places, signIn *connwait.Shared) {
			signIn.Begin(bounds)
			time.Sleep(bounds.Later + time.Millisecond)
			signIn.End(false)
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
					signIn.End(true)
					row.refuse(ctx, timing, places, signIn)

					again := connwait.Begin(ctx, timing, bounds, places, nil)
					defer again.End(false)
					next := &connwait.Shared{}
					joined, leaveNext := next.Join(ctx)
					defer leaveNext()
					next.Begin(bounds)
					defer next.End(false)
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
		go func() { let <- connwait.Begin(ctx, timing, bounds, places, nil) }()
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
		end  func(places *connwait.Places, leave context.CancelFunc)
	}{
		{name: "the client leaves in line", end: func(_ *connwait.Places, leave context.CancelFunc) { leave() }},
		{name: "the client leaves as the place comes free", end: func(places *connwait.Places, leave context.CancelFunc) { leave(); places.GiveBack() }},
		{name: "the place comes free as the client leaves", end: func(places *connwait.Places, leave context.CancelFunc) { places.GiveBack(); leave() }},
		{name: "the place comes free as the bound passes", end: func(places *connwait.Places, _ context.CancelFunc) { time.Sleep(bounds.First); places.GiveBack() }},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				places := connwait.NewPlaces(1)
				giveBack := holdPlaces(t, places, 1)
				ctx, leave := context.WithCancel(t.Context())
				ctx = requestOn(ctx)
				ended := make(chan struct{})
				go func() {
					defer close(ended)
					connwait.Begin(ctx, accesslog.TimingOf(ctx), bounds, places, nil).End(false)
				}()
				synctest.Wait()
				row.end(places, leave)
				<-ended
				if places.Counts().Taken == 1 {
					giveBack()
				}
				leave()
				wantCounts(t, "at the end", places, 0, 0)
			})
		})
	}
}

func TestARequestLetInFromTheLineHasTimeToConnect(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		places := connwait.NewPlaces(1)
		giveBack := holdPlaces(t, places, 1)
		ctx, timing := request(t)
		let := make(chan *connwait.Wait, 1)
		go func() { let <- connwait.Begin(ctx, timing, bounds, places, nil) }()
		time.Sleep(bounds.First - time.Millisecond)
		giveBack()
		wait := <-let
		stillWaits(t, wait, bounds.First/2-time.Millisecond)
		refusedAfter(t, wait, time.Millisecond, false)
		wait.End(false)
		wantCounts(t, "once it got no connection", places, 0, 0)
	})
}

func TestANewRequestIsLetInOnlyWhileThePoolThatItGoesOnToHasRoom(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		first, next := connwait.NewPlaces(4), connwait.NewPlaces(1)
		giveBack := holdPlaces(t, next, 1)
		ctx, timing := request(t)
		wait := connwait.Begin(ctx, timing, bounds, first, next)
		if _, ok := connwait.Refused(wait.Err()); !ok {
			t.Errorf("it was let in beside a full next pool: %v", wait.Err())
		}
		wait.End(false)
		wantCounts(t, "the first pool after the refusal", first, 0, 0)
		wantCounts(t, "the next pool after the refusal", next, 1, 0)
		giveBack()

		for nth := 1; nth <= 2; nth++ {
			ctx, timing := request(t)
			if connwait.Begin(ctx, timing, bounds, first, next).End(true) != first {
				t.Fatal("a new request beside two free pools was not let in")
			}
			wantCounts(t, "the first pool while the requests are on their way", first, nth, 0)
			wantCounts(t, "the next pool while the requests are on their way", next, 0, 0)
			defer func() {
				first.GiveBack()
				if connwait.Begin(ctx, timing, bounds, next, nil).End(true) != next {
					t.Error("a request that has started got no place at the next pool")
				}
			}()
		}
	})
}

// TestANewRequestHoldsNoPlaceWhileItStandsInAnotherLine fills each of two pools in turn. The new
// request that needs both stands at the full one and leaves the other to others.
func TestANewRequestHoldsNoPlaceWhileItStandsInAnotherLine(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		first, next := connwait.NewPlaces(1), connwait.NewPlaces(1)
		leaveFirst := holdPlaces(t, first, 1)
		ctx, timing := request(t)
		let := make(chan *connwait.Wait)
		go func() { let <- connwait.Begin(ctx, timing, bounds, first, next) }()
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
				first, next := connwait.NewPlaces(1), connwait.NewPlaces(1)
				holdPlaces(t, first, held)
				holdPlaces(t, next, 1)
				ctx, timing := request(t)
				let := make(chan *connwait.Wait)
				go func() { let <- connwait.Begin(ctx, timing, bounds, first, next) }()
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
