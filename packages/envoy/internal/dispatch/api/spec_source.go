package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/specsource"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// The spec sources of a project: the repositories whose approved spec the project holds, one row
// of spec_sources per project and repository, with the branch The Spec of that repository is read
// from. A project names several, as it names several architecture sources, and a source stays on
// until it is removed: every write stores enabled true, as an architecture source's does. This
// file holds the setting alone.
//
// Each write appends settings.spec_source.updated with the source and its writer, and the two
// writes are not alike, on purpose, as the proven-sessions setting's are
// (project_proven_sessions.go). Naming a new source puts the issues of one more repository under
// the person gate, so any credential that may write the project may add one. A removal, and a PUT
// that moves a source to another branch, can take a repository's issues out of that gate, so each
// needs the person scope: the DELETE's declaration states it (its OAuthScopes), and the PUT asks it
// of its caller only when the row it would update names another branch (putSpecSourceFrom).
//
// Both versions' routes run one core each - the save (putSpecSourceFrom), the list
// (querySpecSources) and the removal (deleteSpecSourceAs) - behind a front of their own version.

// The refusals of the /api/v2 spec source routes beside those they share with the architecture
// source routes (sourceInputRefusal, sourceUnreadableRefusal).
var (
	specSourceMissingRefusal = apicode.Refusal{Condition: apicode.SpecSourceMissing, Code: apicode.SourceNotFound}
	specSourceMoveRefusal    = apicode.Refusal{Condition: apicode.SpecSourceMoveWithoutPersonScope, Code: apicode.OAuthScopeRequired}
)

// putSpecSourceInput is the body of PUT /api/v1/projects/{key}/spec-sources/{owner}/{repo} and of
// PUT /api/v2/projects/{key}/spec-sources/{owner}/{repo} (putSpecSourceV2).
type putSpecSourceInput struct {
	Branch string       `json:"branch" required:"true"`
	Actor  *model.Actor `json:"actor"`
}

// specSourceColumns selects one spec_sources row in the order scanSpecSource reads it.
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

// putSpecSource answers PUT /api/v1/projects/{key}/spec-sources/{owner}/{repo}: the save
// putSpecSourceFrom makes of the body it decodes.
func (s *server) putSpecSource(w http.ResponseWriter, r *http.Request) {
	var input putSpecSourceInput
	if err := decodeJSON(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.putSpecSourceFrom(w, r, input, nil)
}

// putSpecSourceFrom names the repository in the path a spec source of the project, or changes the
// branch of the one it is, the work both versions' PUT does once each has read its body. The
// GitHub App first proves it reads the repository and that the branch is the name of a branch it
// has (checkSourceAccess, as an architecture source's save proves it): a missing branch, a commit
// SHA, HEAD or a refs/ path is 409 SOURCE_ACCESS, and nothing is written. A move to another branch
// needs the person scope; the upsert's own guard asks it, so a source another write named between
// the access check and this one is held to it too.
//
// unchanged is /api/v2's no-op rule (specSourceSaveChangesNothing), asked of the source the
// project already has from the path's repository, read on the pool before the access check, with
// input as this save holds it, its branch trimmed: where it answers true, the source is answered
// as it stands and nothing is written - no access check, no event. /api/v1 passes nil, and saves
// the source again.
func (s *server) putSpecSourceFrom(w http.ResponseWriter, r *http.Request, input putSpecSourceInput, unchanged func(stored specsource.SpecSource, input putSpecSourceInput) bool) {
	key := r.PathValue("key")
	actor, ok := s.requireActor(w, r, input.Actor)
	if !ok {
		return
	}
	owner, name, err := s.sourcePathRepo(r)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	input.Branch = strings.TrimSpace(input.Branch)
	if input.Branch == "" {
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
	repo := owner + "/" + name
	if unchanged != nil {
		stored, err := scanSpecSource(pool.QueryRow(r.Context(),
			`select `+specSourceColumns+` from spec_sources where project_key = $1 and repo = $2`, key, repo))
		switch {
		case err == nil && unchanged(stored, input):
			WriteJSON(w, http.StatusOK, stored)
			return
		case err != nil && !errors.Is(err, pgx.ErrNoRows):
			s.writeHandlerError(w, r, err)
			return
		}
	}
	if _, err := s.checkSourceAccess(r.Context(), owner, name, input.Branch); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	actorJSON, err := encodeJSON(actor)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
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
		returning `+specSourceColumns, key, repo, input.Branch, actorJSON, person))
	if errors.Is(err, pgx.ErrNoRows) {
		// The guard held the update back: the repository is a source of the project on another
		// branch, and the credential holds no person scope.
		refuseMissingScope(w, r, model.ScopePerson, fmt.Sprintf(
			"%s is a spec source of %s on another branch, and moving it to %s needs the %s scope, which this request's credential does not hold",
			repo, key, input.Branch, model.ScopePerson))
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

// putSpecSourceV2 answers PUT /api/v2/projects/{key}/spec-sources/{owner}/{repo}: the save PUT
// /api/v1 makes there (putSpecSourceFrom), the project held to exist first, under /api/v2's no-op
// rule (specSourceSaveChangesNothing).
func (s *server) putSpecSourceV2(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) || !s.requireProjectV2(w, r, r.PathValue("key")) {
		return
	}
	s.putSpecSourceFrom(w, r, v2Body[putSpecSourceInput](r), specSourceSaveChangesNothing)
}

// specSourceSaveChangesNothing reports whether a save of input, its branch trimmed, would leave
// the stored source exactly as it stands: an enabled source of the same branch. A source records
// who named it and not who set its branch, so the save that changes nothing answers the source as
// it stands whoever sends it (noSetterRecorded).
func specSourceSaveChangesNothing(stored specsource.SpecSource, input putSpecSourceInput) bool {
	return stored.Enabled &&
		putChangesNothing(input, putSpecSourceInput{Branch: stored.Branch, Actor: input.Actor}, noSetterRecorded, "")
}

// querySpecSources reads the spec sources of the project key names by repository, the rows both
// versions' lists answer.
func querySpecSources(ctx context.Context, q store.Queryer, key string) ([]specsource.SpecSource, error) {
	rows, err := q.Query(ctx, `select `+specSourceColumns+` from spec_sources where project_key = $1 order by repo`, key)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (specsource.SpecSource, error) { return scanSpecSource(row) })
}

// listProjectSpecSources answers GET /api/v1/projects/{key}/spec-sources: the project's spec
// sources by repository (querySpecSources). A project with none answers [], and one that does not
// exist is still a 404, as listProjectArchitectureSources answers it.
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
	sources, err := querySpecSources(r.Context(), pool, key)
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

// specSourcesV2Query is GET /api/v2/projects/{key}/spec-sources's query: one page.
type specSourcesV2Query struct {
	pageQuery
}

// listProjectSpecSourcesV2 answers GET /api/v2/projects/{key}/spec-sources: one page of the
// sources GET /api/v1/projects/{key}/spec-sources lists (querySpecSources), the project held to
// exist first.
func (s *server) listProjectSpecSourcesV2(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	key := r.PathValue("key")
	if !s.requireProjectV2(w, r, key) {
		return
	}
	sources, err := querySpecSources(r.Context(), s.deps.Store.Pool, key)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, pageOf(sources, v2Query[specSourcesV2Query](r).pageQuery))
}

// deleteSpecSource answers DELETE /api/v1/projects/{key}/spec-sources/{owner}/{repo}: the removal
// deleteSpecSourceAs makes. The table gives the route the person scope, so the actor is the person
// the credential acts for.
func (s *server) deleteSpecSource(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.actingPerson(w, r)
	if !ok {
		return
	}
	s.deleteSpecSourceAs(w, r, actor)
}

// deleteSpecSourceV2 answers DELETE /api/v2/projects/{key}/spec-sources/{owner}/{repo}: the removal
// DELETE /api/v1 makes there (deleteSpecSourceAs), the project held to exist first. Its row gives
// it the person scope, so the actor is the person the credential acts for.
func (s *server) deleteSpecSourceV2(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) || !s.requireProjectV2(w, r, r.PathValue("key")) {
		return
	}
	actor, ok := s.actingPerson(w, r)
	if !ok {
		return
	}
	s.deleteSpecSourceAs(w, r, actor)
}

// deleteSpecSourceAs removes the repository in the path from the project's spec sources as actor,
// the work both versions' DELETE does once each has settled who sends it: 204, or 404
// SOURCE_NOT_FOUND for a repository that is no source of the project.
func (s *server) deleteSpecSourceAs(w http.ResponseWriter, r *http.Request, actor model.Actor) {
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
