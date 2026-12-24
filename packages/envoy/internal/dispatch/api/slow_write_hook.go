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

type slowWriteInput struct {
	Method  string `json:"method" required:"true"`
	Path    string `json:"path" required:"true"`
	DelayMS int64  `json:"delay_ms"`
}

type slowWriteRecord struct {
	runs   atomic.Int64
	waited atomic.Int64
}

type slowWriteArm struct {
	delay    time.Duration
	released chan struct{}
}

func (s *server) armSlowWrite(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	var input slowWriteInput
	if err := decodeJSONTestHook(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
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

func (s *server) slowed(handler http.HandlerFunc) http.HandlerFunc {
	if !s.deps.TestHooks.Enabled {
		return handler
	}
	return s.slowedByTestHook(handler)
}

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

func (s *server) slowWriteRunsOn(route string) (runs int64, waited time.Duration) {
	held, kept := s.hooks.slowWriteRuns.Load(route)
	if !kept {
		return 0, 0
	}
	record := held.(*slowWriteRecord)
	return record.runs.Load(), time.Duration(record.waited.Load())
}
