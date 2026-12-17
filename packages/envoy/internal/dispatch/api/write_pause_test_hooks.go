package api

import (
	"context"
	"errors"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
)

// writePauseState is the body the GET and the DELETE of
// /api/v1/artifacts/{id}/_test/write-pauses/{point} answer.
type writePauseState struct {
	Parked bool `json:"parked"`
}

// armWritePause arms a pause of the next write of caller content to the document on this process
// at {point} (after-read). 204 once armed; 409 PAUSE_ARMED when one already is.
func (s *server) armWritePause(w http.ResponseWriter, r *http.Request) {
	hooks, ok := s.requireDocumentTestHooks(w, r)
	if !ok {
		return
	}
	if err := hooks.ArmWritePause(r.PathValue("id"), docs.WritePausePoint(r.PathValue("point"))); err != nil {
		writeDocumentTestHookError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// awaitWriteParked waits up to ?wait (pauseWait) for a write to park at the armed pause and answers
// {"parked": true}, or {"parked": false} when none did in that time.
func (s *server) awaitWriteParked(w http.ResponseWriter, r *http.Request) {
	hooks, ok := s.requireDocumentTestHooks(w, r)
	if !ok {
		return
	}
	wait, ok := pauseWait(w, r)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), wait)
	defer cancel()
	err := hooks.AwaitWriteParked(ctx, r.PathValue("id"), docs.WritePausePoint(r.PathValue("point")))
	switch {
	case err == nil:
		WriteJSON(w, http.StatusOK, writePauseState{Parked: true})
	case errors.Is(err, context.DeadlineExceeded):
		WriteJSON(w, http.StatusOK, writePauseState{Parked: false})
	default:
		writeDocumentTestHookError(w, r, err)
	}
}

// releaseWritePause disarms the pause and lets the write parked there go on, answering
// {"parked": bool}: whether a write had parked.
func (s *server) releaseWritePause(w http.ResponseWriter, r *http.Request) {
	hooks, ok := s.requireDocumentTestHooks(w, r)
	if !ok {
		return
	}
	parked, err := hooks.ReleaseWritePause(r.PathValue("id"), docs.WritePausePoint(r.PathValue("point")))
	if err != nil {
		writeDocumentTestHookError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, writePauseState{Parked: parked})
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
