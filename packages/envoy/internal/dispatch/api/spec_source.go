package api

import (
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/specsource/specsourcestore"
)

type putSpecSourceInput struct {
	Branch string       `json:"branch" required:"true"`
	Actor  *model.Actor `json:"actor"`
}

type specSourceResponse struct {
	Project   string      `json:"project"`
	Repo      string      `json:"repo"`
	Branch    string      `json:"branch"`
	Enabled   bool        `json:"enabled"`
	CreatedBy model.Actor `json:"created_by"`
	CreatedAt time.Time   `json:"created_at"`
	UpdatedAt time.Time   `json:"updated_at"`
}

func (s *server) putSpecSource(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	var input putSpecSourceInput
	if err := decodeJSON(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	actor, ok := s.requireActor(w, r, input.Actor)
	if !ok {
		return
	}
	owner, name, err := sourcePathRepo(r)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	branch := strings.TrimSpace(input.Branch)
	if branch == "" {
		writeError(w, r, apicode.SourceInput, "branch is required")
		return
	}
	sources := s.specSources()
	if err := sources.RequireProject(r.Context(), key); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if _, err := s.checkSourceAccess(r.Context(), owner, name, branch); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	source, event, err := sources.Put(r.Context(), key, owner+"/"+name, branch, actor)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.publish(r.Context(), event)
	WriteJSON(w, http.StatusOK, specSourceResponse(source))
}

func (s *server) listProjectSpecSources(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	sources, err := s.specSources().List(r.Context(), r.PathValue("key"))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	response := make([]specSourceResponse, len(sources))
	for i, source := range sources {
		response[i] = specSourceResponse(source)
	}
	WriteJSON(w, http.StatusOK, response)
}

func (s *server) deleteSpecSource(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.settingsWriter(w, r, nil)
	if !ok {
		return
	}
	key := r.PathValue("key")
	owner, name, err := sourcePathRepo(r)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	repo := owner + "/" + name
	event, err := s.specSources().Delete(r.Context(), key, repo, actor)
	if errors.Is(err, specsourcestore.ErrNotFound) {
		writeError(w, r, apicode.SourceNotFound, "no spec source from "+repo+" configured for "+key)
		return
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.publish(r.Context(), event)
	w.WriteHeader(http.StatusNoContent)
}
