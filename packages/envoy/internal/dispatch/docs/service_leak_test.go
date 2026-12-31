package docs

import (
	"flag"
	"fmt"
	"io"
	"os"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"weak"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/testwait"
)

const leakWaitBudget = 30 * time.Second

const leakWaitStep = 250 * time.Millisecond

var binaryStarted = time.Now()

type builtService struct {
	service weak.Pointer[Service]
	test    string
}

var (
	builtServicesMu sync.Mutex
	builtServices   []builtService
)

func init() { newServiceHook = recordBuiltService }

func recordBuiltService(service *Service) {
	entry := builtService{service: weak.Make(service), test: buildingTest()}
	builtServicesMu.Lock()
	defer builtServicesMu.Unlock()
	builtServices = append(builtServices, entry)
}

func buildingTest() string {
	var pcs [64]uintptr
	frames := runtime.CallersFrames(pcs[:runtime.Callers(2, pcs[:])])
	for {
		frame, more := frames.Next()
		if name := frame.Function; strings.Contains(name, "docs.Test") {
			if cut := strings.LastIndex(name, "/"); cut >= 0 {
				name = name[cut+1:]
			}
			return name
		}
		if !more {
			return "an unnamed caller"
		}
	}
}

type liveService struct {
	test     string
	shutDown bool
}

func liveServices(built []builtService) (live []liveService) {
	for _, entry := range built {
		if service := entry.service.Value(); service != nil {
			live = append(live, liveService{test: entry.test, shutDown: service.stopping.Load()})
		}
	}
	return live
}

const flushedTimers = 1000

func flushStoppedTimers() {
	procs := runtime.GOMAXPROCS(1)
	defer runtime.GOMAXPROCS(procs)
	var timers [flushedTimers]*time.Timer
	for i := range timers {
		timers[i] = time.AfterFunc(time.Hour, func() {})
	}
	for _, timer := range timers {
		timer.Stop()
	}
	runtime.Gosched()
}

func testTimeout() (time.Duration, bool) {
	timeout := flag.Lookup("test.timeout")
	if timeout == nil {
		return 0, false
	}
	limit, ok := timeout.Value.(flag.Getter).Get().(time.Duration)
	return limit, ok && limit > 0
}

func leakCheckDeadline(start time.Time) (time.Time, bool) {
	limit, ok := testTimeout()
	if !ok {
		return time.Time{}, false
	}
	deadline := binaryStarted.Add(limit - testwait.Margin())
	if budgetEnds := start.Add(leakWaitBudget); deadline.Before(budgetEnds) {
		deadline = budgetEnds
	}
	return deadline, true
}

func reportLeakedServices() bool {
	start := time.Now()
	deadline, bounded := leakCheckDeadline(start)
	builtServicesMu.Lock()
	built := slices.Clone(builtServices)
	builtServicesMu.Unlock()
	return leakCheck{built: built, budget: leakWaitBudget, deadline: deadline, bounded: bounded, out: os.Stderr}.fails(start)
}

type leakCheck struct {
	built    []builtService
	budget   time.Duration
	deadline time.Time
	bounded  bool
	out      io.Writer
}

func (c leakCheck) fails(start time.Time) bool {
	var live []liveService
	told := false
	var expired <-chan time.Time
	if c.bounded {
		expired = time.After(time.Until(c.deadline))
	}
	for {
		flushStoppedTimers()
		runtime.GC()
		runtime.GC()
		live = liveServices(c.built)
		if len(live) == 0 {
			break
		}
		if neverShutDown(live) && time.Since(start) >= c.budget {
			break
		}
		if !told && time.Since(start) >= c.budget {
			told = true
			c.tellWaiting(live)
		}
		if c.bounded && !time.Now().Before(c.deadline) {
			break
		}
		select {
		case <-time.After(leakWaitStep):
		case <-expired:
		}
	}
	fmt.Fprintf(c.out, "docs: %d services built, %d still alive after %s\n",
		len(c.built), len(live), time.Since(start).Round(time.Millisecond))
	for _, service := range live {
		if service.shutDown {
			fmt.Fprintf(c.out, "docs: a service built by %s was shut down and is still reachable\n", service.test)
		} else {
			fmt.Fprintf(c.out, "docs: a service built by %s is still alive and was never shut down\n", service.test)
		}
	}
	if len(live) == 0 {
		return false
	}
	fmt.Fprintln(c.out, "docs: a service still alive fails this run")
	return true
}

func neverShutDown(live []liveService) bool {
	for _, service := range live {
		if !service.shutDown {
			return true
		}
	}
	return false
}

func (c leakCheck) tellWaiting(live []liveService) {
	until := "with no end, since the binary has no -test.timeout"
	if c.bounded {
		until = "until " + c.deadline.Format(time.RFC3339)
	}
	for _, service := range live {
		fmt.Fprintf(c.out, "docs: the service built by %s was shut down and is still reachable after %s; waiting for it to be collected %s\n",
			service.test, c.budget, until)
	}
}

// The check flushes the stopped timers before each look (flushStoppedTimers): one P takes over the
// timers of the others, which drops the stopped ones, and then clears its own, because the check has
// just stopped more timers than a quarter of its heap. The check therefore does not show a stopped
// timer that keeps a service in memory for hours.
//
//nolint:paralleltest // the check sets the whole process's GOMAXPROCS, and a case puts its timers on one processor.
func TestTheLeakCheckFailsForAServiceThatMoreThanAStoppedTimerHolds(t *testing.T) {
	for _, arm := range []struct {
		name            string
		shutDown, fails bool
		hold            func(service *Service) (release func())
	}{
		{"nothing holds it", true, false, func(*Service) func() { return func() {} }},
		{"only a stopped timer holds it", true, false, stoppedTimerHolds},
		{"a running timer holds it", true, true, func(service *Service) func() {
			timer := time.AfterFunc(time.Hour, func() { runtime.KeepAlive(service) })
			return func() { timer.Stop() }
		}},
		{"a goroutine holds it", true, true, func(service *Service) func() {
			ended := make(chan struct{})
			go func() { <-ended; runtime.KeepAlive(service) }()
			return func() { close(ended) }
		}},
		{"it was never shut down", false, true, func(service *Service) func() {
			return func() { runtime.KeepAlive(service) }
		}},
	} {
		t.Run(arm.name, func(t *testing.T) {
			entry, release := heldService(t, arm.shutDown, arm.hold)
			defer release()
			start := time.Now()
			check := leakCheck{built: []builtService{entry}, deadline: start, bounded: true, out: t.Output()}
			if !arm.fails {
				check.deadline = start.Add(10 * time.Second)
			}
			if fails := check.fails(start); fails != arm.fails {
				t.Fatalf("the check fails: %t, want %t", fails, arm.fails)
			}
		})
	}
}

const holdTries = 20

func heldService(t *testing.T, shutDown bool, hold func(*Service) func()) (builtService, func()) {
	t.Helper()
	for range holdTries {
		if entry, release := holdNewService(t.Name(), shutDown, hold); release != nil {
			return entry, release
		}
	}
	t.Fatalf("nothing held any of %d services, so the test cannot show what the check says of a held one", holdTries)
	return builtService{}, nil
}

//go:noinline
func holdNewService(test string, shutDown bool, hold func(*Service) func()) (builtService, func()) {
	service := &Service{}
	service.stopping.Store(shutDown)
	return builtService{service: weak.Make(service), test: test}, hold(service)
}

func stoppedTimerHolds(service *Service) func() {
	held := weak.Make(service)
	procs := runtime.GOMAXPROCS(1)
	defer runtime.GOMAXPROCS(procs)
	running := make([]*time.Timer, 100)
	for i := range running {
		running[i] = time.AfterFunc(time.Hour, func() {})
	}
	stopped := time.AfterFunc(90*time.Minute, func() { runtime.KeepAlive(service) })
	for range running {
		running = append(running, time.AfterFunc(2*time.Hour, func() {}))
	}
	stopped.Stop()
	release := func() {
		for _, timer := range running {
			timer.Stop()
		}
	}
	runtime.GC()
	runtime.GC()
	if held.Value() == nil {
		release()
		return nil
	}
	return release
}

func TestAScheduledSettlementHoldsNeitherItsServiceNorItsRoom(t *testing.T) {
	t.Parallel()
	service, room := settlementAnHourAhead(t)
	runtime.GC()
	runtime.GC()
	if service.Value() != nil {
		t.Error("the timer of a settlement an hour ahead holds its service")
	}
	if room.Value() != nil {
		t.Error("the timer of a settlement an hour ahead holds its room's state")
	}
}

//go:noinline
func settlementAnHourAhead(t *testing.T) (weak.Pointer[Service], weak.Pointer[roomState]) {
	service := &Service{clock: clock.Real(), timers: map[uint64]clock.Timer{}}
	room := &roomState{}
	service.scheduleSettleAfterLocked(t.Name(), room, time.Hour)
	if room.settle == nil {
		t.Fatal("no settlement was scheduled")
	}
	return weak.Make(service), weak.Make(room)
}
