package roleservice_test

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/internal/roleservice/storetest"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

type waiter struct {
	name     string
	do       func(s *scene) string
	service  string
	listener string
}

func orListener(result string, err error) string {
	if errors.Is(err, roleservice.ErrListenerServes) {
		return "listener"
	}
	return result
}

func waiters() []waiter {
	holder := agent(sessionA)
	return []waiter{
		{"a claim", func(s *scene) string {
			return s.engine.Claim(s.Context(), holder, native.RoleClaimRequest{
				Role: "reviewer", Project: "ACME", ClientInstanceID: "p", Mode: native.RoleClaimModeSoft,
			}).Result
		}, "held", "unavailable"},
		{"a release", func(s *scene) string { return s.release(holder, native.RoleReleaseModeRelease).Result }, "done", "unavailable"},
		{"a send", func(s *scene) string {
			got, err := s.engine.Send(s.Context(), sender, roleservice.SendRequest{
				Role: "reviewer", Project: "ACME", ID: "m-2", Origin: "envoy.x", Mode: rolelease.ModeOrdinary,
				Envelope: envelopeOf(s.T, func(*contracts.Envelope) {}),
			})
			return orListener(got.Result, err)
		}, "delivered", "listener"},
		{"a question for the holder", func(s *scene) string {
			got, err := s.engine.ReadHolder(s.Context(), holder, native.RoleLeaseReadRequest{Role: "reviewer", Project: "ACME"})
			return orListener(string(got.Result), err)
		}, "lease", "listener"},
		{"a page", func(s *scene) string { return s.page(holder, 0).Result }, "page", "unavailable"},
	}
}

func listOfHolders() waiter {
	return waiter{"the list of holders", func(s *scene) string {
		page := s.engine.Holders(s.Context(), dispatch, native.RoleHoldersRequest{})
		listed := []string{page.Result, page.Rest.Side}
		for _, h := range page.Holders {
			listed = append(listed, h.Project+"."+h.Role)
		}
		return strings.Join(listed, " ")
	}, "page service ACME.reviewer", "page listener"}
}

// The engine's time runs, and its calls wait in a stop. sessionA holds the role, and one message of it is unread.
func stopScene(t *testing.T, charge func(string) time.Duration, do func(context.Context, storetest.Call, func() error) error) *scene {
	s := newScene(t, t.Name())
	s.world = storetest.NewWorldOn(time.Now)
	s.engine = roleservice.New(storetest.Around(s.world.Stores(), do), roleservice.Options{
		Now: s.world.Now, Logger: slog.New(slog.DiscardHandler), Signals: roleservice.NewSignals(metrics.New()), Charge: charge,
		StopWait: roleservice.StopWait,
	})
	s.numbered(roleservice.SideService, 0, served)
	s.holds(agent(sessionA))
	s.send(sender, "m-1", nil)
	return s
}

func asItIs(_ context.Context, _ storetest.Call, do func() error) error { return do() }

func TestACallWaitsUntilItsGroupHasASideAgain(t *testing.T) {
	const stop = 1300 * time.Millisecond
	for _, call := range append(waiters(), listOfHolders()) {
		for side, want := range map[roleservice.Side]string{roleservice.SideService: call.service, roleservice.SideListener: call.listener} {
			for known, age := range map[string]time.Duration{"the service has read of the stop": 10 * time.Second, "only the cutoff shows the stop": 0} {
				t.Run(call.name+", "+known+", then "+want, func(t *testing.T) {
					synctest.Test(t, func(t *testing.T) {
						s := stopScene(t, nil, asItIs)
						s.leaves()
						time.Sleep(age)
						time.AfterFunc(stop, func() { s.numbered(side, 0, served+2) })
						began := time.Now()
						got := call.do(s)
						if took := time.Since(began); got != want || took < stop || took > stop+200*time.Millisecond {
							t.Errorf("%s = %s after %v, want %s right after %v", call.name, got, took, want, stop)
						}
					})
				})
			}
		}
	}
}

func TestACallIsUnavailableOnceItsCallerWaitsNoLonger(t *testing.T) {
	for what, row := range map[string]struct {
		leaves func(s *scene)
		after  time.Duration
	}{
		"a stop that does not end":   {(*scene).leaves, roleservice.StopWait},
		"a group that has no record": {func(s *scene) { s.world.Serve(roleservice.Groups{}) }, 0},
	} {
		for _, call := range waiters() {
			t.Run(what+", "+call.name, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					s := stopScene(t, nil, asItIs)
					row.leaves(s)
					time.Sleep(10 * time.Second)
					began := time.Now()
					if got, took := call.do(s), time.Since(began); got != "unavailable" || took != row.after {
						t.Errorf("%s = %s after %v, want unavailable after %v", call.name, got, took, row.after)
					}
				})
			})
		}
	}
}

func TestTheListOfHoldersWaitsForEitherGroup(t *testing.T) {
	const stop = 1300 * time.Millisecond
	serves := roleservice.Group{Side: roleservice.SideService, Number: served}
	moves := roleservice.Group{Side: roleservice.SideMoving, From: roleservice.SideService, Number: served + 1}
	for name, groups := range map[string]roleservice.Groups{"small": {Small: moves, Rest: serves}, "rest": {Small: serves, Rest: moves}} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s := stopScene(t, nil, asItIs)
				s.world.Serve(groups)
				time.Sleep(10 * time.Second)
				time.AfterFunc(stop, func() { s.numbered(roleservice.SideService, 0, served+2) })
				began := time.Now()
				page := s.engine.Holders(t.Context(), dispatch, native.RoleHoldersRequest{})
				if took := time.Since(began); took < stop || page.Small.Side != native.RoleGroupSideService || page.Rest.Side != native.RoleGroupSideService {
					t.Errorf("the list after %v = %+v, want one from after the stop, which lasts %v", took, page, stop)
				}
			})
		})
	}
}

func TestTheListOfHoldersNamesTheLeavingSideWhereAStopOutlastsTheWait(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := stopScene(t, nil, asItIs)
		s.leaves()
		time.Sleep(10 * time.Second)
		began := time.Now()
		if got, took := listOfHolders().do(s), time.Since(began); got != "page moving ACME.reviewer" || took != roleservice.StopWait {
			t.Errorf("the list = %s after %v, want the holder on the side that the group leaves after %v", got, took, roleservice.StopWait)
		}
	})
}

func TestCallsThatWaitShareTheReadsOfTheNote(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var reads atomic.Int64
		s := stopScene(t, nil, func(_ context.Context, call storetest.Call, do func() error) error {
			if call.Name == "Groups.Read" {
				reads.Add(1)
			}
			return do()
		})
		s.leaves()
		time.Sleep(10 * time.Second)
		reads.Store(0)
		time.AfterFunc(time.Second, func() { s.numbered(roleservice.SideService, 0, served+2) })
		var calls sync.WaitGroup
		for range 50 {
			calls.Go(func() {
				got, err := s.engine.ReadHolder(t.Context(), agent(sessionA), native.RoleLeaseReadRequest{Role: "reviewer", Project: "ACME"})
				if got.Result != native.LeaseResultLease || err != nil {
					t.Errorf("a question after the stop = %+v, %v", got, err)
				}
			})
		}
		calls.Wait()
		if n := reads.Load(); n < 5 || n > 8 {
			t.Errorf("50 calls read the note %d times in one second, want one read for each fifth of it", n)
		}
	})
}

// The stop begins while the message is on its way to the store, which refuses it. The sender pays once.
func TestASendThatAStopInterruptsIsStoredOnceAndChargedOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var s *scene
		charged, puts := 0, 0
		s = stopScene(t, func(string) time.Duration { charged++; return 0 }, func(_ context.Context, call storetest.Call, do func() error) error {
			if call.Name == "Mail.Put" {
				if puts++; puts == 2 {
					s.leaves()
					time.AfterFunc(time.Second, func() { s.numbered(roleservice.SideService, 0, served+2) })
				}
			}
			return do()
		})
		charged = 0
		if got := s.send(sender, "m-2", nil).Result; got != rolelease.SendDelivered {
			t.Errorf("the send = %s, want delivered", got)
		}
		if left := waiting(t, s); left != 2 || puts != 3 || charged != 1 {
			t.Errorf("%d messages wait after %d puts, and the sender paid for %d sends; want 2, 3 and 1", left, puts, charged)
		}
	})
}

func (s *scene) runs() (end func()) {
	ctx, stop := context.WithCancel(s.Context())
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		s.engine.Run(ctx)
	}()
	return func() { stop(); <-ended }
}

func TestAStopWhoseMoverDiedEndsAfterASecond(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := stopScene(t, nil, asItIs)
		defer s.runs()()
		moves := roleservice.Group{Side: roleservice.SideService, Number: served, StartedAt: s.world.Now()}
		s.world.Serve(roleservice.Groups{Small: moves, Rest: moves})
		time.Sleep(10 * time.Second)
		s.leaves()
		began := time.Now()
		claim := waiters()[0]
		if got, took := claim.do(s), time.Since(began); got != claim.service || took < time.Second || took > 1600*time.Millisecond {
			t.Errorf("a claim in the stop = %s after %v, want %s once the stop is given up after a second", got, took, claim.service)
		}
	})
}

// The mover stops the group again under a higher number each time, so no stop is a second old.
func TestEachStopHasItsOwnSecond(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := stopScene(t, nil, asItIs)
		defer s.runs()()
		for number := uint64(served + 1); number < served+8; number++ {
			s.numbered(roleservice.SideMoving, roleservice.SideService, number)
			time.Sleep(900 * time.Millisecond)
			groups, err := s.world.Stores().Groups.Read(t.Context())
			if err != nil || groups.Rest.Side != roleservice.SideMoving || groups.Rest.Number != number {
				t.Fatalf("the stop %d is %+v after 900 ms (%v)", number, groups.Rest, err)
			}
		}
	})
}

func TestTheNotesAreReadWithoutACallAndFasterInAMove(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var reads atomic.Int64
		s := stopScene(t, nil, func(_ context.Context, call storetest.Call, do func() error) error {
			if call.Name == "Groups.Read" {
				reads.Add(1)
			}
			return do()
		})
		defer s.runs()()
		time.Sleep(time.Second)
		reads.Store(0)
		time.Sleep(50 * time.Second)
		if n := reads.Load(); n != 10 {
			t.Errorf("without a move the notes were read %d times in 50 seconds, want 10", n)
		}
		moves := roleservice.Group{Side: roleservice.SideListener, Number: served + 1, StartedAt: s.world.Now()}
		s.world.Serve(roleservice.Groups{Small: moves, Rest: roleservice.Group{Side: roleservice.SideService, Number: served}})
		time.Sleep(5*time.Second + 100*time.Millisecond)
		reads.Store(0)
		time.Sleep(2 * time.Second)
		if n := reads.Load(); n != 10 {
			t.Errorf("in a move the notes were read %d times in two seconds, want 10", n)
		}
	})
}

// The note that the engine has read can be older than the one by which the listener passed the call on.
func TestACallThatAListenerPassedOnGoesByTheNoteAtTheLeader(t *testing.T) {
	const old = served + 1
	for what, row := range map[string]struct {
		read, now roleservice.Side
		changed   bool
	}{
		"the service serves, and the engine has not read it":   {roleservice.SideListener, roleservice.SideService, false},
		"a listener serves, and the engine has not read it":    {roleservice.SideService, roleservice.SideListener, true},
		"a listener serves, and the engine has read it":        {roleservice.SideListener, roleservice.SideListener, true},
		"a listener serves, and the engine has read of a stop": {roleservice.SideMoving, roleservice.SideListener, true},
	} {
		for _, call := range waiters()[:4] {
			t.Run(what+", "+call.name, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					s := stopScene(t, nil, asItIs)
					from := roleservice.SideMissing
					if row.read == roleservice.SideMoving {
						from = roleservice.SideService
					}
					s.numbered(row.read, from, old)
					time.Sleep(10 * time.Second)
					_, _ = s.engine.ReadHolder(t.Context(), daemon, native.RoleLeaseReadRequest{Role: "tester", Project: "ACME"})
					if row.now != roleservice.SideService {
						s.world.CutOff(contracts.CutoffRest, old)
					}
					s.numbered(row.now, 0, old+1)
					ctx, changed := roleservice.PassedOn(t.Context())
					got := call.do(s.with(ctx))
					want := call.service
					if row.changed {
						want = call.listener
					}
					if number, yes := changed(); got != want || yes != row.changed || yes && number != old+1 {
						t.Errorf("%s = %s, and the side has changed: %t, by the number %d; want %s and %t", call.name, got, yes, number, want, row.changed)
					}
				})
			})
		}
	}
}
