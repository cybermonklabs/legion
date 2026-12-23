package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/specsource"
)

type putSpecSourceInput struct {
	Branch string       `json:"branch" required:"true"`
	Actor  *model.Actor `json:"actor"`
}

const specSourceColumns = `project_key, repo, branch, enabled, created_by, created_at, updated_at`

func scanSpecSource(row pgx.Row) (specsource.SpecSource, error) {
	var source specsource.SpecSource
	var createdBy []byte
	if err := row.Scan(&source.Project, &source.Repo, &source.Branch, &source.Enabled, &createdBy, &source.CreatedAt, &source.UpdatedAt); err != nil {
		return specsource.SpecSource{}, err
	}
	if err := json.Unmarshal(createdBy, &source.CreatedBy); err != nil {
		return specsource.SpecSource{}, fmt.Errorf("decode the writer of a spec source: %w", err)
	}
	return source, nil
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
	pool, err := s.readyPool()
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if err := pool.QueryRow(r.Context(), "select key from projects where key = $1", key).Scan(new(string)); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if _, err := s.checkSourceAccess(r.Context(), owner, name, branch); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	actorJSON, err := encodeJSON(actor)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	repo := owner + "/" + name
	person := s.callerHoldsScope(r, model.ScopePerson)
	tx, err := s.begin(r.Context())
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(r.Context())
	source, err := scanSpecSource(tx.QueryRow(r.Context(), `
		insert into spec_sources (project_key, repo, branch, enabled, created_by)
		values ($1, $2, $3, true, $4)
		on conflict (project_key, repo) do update set branch = excluded.branch, enabled = true, updated_at = now()
		where $5::boolean or spec_sources.branch = excluded.branch
		returning `+specSourceColumns, key, repo, branch, actorJSON, person))
	if errors.Is(err, pgx.ErrNoRows) {
		refuseMissingScope(w, r, model.ScopePerson, fmt.Sprintf(
			"%s is a spec source of %s on another branch, and moving it to %s needs the %s scope, which this request's credential does not hold",
			repo, key, branch, model.ScopePerson))
		return
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	event, err := s.appendEvent(r.Context(), tx, projectOwner(key).event(
		"settings.spec_source.updated", actor, map[string]any{"source": source, "deleted": false},
	))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if err := tx.Commit(r.Context()); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.publish(r.Context(), event)
	WriteJSON(w, http.StatusOK, source)
}

func (s *server) listProjectSpecSources(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	key := r.PathValue("key")
	pool, err := s.readyPool()
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	rows, err := pool.Query(r.Context(), `select `+specSourceColumns+` from spec_sources where project_key = $1 order by repo`, key)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	sources, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (specsource.SpecSource, error) { return scanSpecSource(row) })
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if len(sources) == 0 {
		if err := pool.QueryRow(r.Context(), "select key from projects where key = $1", key).Scan(new(string)); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
	WriteJSON(w, http.StatusOK, sources)
}

func (s *server) deleteSpecSource(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.actingPerson(w, r)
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
	tx, err := s.begin(r.Context())
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(r.Context())
	source, err := scanSpecSource(tx.QueryRow(r.Context(), `
		delete from spec_sources where project_key = $1 and repo = $2
		returning `+specSourceColumns, key, repo))
	if errors.Is(err, pgx.ErrNoRows) {
		writeError(w, r, apicode.SourceNotFound, "no spec source from "+repo+" configured for "+key)
		return
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	event, err := s.appendEvent(r.Context(), tx, projectOwner(key).event(
		"settings.spec_source.updated", actor, map[string]any{"source": source, "deleted": true},
	))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if err := tx.Commit(r.Context()); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.publish(r.Context(), event)
	w.WriteHeader(http.StatusNoContent)
}
