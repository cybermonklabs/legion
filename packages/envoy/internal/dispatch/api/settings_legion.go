// settings_legion.go serves a project's Legion daemon (dispatch://INFRA-1077), a named
// sub-resource of the project it serves: GET, PUT and DELETE /api/v1/projects/{key}/legion/daemon,
// served at the same path under /api/v2 too, since they are rows of the INFRA-979 tree
// (OfINFRA979).
// No route lists every project's daemon: R26 of dispatch://INFRA-979's spec permits one
// cross-project read, and this is not it, so a page that shows every daemon reads each project's.
//
// A project's daemon is the one Dispatch reads that project's state from
// (internal/dispatch/legion). The path names the project, but writing one belongs to the
// deployment rather than to that project — it points Dispatch at a host, which a credential that
// names one project has no business doing — so the PUT and the DELETE are classed
// scopeDeployment beside the project's default-repository row, not scopeProject (the route files'
// Scope).
//
// Like putDeliverySettings, these write no event. The write belongs to
// the deployment, so there is no project whose event it would be, and events/broker.go's
// eventOwnerKey refuses an ownerless event; the row's own created_by and updated_at are the
// record of who set it and when.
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
	if !s.requireAuthenticated(w, r) {
		return
	}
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
	caller, human, err := s.optionalActor(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return
	}
	sessionBound := !human && credentialProvesSession(caller)
	legacyBody := legacyDaemonDeleteBody(r, caller, human)
	var input actorInput
	if !human && !sessionBound && !s.decodeOptionalJSON(w, r, &input) {
		return
	}
	actor, err := recordedActor(r, caller, human, input.Actor)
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

func legacyDaemonDeleteBody(r *http.Request, caller model.Actor, human bool) bool {
	if r.Body == nil || r.Body == http.NoBody || r.ContentLength == 0 {
		return false
	}
	if human {
		if r.ContentLength > 0 {
			return true
		}
		var first [1]byte
		n, err := io.ReadFull(r.Body, first[:])
		return n > 0 || (err != nil && !errors.Is(err, io.EOF))
	}
	if !credentialProvesSession(caller) {
		return false
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, maxJSONRequestBytes+1))
	if err != nil || len(body) > int(maxJSONRequestBytes) {
		return true
	}
	if len(body) == 0 {
		return false
	}
	var supplied actorInput
	return json.Unmarshal(body, &supplied) != nil || supplied.Actor == nil || !supplied.Actor.SameAs(caller)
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
