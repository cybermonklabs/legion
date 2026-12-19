package api

import (
	"context"
	"net/http"
	"strings"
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
// under Deps.TestHooksEnabled.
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
	s.slowWritesArming.Lock()
	held, armed := s.slowWrites.Load(route)
	if input.DelayMS == 0 {
		if armed {
			s.slowWrites.Delete(route)
			close(held.(*slowWriteArm).released)
		}
	} else {
		released := make(chan struct{})
		if armed {
			released = held.(*slowWriteArm).released
		}
		s.slowWrites.Store(route, &slowWriteArm{delay: time.Duration(input.DelayMS) * time.Millisecond, released: released})
	}
	s.slowWritesArming.Unlock()
	WriteJSON(w, http.StatusOK, testHookOK{OK: true})
}

// slowedByTestHook is handler behind the slow-write hook's delay for the request's method and path,
// when armSlowWrite armed one. The delay waits on the handler's own context: the one keyedWrites
// detaches from the client, so a client that gives up does not end it. A disarm ends the delay
// early and the handler runs. A context that ends during the delay ends the run with the handler
// never called, answered 503 as an interrupted run is, so the key is released and nothing is
// written.
func (s *server) slowedByTestHook(handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		route := r.Method + " " + r.URL.Path
		if held, armed := s.slowWrites.Load(route); armed {
			if !s.waitSlowWrite(r.Context(), held.(*slowWriteArm)) {
				writeError(w, r, apicode.SlowWriteCutOff,
					"the slow-write test hook's wait was cut off before the handler ran")
				return
			}
		}
		handler(w, r)
	}
}

// waitSlowWrite waits arm's delay out on ctx - the handler's own context - or until the route is
// disarmed, answering whether the run goes on to its handler. False is a context that ended inside
// the delay, whose run never reaches its handler.
func (s *server) waitSlowWrite(ctx context.Context, arm *slowWriteArm) bool {
	timer := s.clock().NewTimer(arm.delay)
	defer timer.Stop()
	select {
	case <-timer.C():
		return true
	case <-arm.released:
		return true
	case <-ctx.Done():
		return false
	}
}
