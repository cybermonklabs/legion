//go:build testhooks

package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

type writePauseState struct {
	Parked bool `json:"parked"`
}

func writePauseBody(parked bool) any { return writePauseState{Parked: parked} }

func (s *server) armWritePause(w http.ResponseWriter, r *http.Request) {
	armPauseHook(s, w, r, core.DocumentTestHooks.ArmWritePause)
}

func (s *server) awaitWriteParked(w http.ResponseWriter, r *http.Request) {
	awaitPauseHook(s, w, r, core.DocumentTestHooks.AwaitWriteParked, writePauseBody)
}

func (s *server) releaseWritePause(w http.ResponseWriter, r *http.Request) {
	releasePauseHook(s, w, r, core.DocumentTestHooks.ReleaseWritePause, writePauseBody)
}
