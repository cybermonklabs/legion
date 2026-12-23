//go:build testhooks

package api

import (
	"context"
	"net/http"
	"strings"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// slowWriteInput is the body of POST /api/v1/writes/_test/slow and of POST
// /api/v2/_test/writes/slow.
type slowWriteInput struct {
	Method  string `json:"method" required:"true"`
	Path    string `json:"path" required:"true"`
	DelayMS int64  `json:"delay_ms"`
}

// slowWriteRecord records how many runs the hook delayed on one route and how long they waited.
// Disarming the route releases waiting runs but leaves this record available for inspection.
//
// The count is of runs that entered the hook's delay branch, not of the time they waited there: a
// hook that stored a zero delay instead of deleting the disarmed route would still enter the
// branch, and a zero timer fires at once, so a record of time waited would read zero and let that
// pass. A record of entries reads one and does not. The test
// TestTheSlowWriteHookDelaysEveryKeyedRunOfItsPath compares the time waited with the armed delay
// on the server's clock.
type slowWriteRecord struct {
	runs   atomic.Int64 // runs that entered the hook's delay branch
	waited atomic.Int64 // what they waited there altogether, in nanoseconds
}

// slowWriteArm is what the slow-write hook holds for one armed route: the delay each keyed run of
// it waits, and the channel the route's disarm closes, which ends every wait still running there.
// A re-arm keeps the channel, so a disarm releases the runs held under every arm since the route
// was last disarmed.
type slowWriteArm struct {
	delay    time.Duration
	released chan struct{}
}

// armSlowWrite is POST /api/v1/writes/_test/slow and POST /api/v2/_test/writes/slow, {method,
// path, delay_ms}: from now on every keyed run of that method and exact request path, once its key
// is claimed, waits delay_ms on its handler's context before the handler runs (slowedByTestHook),
// so a browser test can drive a write Dispatch takes longer to finish than the page waits for an
// answer, without holding the request in the browser. It replaces the delay an earlier call armed
// for that method and path; delay_ms 0 disarms it, and every run still waiting on it then goes on
// to its handler at once, so a test can hold a run for as long as it takes something to happen and
// end the hold when it has, rather than guess a delay that outlasts it. Test-only: mounted only
// under Deps.TestHooks.Enabled.
func (s *server) armSlowWrite(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	var input slowWriteInput
	if err := decodeJSONTestHook(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	// A POST or a PATCH, the methods every version keys (keyedMethod): a path names its version,
	// and the hook takes the methods that are keyed whichever version it names.
	if (input.Method != http.MethodPost && input.Method != http.MethodPatch) || !strings.HasPrefix(input.Path, "/") ||
		input.DelayMS < 0 || input.DelayMS > contracts.IdempotencyRunLimit.Milliseconds() {
		writeError(w, r, apicode.InvalidBody,
			"want {method: POST or PATCH, path: a request path, delay_ms: 0 to disarm, at most the keyed handler's limit}")
		return
	}
	route := input.Method + " " + input.Path
	s.hooks.slowWritesArming.Lock()
	held, armed := s.hooks.slowWrites.Load(route)
	if input.DelayMS == 0 {
		// The delay goes and its waits end. The route's slowWriteRecord outlives the disarm, so what
		// the hook did while the route was armed is still there to be read.
		if armed {
			s.hooks.slowWrites.Delete(route)
			close(held.(*slowWriteArm).released)
		}
	} else {
		released := make(chan struct{})
		if armed {
			released = held.(*slowWriteArm).released
		}
		s.hooks.slowWrites.Store(route, &slowWriteArm{delay: time.Duration(input.DelayMS) * time.Millisecond, released: released})
	}
	s.hooks.slowWritesArming.Unlock()
	WriteJSON(w, http.StatusOK, testHookOK{OK: true})
}

// slowed is handler as keyedWrites runs it: behind the slow-write hook's delay
// (slowedByTestHook) on a server with the test hooks on, and handler itself on one without. The
// production build's twin answers handler.
func (s *server) slowed(handler http.HandlerFunc) http.HandlerFunc {
	if !s.deps.TestHooks.Enabled {
		return handler
	}
	return s.slowedByTestHook(handler)
}

// slowedByTestHook is handler behind the slow-write hook's delay for the request's method and path,
// when armSlowWrite armed one. The delay waits on the handler's own context: the one keyedWrites
// detaches from the client, so a client that gives up does not end it. A disarm ends the delay
// early and the handler runs. A context that ends during the delay ends the run with the handler
// never called, answered 503 as an interrupted run is, so the key is released and nothing is
// written. Either way the run is recorded against its route (waitSlowWrite), which is how a test
// tells a delay that ran from one that never did.
func (s *server) slowedByTestHook(handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		route := r.Method + " " + r.URL.Path
		if held, armed := s.hooks.slowWrites.Load(route); armed {
			if !s.waitSlowWrite(r.Context(), route, held.(*slowWriteArm)) {
				writeError(w, r, apicode.SlowWriteCutOff,
					"the slow-write test hook's wait was cut off before the handler ran")
				return
			}
		}
		handler(w, r)
	}
}

// waitSlowWrite waits arm's delay out on ctx - the handler's own context - or until the route is
// disarmed, and counts this run against route, answering whether the run goes on to its handler.
// False is a context that ended inside the delay, whose run never reaches its handler. The run is
// counted either way, and the time it spent waiting is added either way too: a run cut off inside
// the delay entered the branch just as one that waited it out did, and a test that drove the hook
// into that branch should see it.
func (s *server) waitSlowWrite(ctx context.Context, route string, arm *slowWriteArm) bool {
	held, _ := s.hooks.slowWriteRuns.LoadOrStore(route, &slowWriteRecord{})
	record := held.(*slowWriteRecord)
	clock := s.clock()
	entered := clock.Now()
	timer := clock.NewTimer(arm.delay)
	defer timer.Stop()
	goesOn := true
	select {
	case <-timer.C():
	case <-arm.released:
	case <-ctx.Done():
		goesOn = false
	}
	record.runs.Add(1)
	record.waited.Add(int64(clock.Now().Sub(entered)))
	return goesOn
}

// slowWriteRunsOn answers what the hook did on route: how many runs entered its delay branch and
// what they waited there altogether. A route the hook never delayed answers no runs and no time,
// so a caller reads the same thing whether the route was never armed or was armed and the hook
// never reached.
func (s *server) slowWriteRunsOn(route string) (runs int64, waited time.Duration) {
	held, kept := s.hooks.slowWriteRuns.Load(route)
	if !kept {
		return 0, 0
	}
	record := held.(*slowWriteRecord)
	return record.runs.Load(), time.Duration(record.waited.Load())
}
