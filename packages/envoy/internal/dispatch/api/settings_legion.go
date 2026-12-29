package api

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/legion/statetoken"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func (s *server) getLegionSetting(w http.ResponseWriter, r *http.Request) {
	project, ok := s.legionProject(w, r)
	if !ok {
		return
	}
	settings, err := legion.GetSettings(r.Context(), s.deps.Store.Pool, project)
	if err != nil {
		if errors.Is(err, legion.ErrNoSettings) {
			WriteJSON(w, http.StatusOK, nil)
			return
		}
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, settings)
}

type putLegionSettingInput struct {
	StateURL string       `json:"state_url" required:"true"`
	Actor    *model.Actor `json:"actor"`
}

func (s *server) putLegionSetting(w http.ResponseWriter, r *http.Request) {
	var input putLegionSettingInput
	if err := decodeJSON(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	actor, ok := s.requireActor(w, r, input.Actor)
	if !ok {
		return
	}
	stateURL, refusal := legionStateURL(input.StateURL)
	if refusal != "" {
		writeError(w, r, apicode.LegionSettingInput, refusal)
		return
	}
	project, ok := s.legionProject(w, r)
	if !ok {
		return
	}
	settings, err := legion.PutSettings(r.Context(), s.deps.Store.Pool, project, stateURL, actor)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if err := legion.NotifyRead(r.Context(), s.deps.Store.Pool, project); err != nil {
		slog.Warn("dispatch: announce a Legion setting write", "project", project, "error", err)
	}
	WriteJSON(w, http.StatusOK, settings)
}

func (s *server) deleteLegionSetting(w http.ResponseWriter, r *http.Request) {
	caller, human, ok := s.admittedCaller(w, r)
	if !ok {
		return
	}
	sessionBound := !human && credentialProvesSession(caller)
	legacyBody, err := legacyDaemonDeleteBody(r, caller, human)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	var input actorInput
	if !human && !sessionBound && !s.decodeOptionalJSON(w, r, &input) {
		return
	}
	actor, err := s.recordedActor(r, caller, human, input.Actor)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return
	}
	if legacyBody {
		slog.Warn("dispatch: ignored legacy daemon DELETE body", "caller", actor.ID, "caller_kind", actor.Kind, "project", r.PathValue("key"), "content_length", r.ContentLength)
	}
	project, ok := s.legionProject(w, r)
	if !ok {
		return
	}
	deleted, err := legion.DeleteSettings(r.Context(), s.deps.Store.Pool, project)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if !deleted {
		writeError(w, r, apicode.NotFound, "this project has no Legion daemon configured")
		return
	}
	if err := legion.NotifyRead(r.Context(), s.deps.Store.Pool, project); err != nil {
		slog.Warn("dispatch: announce a Legion setting removal", "project", project, "error", err)
	}
	w.WriteHeader(http.StatusNoContent)
}

func legacyDaemonDeleteBody(r *http.Request, caller model.Actor, human bool) (bool, error) {
	if r.Body == nil || r.Body == http.NoBody || r.ContentLength == 0 {
		return false, nil
	}
	if human && r.ContentLength > 0 {
		return true, nil
	}
	if !human && !credentialProvesSession(caller) {
		return false, nil
	}
	reads := maxJSONRequestBytes + 1
	if human {
		reads = 1
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, reads))
	if err != nil {
		return false, errorf(apicode.RequestBodyUnreadable, "could not read the request body: %v", err)
	}
	if human || len(body) == 0 || len(body) > int(maxJSONRequestBytes) {
		return len(body) > 0, nil
	}
	var supplied actorInput
	return json.Unmarshal(body, &supplied) != nil || supplied.Actor == nil || !supplied.Actor.SameAs(caller), nil
}

func (s *server) legionProject(w http.ResponseWriter, r *http.Request) (string, bool) {
	project := strings.TrimSpace(r.PathValue("key"))
	if !projectKeyPattern.MatchString(project) {
		writeError(w, r, apicode.InvalidProject, projectKeyProblem("project", project))
		return "", false
	}
	if _, err := s.loadProject(r.Context(), s.deps.Store.Pool, project); err != nil {
		s.writeHandlerError(w, r, err)
		return "", false
	}
	return project, true
}

func legionStateURL(raw string) (string, string) {
	stateURL, refusal := statetoken.StateURL(raw)
	if refusal != "" {
		return "", "state_url " + refusal
	}
	return stateURL, ""
}
