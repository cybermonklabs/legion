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
)

// The spec sources of a project (dispatch://INFRA-3577/artifact/work-units-plan-md): the
// repositories whose approved spec the project holds, one row of spec_sources per project and
// repository, with the branch The Spec of that repository is read from. A project names several,
// as it names several architecture sources, and a source stays on until it is removed: every
// write stores enabled true, as an architecture source's does. This file holds the setting alone;
// a later change reads it, when the approval of a change request of an issue of a source writes
// that repository's approved spec.
//
// Each write appends settings.spec_source.updated with the source and its writer, and the two
// writes are not alike, on purpose, as the proven-sessions setting's are
// (project_proven_sessions.go). Naming a new source puts the issues of one more repository under
// the person gate, so any credential that may write the project may add one. A removal, and a PUT
// that moves a source to another branch, can take a repository's issues out of that gate, so each
// needs the person scope: the DELETE's declaration states it (its OAuthScopes), and the PUT asks it
// of its caller only when the row it would update names another branch (putSpecSource).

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
// branch of the one it is, once the GitHub App has proved it reads the repository and that branch
// is the name of a branch it has (checkSourceAccess, as an architecture source's save proves it):
// a missing branch, a commit SHA, HEAD or a refs/ path is 409 SOURCE_ACCESS, and nothing is
// written. A move to another branch needs the person scope; the upsert's own guard asks it, so a
// source another write named between the access check and this one is held to it too.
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
	// Read off the credential before the transaction opens, as every read of the caller is: a
	// sign-in's read takes a connection of the pool, which a held transaction's would deadlock.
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
		// The guard held the update back: the repository is a source of the project on another
		// branch, and the credential holds no person scope.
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

// listProjectSpecSources answers the project's spec sources by repository. A project with none
// answers [], and one that does not exist is still a 404, as listProjectArchitectureSources
// answers it.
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
	sources, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (model.SpecSource, error) { return scanSpecSource(row) })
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

// deleteSpecSource removes the repository in the path from the project's spec sources. The table
// gives the route the person scope, so the actor is the person the credential acts for.
func (s *server) deleteSpecSource(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.actingPerson(w, r)
	if !ok {
		return
	}
	key := r.PathValue("key")
	owner, name, err := s.sourcePathRepo(r)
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
