package api

import (
	"context"
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
)

type writePauseState struct {
	Parked bool `json:"parked"`
}

func writePauseBody(parked bool) any { return writePauseState{Parked: parked} }

func (s *server) armWritePause(w http.ResponseWriter, r *http.Request) {
	armPauseHook(s, w, r, documentTestHooks.ArmWritePause)
}

func (s *server) awaitWriteParked(w http.ResponseWriter, r *http.Request) {
	awaitPauseHook(s, w, r, documentTestHooks.AwaitWriteParked, writePauseBody)
}

func (s *server) releaseWritePause(w http.ResponseWriter, r *http.Request) {
	releasePauseHook(s, w, r, documentTestHooks.ReleaseWritePause, writePauseBody)
}

func (s *server) pauseContentWrite(ctx context.Context, artifactID string) {
	if hooks, ok := s.deps.Docs.(documentTestHooks); ok {
		hooks.PauseWrite(ctx, artifactID, docs.WritePauseAfterRead)
	}
}
