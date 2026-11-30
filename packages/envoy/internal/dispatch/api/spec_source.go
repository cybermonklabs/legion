package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// The spec sources of a project (D5 of the work-units plan): the repositories whose approved spec
// the project holds, one row of spec_sources per project and repository, with the branch The Spec
// of that repository is read from and whether the source is on. A project names several, as it
// names several architecture sources. The approval of a change request of an issue of an enabled
// source writes that repository's approved spec; this file holds the setting alone.

// putSpecSourceInput is the body of PUT /api/v1/projects/{key}/spec-sources/{owner}/{repo}.
type putSpecSourceInput struct {
	Branch string       `json:"branch" required:"true"`
	Actor  *model.Actor `json:"actor"`
}

// specSourceColumns selects one spec_sources row in the order scanSpecSource reads it.
const specSourceColumns = `project_key, repo, branch, enabled, created_by, created_at, updated_at`

func scanSpecSource(row pgx.Row) (model.SpecSource, error) {
	var source model.SpecSource
	var createdBy []byte
	if err := row.Scan(&source.Project, &source.Repo, &source.Branch, &source.Enabled, &createdBy, &source.CreatedAt, &source.UpdatedAt); err != nil {
		return model.SpecSource{}, err
	}
	if err := json.Unmarshal(createdBy, &source.CreatedBy); err != nil {
		return model.SpecSource{}, fmt.Errorf("decode the writer of a spec source: %w", err)
	}
	return source, nil
}

// putSpecSource names the repository in the path a spec source of the project, or changes the
// branch of the one it is, and turns it on.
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
	owner, name, err := s.sourcePathRepo(r)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	branch := strings.TrimSpace(input.Branch)
	if branch == "" {
		writeError(w, r, apicode.SourceInput, "branch is required")
		return
	}
	actorJSON, err := encodeJSON(actor)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	tx, err := s.begin(r.Context())
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(r.Context())
	if err := tx.QueryRow(r.Context(), "select key from projects where key = $1", key).Scan(new(string)); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	source, err := scanSpecSource(tx.QueryRow(r.Context(), `
		insert into spec_sources (project_key, repo, branch, enabled, created_by)
		values ($1, $2, $3, true, $4)
		on conflict (project_key, repo) do update set branch = excluded.branch, enabled = true, updated_at = now()
		returning `+specSourceColumns, key, owner+"/"+name, branch, actorJSON))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if err := tx.Commit(r.Context()); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, source)
}

// listProjectSpecSources answers the project's spec sources by repository; [] when it names none,
// and 404 for a project that does not exist.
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
	if err := pool.QueryRow(r.Context(), "select key from projects where key = $1", key).Scan(new(string)); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	rows, err := pool.Query(r.Context(), `select `+specSourceColumns+` from spec_sources where project_key = $1 order by repo`, key)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	sources, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (model.SpecSource, error) { return scanSpecSource(row) })
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if sources == nil {
		sources = []model.SpecSource{}
	}
	WriteJSON(w, http.StatusOK, sources)
}

// deleteSpecSource removes the repository in the path from the project's spec sources.
func (s *server) deleteSpecSource(w http.ResponseWriter, r *http.Request) {
	var input actorInput
	if !s.decodeOptionalJSON(w, r, &input) {
		return
	}
	if _, ok := s.requireActor(w, r, input.Actor); !ok {
		return
	}
	owner, name, err := s.sourcePathRepo(r)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	pool, err := s.readyPool()
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	tag, err := pool.Exec(r.Context(), `delete from spec_sources where project_key = $1 and repo = $2`, r.PathValue("key"), owner+"/"+name)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if tag.RowsAffected() == 0 {
		writeError(w, r, apicode.SourceNotFound, "no spec source from "+owner+"/"+name+" configured for "+r.PathValue("key"))
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
