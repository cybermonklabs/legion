package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/safedeletehooks"
)

// The hooks of the safe delete's tests: mounted by routes() only when Deps.TestHooksEnabled is
// set. Each acts on the process its call reaches, as the document test hooks do, and none goes
// through the fan-out to every process (runTestHookEverywhere): the cross-build rows run a
// process of an earlier build beside this one, which does not know these hooks, and a fanned-out
// call would fail on it. A test of several processes calls each process's own address.

// safeDeleteSwitchesInput is the body of PUT /api/v1/artifacts/_test/safe-delete: every switch of
// the safe delete (safedeletehooks.Settings), named for the route in the API's documents.
type safeDeleteSwitchesInput safedeletehooks.Settings

// setSafeDeleteSwitches answers PUT /api/v1/artifacts/_test/safe-delete: it sets every switch of
// this process (Deps.SafeDeleteHooks, which the document service holds too) to the body's, so a
// switch the body leaves out turns its check back on, and answers 204. A negative store_delay_ms
// parked_append_pause that is neither empty nor a uuid, the shape of a document's id, is 400
// INVALID_BODY and sets no switch (a uuid no document has holds nothing back); a server built with
// no switches is 404 TEST_HOOKS_OFF.
func (s *server) setSafeDeleteSwitches(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	if s.deps.SafeDeleteHooks == nil {
		writeError(w, r, apicode.TestHooksOff, "this server holds no switches of the safe delete")
		return
	}
	var input safeDeleteSwitchesInput
	if err := decodeJSONTestHook(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	for _, span := range []struct {
		member string
		value  int64
	}{
		{"store_delay_ms", input.StoreDelayMS},
		{"observer_delay_ms", input.ObserverDelayMS},
	} {
		if span.value < 0 {
			writeError(w, r, apicode.InvalidBody, span.member+" must be 0 or more")
			return
		}
	}
	for _, document := range []struct {
		member string
		id     *string
	}{
		{"hold_off_artifact", &input.HoldOffArtifact},
		{"fail_next_append", &input.FailNextAppend},
		{"settlement_commit_pause", &input.SettlementCommitPause},
		{"parked_append_pause", &input.ParkedAppendPause},
	} {
		if *document.id == "" {
			continue
		}
		parsed, err := uuid.Parse(*document.id)
		if err != nil {
			writeError(w, r, apicode.InvalidBody, document.member+" must be a uuid, a document's id, or empty for none")
			return
		}
		// The switches compare the id as the document service spells it, so another spelling
		// uuid.Parse reads would name no document.
		*document.id = parsed.String()
	}
	s.deps.SafeDeleteHooks.Set(safedeletehooks.Settings(input))
	w.WriteHeader(http.StatusNoContent)
}

// deleteMarkInput is the body of POST /api/v1/artifacts/{id}/_test/delete-mark.
type deleteMarkInput struct {
	Action string `json:"action" required:"true" enum:"mark,clear"`
}

// deleteMarkHookStatement marks the document $1 deleted by the actor $2 and adds one to its count
// of deletes, inserting its row of artifact_deletions for a document never deleted before, as the
// delete of a written document marks it.
const deleteMarkHookStatement = `
	insert into artifact_deletions as d (artifact_id, deleted_at, deleted_by, delete_count)
	values ($1, now(), $2::jsonb, 1)
	on conflict (artifact_id) do update
		set deleted_at = excluded.deleted_at, deleted_by = excluded.deleted_by, delete_count = d.delete_count + 1`

// clearMarkHookStatement clears the delete mark of the document $1 and keeps its row and its count
// of deletes, as the restore clears it.
const clearMarkHookStatement = `update artifact_deletions set deleted_at = null, deleted_by = null where artifact_id = $1`

// writeDeleteMarkHook answers POST /api/v1/artifacts/{id}/_test/delete-mark. {"action": "mark"}
// marks the document deleted by the caller and adds one to its count of deletes, and {"action":
// "clear"} clears the mark and keeps the count, each in SQL as the delete and the restore of a
// written document write them; it answers 204. This build serves no such delete (removeArtifact
// writes no mark), so its tests of what a delete does to a document's sockets, lists and writes
// mark the document here.
//
// It takes the delete's locks in the delete's order: the owner's lock (openArtifactWrite), then
// the document's room (docs.LockDocumentRoom), so the mark commits between two of the room's
// writes. A mark announces the removal to every process before it commits
// (docs.AnnounceDocumentRemoved), and this process closes its own room of the document once it
// has committed (docs.Service.CloseDeletedRoom), as the delete does. A mark of a marked document,
// and a clear of a live one, write nothing. An id that names no artifact is 404
// ARTIFACT_NOT_FOUND, an artifact that is no document of an issue or a project 400
// ARTIFACT_KIND_MISMATCH, and an action that is neither 400 INVALID_BODY, in that order.
func (s *server) writeDeleteMarkHook(w http.ResponseWriter, r *http.Request) {
	actor, _, err := s.optionalActor(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return
	}
	var input deleteMarkInput
	if err := decodeJSONTestHook(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	ctx := r.Context()
	tx, artifact, _, _, ok := s.openArtifactWrite(w, r, true)
	if !ok {
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if artifact.Kind != "doc" || (artifact.IssueKey == nil && artifact.Project == "") {
		writeError(w, r, apicode.ArtifactKindMismatch, fmt.Sprintf(
			"artifact %s (%s) is no document of an issue or a project; only such a document is marked deleted", artifact.Slug, artifact.Name))
		return
	}
	if input.Action != "mark" && input.Action != "clear" {
		writeError(w, r, apicode.InvalidBody, `action must be "mark" or "clear"`)
		return
	}
	mark := input.Action == "mark"
	if mark == (artifact.DeletedAt != nil) {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if err := docs.LockDocumentRoom(ctx, tx, artifact.ID); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if mark {
		deletedBy, err := encodeJSON(actor)
		if err == nil {
			_, err = tx.Exec(ctx, deleteMarkHookStatement, artifact.ID, deletedBy)
		}
		if err == nil {
			err = docs.AnnounceDocumentRemoved(ctx, tx, artifact.ID)
		}
		if err != nil {
			s.writeHandlerError(w, r, fmt.Errorf("mark the document %s deleted: %w", artifact.ID, err))
			return
		}
	} else if _, err := tx.Exec(ctx, clearMarkHookStatement, artifact.ID); err != nil {
		s.writeHandlerError(w, r, fmt.Errorf("clear the delete mark of the document %s: %w", artifact.ID, err))
		return
	}
	if err := tx.Commit(ctx); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if mark {
		if err := s.deps.Docs.CloseDeletedRoom(context.WithoutCancel(ctx), artifact.ID); err != nil {
			slog.Error("dispatch: close the editor room of a document the delete-mark hook marked", "artifact", artifact.ID, "error", err)
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

// socketPauseState is the body the GET and the DELETE of
// /api/v1/artifacts/{id}/_test/socket-pauses/{point} answer.
type socketPauseState struct {
	Parked bool `json:"parked"`
}

func socketPauseBody(parked bool) any { return socketPauseState{Parked: parked} }

// armSocketPause arms a pause of the next token step of a socket of the document on this process
// at {point} (before-token or after-token-read). 204 once armed; 409 PAUSE_ARMED when one already
// is.
func (s *server) armSocketPause(w http.ResponseWriter, r *http.Request) {
	armPauseHook(s, w, r, documentTestHooks.ArmSocketPause)
}

// awaitSocketParked waits up to ?wait (pauseWait) for a token step to park at the armed pause and
// answers {"parked": true}, or {"parked": false} when none did in that time.
func (s *server) awaitSocketParked(w http.ResponseWriter, r *http.Request) {
	awaitPauseHook(s, w, r, documentTestHooks.AwaitSocketParked, socketPauseBody)
}

// releaseSocketPause disarms the pause and lets the token step parked there go on, answering
// {"parked": bool}: whether a token step had parked.
func (s *server) releaseSocketPause(w http.ResponseWriter, r *http.Request) {
	releasePauseHook(s, w, r, documentTestHooks.ReleaseSocketPause, socketPauseBody)
}

// testEventInput is the body of POST /api/v1/issues/{key}/_test/events.
type testEventInput struct {
	Type    string          `json:"type" required:"true"`
	Payload json.RawMessage `json:"payload"`
}

// The two event types this hook appends, both in contracts.DispatchEventTypes. The hook takes no
// other type, so every event it writes has a type the eventtypes rule follows to a constant here;
// a test that needs an event of a type no build knows writes it from the test process, not this
// route (packages/dispatch/e2e/safe-delete.ts seedUnknownIssueEvent).
const (
	testEventArtifactRemoved  = "artifact.removed"
	testEventArtifactRestored = "artifact.restored"
)

// appendTestEvent answers POST /api/v1/issues/{key}/_test/events: it appends to the issue an
// event of the body's type, one of artifact.removed and artifact.restored, with the body's payload
// ({} where it gives none), as the caller, through the broker every write appends through,
// publishes it once committed and answers it 201. A test feeds a page the removal and restore
// events of a build it does not run this way. An issue that does not exist is 404 ISSUE_NOT_FOUND,
// and a body whose type is neither 400 INVALID_BODY.
func (s *server) appendTestEvent(w http.ResponseWriter, r *http.Request) {
	actor, _, err := s.optionalActor(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return
	}
	var input testEventInput
	if err := decodeJSONTestHook(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	var eventType string
	switch input.Type {
	case testEventArtifactRemoved:
		eventType = testEventArtifactRemoved
	case testEventArtifactRestored:
		eventType = testEventArtifactRestored
	default:
		writeError(w, r, apicode.InvalidBody, `type must be "artifact.removed" or "artifact.restored"`)
		return
	}
	payload := input.Payload
	if len(payload) == 0 || string(payload) == "null" {
		payload = json.RawMessage(`{}`)
	}
	ctx := r.Context()
	key := r.PathValue("key")
	tx, err := s.begin(ctx)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, _, err := issueStatus(ctx, key, lockedOwnerRead(tx)); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			err = errorf(apicode.IssueNotFound, "no issue %s", key)
		}
		s.writeHandlerError(w, r, err)
		return
	}
	event, err := s.appendEvent(ctx, tx, issueOwner(key).event(eventType, actor, payload))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if err := tx.Commit(ctx); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.publish(ctx, event)
	WriteJSON(w, http.StatusCreated, event)
}
