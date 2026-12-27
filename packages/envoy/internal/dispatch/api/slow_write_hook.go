package api

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

type slowWriteInput struct {
	Method       string `json:"method" required:"true"`
	Path         string `json:"path" required:"true"`
	DelayMS      int64  `json:"delay_ms"`
	RefuseNotice bool   `json:"refuse_notice"`
}

type slowWriteArm struct {
	delay        time.Duration
	refuseNotice bool
	released     chan struct{}
}

func (s *server) armSlowWrite(w http.ResponseWriter, r *http.Request) {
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
	if input.RefuseNotice {
		key, ownPrefix := strings.CutPrefix(input.Path, "/api/v2/issues/")
		key, notice := strings.CutSuffix(key, "/notice-comments")
		if input.Method != http.MethodPost || !ownPrefix || !notice || key == "" || strings.Contains(key, "/") {
			writeError(w, r, apicode.InvalidBody, "refuse_notice takes only POST /api/v2/issues/<key>/notice-comments")
			return
		}
	}
	route := input.Method + " " + input.Path
	s.slowWritesArming.Lock()
	held, armed := s.slowWrites.Load(route)
	if input.DelayMS == 0 && !input.RefuseNotice {
		if armed {
			s.slowWrites.Delete(route)
			close(held.(*slowWriteArm).released)
		}
	} else {
		released := make(chan struct{})
		if armed {
			released = held.(*slowWriteArm).released
		}
		s.slowWrites.Store(route, &slowWriteArm{delay: time.Duration(input.DelayMS) * time.Millisecond, refuseNotice: input.RefuseNotice, released: released})
	}
	s.slowWritesArming.Unlock()
	WriteJSON(w, http.StatusOK, testHookOK{OK: true})
}

func (s *server) slowedByTestHook(handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		route := r.Method + " " + r.URL.Path
		if held, armed := s.slowWrites.Load(route); armed {
			arm := held.(*slowWriteArm)
			if !s.waitSlowWrite(r.Context(), arm) {
				writeError(w, r, apicode.SlowWriteCutOff,
					"the slow-write test hook's wait was cut off before the handler ran")
				return
			}
			if arm.refuseNotice {
				project, _, err := s.callerProject(r)
				if err != nil {
					s.writeHandlerError(w, r, err)
					return
				}
				s.writeHandlerError(w, r, outsideProjectScopeError(project))
				return
			}
		}
		handler(w, r)
	}
}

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
