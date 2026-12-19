package api

import (
	"context"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
)

// writePauseState is the body the GET and the DELETE of
// /api/v1/artifacts/{id}/_test/write-pauses/{point} answer.
type writePauseState struct {
	Parked bool `json:"parked"`
}

func writePauseBody(parked bool) any { return writePauseState{Parked: parked} }

// armWritePause arms a pause of the next write of caller content to the document on this process
// at {point} (after-read). 204 once armed; 409 PAUSE_ARMED when one already is.
func (s *server) armWritePause(w http.ResponseWriter, r *http.Request) {
	armPauseHook(s, w, r, documentTestHooks.ArmWritePause)
}

// awaitWriteParked waits up to ?wait (pauseWait) for a write to park at the armed pause and answers
// {"parked": true}, or {"parked": false} when none did in that time.
func (s *server) awaitWriteParked(w http.ResponseWriter, r *http.Request) {
	awaitPauseHook(s, w, r, documentTestHooks.AwaitWriteParked, writePauseBody)
}

// releaseWritePause disarms the pause and lets the write parked there go on, answering
// {"parked": bool}: whether a write had parked.
func (s *server) releaseWritePause(w http.ResponseWriter, r *http.Request) {
	releasePauseHook(s, w, r, documentTestHooks.ReleaseWritePause, writePauseBody)
}

// pauseContentWrite parks a write of caller content to artifactID where a test armed a pause at
// docs.WritePauseAfterRead, until the test releases it or the request ends. A route declared
// WritesContent calls it once it has read its request and before its transaction takes a lock, so
// a delete and a restore can commit while it waits. Without the test hooks it returns at once.
func (s *server) pauseContentWrite(ctx context.Context, artifactID string) {
	if hooks, ok := s.deps.Docs.(documentTestHooks); ok {
		hooks.PauseWrite(ctx, artifactID, docs.WritePauseAfterRead)
	}
}
