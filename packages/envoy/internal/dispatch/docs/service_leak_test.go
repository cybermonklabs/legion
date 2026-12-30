package docs

import (
	"flag"
	"fmt"
	"os"
	"runtime"
	"strings"
	"sync"
	"time"
	"weak"

	"github.com/sjawhar/envoy/internal/dispatch/store"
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

func liveServices() (built int, live []liveService) {
	builtServicesMu.Lock()
	defer builtServicesMu.Unlock()
	for _, entry := range builtServices {
		if service := entry.service.Value(); service != nil {
			live = append(live, liveService{test: entry.test, shutDown: service.stopping.Load()})
		}
	}
	return len(builtServices), live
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
	var built int
	var live []liveService
	told := false
	for {
		runtime.GC()
		runtime.GC()
		built, live = liveServices()
		if len(live) == 0 {
			break
		}
		if neverShutDown(live) && time.Since(start) >= leakWaitBudget {
			break
		}
		if !told && time.Since(start) >= leakWaitBudget {
			told = true
			tellWaiting(live, deadline, bounded)
			measureHolder(live)
		}
		if bounded && !time.Now().Before(deadline) {
			break
		}
		time.Sleep(leakWaitStep)
	}
	fmt.Fprintf(os.Stderr, "docs: %d services built, %d still alive after %s\n",
		built, len(live), time.Since(start).Round(time.Millisecond))
	for _, service := range live {
		if service.shutDown {
			fmt.Fprintf(os.Stderr, "docs: a service built by %s was shut down and is still reachable\n", service.test)
		} else {
			fmt.Fprintf(os.Stderr, "docs: a service built by %s is still alive and was never shut down\n", service.test)
		}
	}
	if len(live) == 0 {
		return heldAtThirty
	}
	fmt.Fprintln(os.Stderr, "docs: a service still alive fails this run")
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

func tellWaiting(live []liveService, deadline time.Time, bounded bool) {
	until := "with no end, since the binary has no -test.timeout"
	if bounded {
		until = "until " + deadline.Format(time.RFC3339)
	}
	for _, service := range live {
		fmt.Fprintf(os.Stderr, "docs: the service built by %s was shut down and is still reachable after %s; waiting for it to be collected %s\n",
			service.test, leakWaitBudget, until)
	}
}

var heldAtThirty bool

func measureHolder(before []liveService) {
	heldAtThirty = true
	fmt.Fprintf(os.Stderr, "HOLDER at 30 s, before any flush: live %s, GOMAXPROCS %d, watch entries %s\n", namesOf(before), runtime.GOMAXPROCS(0), watchEntries())
	was := runtime.GOMAXPROCS(1)
	for range 10_000 {
		time.AfterFunc(time.Hour, func() {}).Stop()
	}
	runtime.GC()
	runtime.GC()
	_, after := liveServices()
	fmt.Fprintf(os.Stderr, "HOLDER after the stopped timers were flushed: live %s, watch entries %s\n", namesOf(after), watchEntries())
	runtime.GOMAXPROCS(was)
	if len(after) > 0 {
		dropWatchEntries()
		runtime.GC()
		runtime.GC()
		_, after = liveServices()
		fmt.Fprintf(os.Stderr, "HOLDER after the watch's entries were dropped: live %s, watch entries %s\n", namesOf(after), watchEntries())
	}
}

func namesOf(live []liveService) []string {
	names := make([]string, 0, len(live))
	for _, service := range live {
		names = append(names, service.test)
	}
	return names
}

func watchEntries() string { return fmt.Sprint(store.WatchEntriesForTest()) }

func dropWatchEntries() { store.DropWatchEntriesForTest() }
