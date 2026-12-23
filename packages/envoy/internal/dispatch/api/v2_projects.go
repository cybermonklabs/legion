package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/prioritystore"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

var (
	priorityMissingRefusal           = apicode.Refusal{Condition: apicode.PriorityMissing, Code: apicode.PriorityNotFound}
	nearCopyCheckMissingRefusal      = apicode.Refusal{Condition: apicode.NearCopyCheckMissing, Code: apicode.NearCopyCheckNotFound}
	architectureSourceMissingRefusal = apicode.Refusal{Condition: apicode.ArchitectureSourceMissing, Code: apicode.SourceNotFound}
	projectHasNoSourceRefusal        = apicode.Refusal{Condition: apicode.ProjectHasNoSource, Code: apicode.SourceNotFound}
	sourceInputRefusal               = apicode.Refusal{Condition: apicode.SourceInputInvalid, Code: apicode.SourceInput}
	sourceUnreadableRefusal          = apicode.Refusal{Condition: apicode.SourceUnreadable, Code: apicode.SourceAccess}
	projectInputRefusal              = apicode.Refusal{Condition: apicode.ProjectInputInvalid, Code: apicode.InvalidProject}
	projectKeyHeldRefusal            = apicode.Refusal{Condition: apicode.ProjectKeyHeld, Code: apicode.ProjectExists}
	excludeIssueInvalidRefusal       = apicode.Refusal{Condition: apicode.ExcludeIssueInvalid, Code: apicode.ExcludeIssueInput}
	repositoryPathInvalidRefusal     = apicode.Refusal{Condition: apicode.RepositoryPathInvalid, Code: apicode.InvalidRepository}
	gitHubAppKeyMissingRefusal       = apicode.Refusal{Condition: apicode.GitHubAppKeyMissing, Code: apicode.GitHubAppUnconfigured}
	priorityInputRefusal             = apicode.Refusal{Condition: apicode.PriorityInputInvalid, Code: apicode.PriorityInput}
	priorityIDHeldRefusal            = apicode.Refusal{Condition: apicode.PriorityIDHeld, Code: apicode.PriorityExists}
	priorityWrittenRefusal           = apicode.Refusal{Condition: apicode.PriorityWrittenSinceRead, Code: apicode.PriorityChanged}
)

const projectDefaultAssigneeText = "the person a project's unowned work lands on: who an issue created without " +
	"unassigned=true or an assignee, by nobody, under no parent or under a parent with nobody on it, goes to, " +
	"and who a question without an explicit recipient on an unassigned issue reaches"

const architectureSourceText = "components how many components the project holds from it"

const projectDefaultRepositoryText = "the repository, owner/name, an issue of the project resolves to when neither " +
	"the issue nor an issue above it names one"

const projectProvenSessionsText = "true while the project's proven-sessions setting is on, under which a " +
	"role-holder publication, the role a recorded result stores, and a parent's architect's filing of a child " +
	"with no priority under a P0 issue without the p0 scope each count the writer's session only on a " +
	"credential that proves it"

type projectListV2Query struct {
	pageQuery
	Include []string `query:"include,comma" enum:"default_assignee"`
}

type projectV2 struct {
	Key               string    `json:"key"`
	Name              string    `json:"name"`
	OpenAsks          int       `json:"open_asks"`
	GatedSteps        []string  `json:"gated_steps"`
	DefaultRepository *string   `json:"default_repository,omitempty"`
	ProvenSessions    bool      `json:"proven_sessions"`
	CreatedAt         time.Time `json:"created_at"`
	DefaultAssignee   *string   `json:"default_assignee,omitempty"`
}

const projectV2Query = `
		select p.key, p.name, coalesce(open_asks.total, 0), p.gated_steps, p.default_repo, p.proven_sessions, p.created_at, p.default_assignee
		from projects p` + projectOpenAsksJoin + `
		where $1::text is null or p.key = $1
		order by p.key
		limit $2 offset $3`

func (s *server) readProjectsV2(r *http.Request, key *string, limit, offset int, withDefault bool) ([]projectV2, error) {
	rows, err := s.deps.Store.Pool.Query(r.Context(), projectV2Query, key, limit, offset)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (projectV2, error) {
		var project projectV2
		var assignee string
		if err := row.Scan(&project.Key, &project.Name, &project.OpenAsks, &project.GatedSteps, &project.DefaultRepository, &project.ProvenSessions, &project.CreatedAt, &assignee); err != nil {
			return projectV2{}, err
		}
		// kept for one release: check-narrowings
		project.GatedSteps = gatedStepsWithout(project.GatedSteps)
		if withDefault {
			project.DefaultAssignee = &assignee
		}
		return project, nil
	})
}

func (s *server) listProjectsV2(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	query := v2Query[projectListV2Query](r)
	var total int
	if err := s.deps.Store.Pool.QueryRow(r.Context(), `select count(*) from projects`).Scan(&total); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	projects, err := s.readProjectsV2(r, nil, query.Limit, query.Offset, slices.Contains(query.Include, "default_assignee"))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, newPage(projects, total, query.pageQuery))
}

func (s *server) createProjectV2(w http.ResponseWriter, r *http.Request) {
	created, ok := s.createProjectFrom(w, r, v2Body[createProjectInput](r))
	if !ok {
		return
	}
	WriteJSON(w, http.StatusCreated, projectV2{
		Key: created.Key, Name: created.Name, OpenAsks: created.OpenAsks, GatedSteps: created.GatedSteps,
		DefaultRepository: created.DefaultRepo, ProvenSessions: created.ProvenSessions, CreatedAt: created.CreatedAt,
		DefaultAssignee: &created.DefaultAssignee,
	})
}

type patchProjectV2Input struct {
	DefaultAssignee *string `json:"default_assignee"`
	// kept for one release: steps-write-admits
	GatedSteps        *[]string       `json:"gated_steps" enum:"decisions,criteria,spec"`
	DefaultRepository json.RawMessage `json:"default_repository"`
	ProvenSessions    *bool           `json:"proven_sessions"`
	Actor             *model.Actor    `json:"actor"`
}

func (s *server) patchProjectV2(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	key := r.PathValue("key")
	project, err := s.loadProject(r.Context(), s.deps.Store.Pool, key)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	body := v2Body[patchProjectV2Input](r)
	if covers, scoped := s.callerProject(r); scoped && len(body.DefaultRepository) > 0 {
		writeError(w, r, apicode.ProjectScopeDeployment, fmt.Sprintf(
			"this request's credential names project %s, and a project's default_repository belongs to the deployment rather than to a project",
			covers))
		return
	}
	repo, repoNamed, err := parseIssueRepo(body.DefaultRepository, "default_repository", apicode.InvalidProject)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if body.DefaultAssignee == nil && body.GatedSteps == nil && !repoNamed && body.ProvenSessions == nil {
		writeError(w, r, apicode.InvalidProject, "a patch of a project names default_assignee, gated_steps, default_repository, proven_sessions or more than one of them")
		return
	}
	var actor model.Actor
	var ok bool
	if body.DefaultAssignee != nil || (body.ProvenSessions != nil && !*body.ProvenSessions) {
		actor, ok = s.settingsWriter(w, r, body.Actor)
	} else {
		actor, ok = s.requireActor(w, r, body.Actor)
	}
	if !ok {
		return
	}
	var assignee string
	if body.DefaultAssignee != nil {
		if assignee, ok = s.allowedDefaultAssignee(w, r, "default_assignee", *body.DefaultAssignee); !ok {
			return
		}
	}
	var steps []string
	if body.GatedSteps != nil {
		if steps, ok = validGatedSteps(w, r, "gated_steps", body.GatedSteps); !ok {
			return
		}
	}

	tx, err := s.begin(r.Context())
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(r.Context())
	var events []model.Event
	if body.DefaultAssignee != nil {
		event, err := s.writeProjectDefaultAssignee(r.Context(), tx, actor, key, assignee)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		events = append(events, event)
	}
	if body.ProvenSessions != nil {
		event, err := s.writeProjectProvenSessions(r.Context(), tx, actor, &project, *body.ProvenSessions)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		if event != nil {
			events = append(events, *event)
		}
	}
	if body.GatedSteps != nil {
		event, err := s.writeProjectGatedSteps(r.Context(), tx, actor, &project, steps)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		if event != nil {
			events = append(events, *event)
		}
	}
	if repoNamed {
		_, event, err := s.writeProjectDefaultRepository(r.Context(), tx, actor, key, repo)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		if event != nil {
			events = append(events, *event)
		}
	}
	if err := tx.Commit(r.Context()); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.publish(r.Context(), events...)
	patched, err := s.readProjectsV2(r, &key, 1, 0, body.DefaultAssignee != nil)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if len(patched) == 0 {
		s.writeHandlerError(w, r, errorf(apicode.ProjectNotFound, "project not found"))
		return
	}
	WriteJSON(w, http.StatusOK, patched[0])
}

func (s *server) requireProjectV2(w http.ResponseWriter, r *http.Request, key string) bool {
	if _, err := s.loadProject(r.Context(), s.deps.Store.Pool, key); err != nil {
		s.writeHandlerError(w, r, err)
		return false
	}
	return true
}

func (s *server) getArchitectureTreeV2(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) || !s.requireProjectV2(w, r, r.PathValue("key")) {
		return
	}
	s.getArchitectureTree(w, r)
}

type projectPlansV2Query struct {
	pageQuery
	From           *time.Time `query:"from"`
	To             *time.Time `query:"to"`
	PlannedOrRated bool       `query:"planned_or_rated"`
}

func (s *server) listProjectPlansV2(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	key := r.PathValue("key")
	if !s.requireProjectV2(w, r, key) {
		return
	}
	query := v2Query[projectPlansV2Query](r)
	if query.From != nil && query.To != nil && !query.From.Before(*query.To) {
		writeError(w, r, apicode.InvalidQuery, "from must be before to")
		return
	}
	finished, err := projectFinishedIssues(r.Context(), s.deps.Store.Pool, key, workflowstore.Window{Since: query.From, Until: query.To}, workflowstore.PlansFilter{PlannedOrRated: query.PlannedOrRated})
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, pageOf(finished.Issues, query.pageQuery))
}

type architectureSourcesV2Query struct {
	pageQuery
}

func (s *server) listProjectArchitectureSourcesV2(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	key := r.PathValue("key")
	if !s.requireProjectV2(w, r, key) {
		return
	}
	sources, err := querySources(r.Context(), s.deps.Store.Pool, `where project_key = $1 order by id`, key)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, pageOf(sources, v2Query[architectureSourcesV2Query](r).pageQuery))
}

func (s *server) deleteArchitectureSourceV2(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) || !s.requireProjectV2(w, r, r.PathValue("key")) {
		return
	}
	actor, ok := s.requireActor(w, r, v2Body[actorInput](r).Actor)
	if !ok {
		return
	}
	s.deleteArchitectureSourceAs(w, r, actor)
}

func (s *server) putArchitectureSourceV2(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) || !s.requireProjectV2(w, r, r.PathValue("key")) {
		return
	}
	s.putArchitectureSourceFrom(w, r, v2Body[putArchitectureSourceInput](r), architectureSourceSaveChangesNothing)
}

func architectureSourceSaveChangesNothing(stored model.ArchitectureSource, input putArchitectureSourceInput) bool {
	return stored.Enabled &&
		putChangesNothing(input, putArchitectureSourceInput{Branch: stored.Branch, Actor: input.Actor}, noSetterRecorded, "")
}

type architectureSyncV2Input struct {
	Repos []string `json:"repos"`
}

func (s *server) syncArchitectureV2(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	key := r.PathValue("key")
	if !s.requireProjectV2(w, r, key) {
		return
	}
	repos := v2Body[architectureSyncV2Input](r).Repos
	if len(repos) == 0 {
		if err := projectSourcesRefusal(r.Context(), s.deps.Store.Pool, key); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		sources, ok := s.syncProjectSources(w, r)
		if !ok {
			return
		}
		WriteJSON(w, http.StatusOK, pageOf(sources, pageQuery{}))
		return
	}
	held, err := namedArchitectureSources(r.Context(), s.deps.Store.Pool, key, repos)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	sources := make([]model.ArchitectureSource, 0, len(held))
	for _, source := range held {
		synced, ended := s.importArchitectureSource(r.Context(), key, source.Repo)
		if err := sourceHeldRefusal(key, source.Repo, ended != importNoSource); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		if s.writeUnrecordedImport(w, r, ended) {
			return
		}
		sources = append(sources, synced)
	}
	WriteJSON(w, http.StatusOK, pageOf(sources, pageQuery{}))
}

// projectSourcesRefusal refuses a sync of every source of the project key, read on q, where the
// project holds none: 404 SOURCE_NOT_FOUND.
func projectSourcesRefusal(ctx context.Context, q queryer, key string) error {
	var held bool
	if err := q.QueryRow(ctx, `select exists (select 1 from architecture_sources where project_key = $1)`, key).Scan(&held); err != nil {
		return fmt.Errorf("read whether %s holds an architecture source: %w", key, err)
	}
	if !held {
		return errorf(apicode.SourceNotFound, "no architecture source configured for %s", key)
	}
	return nil
}

// sourceHeldRefusal refuses a sync of the project key's source from repo where held says the
// project holds none: 404 SOURCE_NOT_FOUND, naming it. The sync asks it of the sources it read
// (namedArchitectureSources), and again of each import's own load of its source
// (importArchitectureSource), which a removal between the two leaves without one.
func sourceHeldRefusal(key, repo string, held bool) error {
	if !held {
		return sourceNotFoundError(key, repo)
	}
	return nil
}

// namedArchitectureSources is the sources of the project key that repos names, each owner/name
// once, in the order they were added, read on q; a value that is no repository is 400
// SOURCE_INPUT, and one the project holds no source from 404 SOURCE_NOT_FOUND, naming it.
func namedArchitectureSources(ctx context.Context, q queryer, key string, repos []string) ([]model.ArchitectureSource, error) {
	named := make([]string, 0, len(repos))
	for _, raw := range repos {
		owner, name, err := parseSourceRepo(raw)
		if err != nil {
			return nil, err
		}
		if repo := owner + "/" + name; !slices.Contains(named, repo) {
			named = append(named, repo)
		}
	}
	held, err := querySources(ctx, q, `where project_key = $1 and repo = any($2) order by id`, key, named)
	if err != nil {
		return nil, err
	}
	for _, repo := range named {
		if err := sourceHeldRefusal(key, repo, slices.ContainsFunc(held, func(source model.ArchitectureSource) bool { return source.Repo == repo })); err != nil {
			return nil, err
		}
	}
	return held, nil
}

type relatedSearchV2Query struct {
	Include []string `query:"include,comma" enum:"other_projects"`
}

func (s *server) postRelatedSearchV2(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) || !s.requireProjectV2(w, r, r.PathValue("key")) {
		return
	}
	request := v2Body[relatedRequest](r)
	if length := text.Units16(request.Title); length > contracts.IssueTitleMax {
		capExceeded(w, r, "title", length, contracts.IssueTitleMax)
		return
	}
	s.answerRelated(w, r, request, slices.Contains(v2Query[relatedSearchV2Query](r).Include, "other_projects"))
}

type nearCopyChecksV2Query struct {
	pageQuery
	From *time.Time `query:"from"`
	To   *time.Time `query:"to"`
}

const (
	nearCopyChecksV2PageQuery = `
select ` + nearCopyCheckColumns + `, null::text
  from near_copy_checks
 where project_key = $1
   and ($2::timestamptz is null or created_at >= $2)
   and ($3::timestamptz is null or created_at < $3)
 order by created_at, id
 limit $4 offset $5`
	nearCopyChecksV2CountQuery = `
select count(*)
  from near_copy_checks
 where project_key = $1
   and ($2::timestamptz is null or created_at >= $2)
   and ($3::timestamptz is null or created_at < $3)`
)

func (s *server) listNearCopyChecksV2(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	pool, err := s.readyPool()
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	key := r.PathValue("key")
	if !s.requireProjectV2(w, r, key) {
		return
	}
	query := v2Query[nearCopyChecksV2Query](r)
	if query.From != nil && query.To != nil && !query.From.Before(*query.To) {
		writeError(w, r, apicode.InvalidQuery, "from must be before to")
		return
	}
	var total int
	if err := pool.QueryRow(r.Context(), nearCopyChecksV2CountQuery, key, query.From, query.To).Scan(&total); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	rows, err := pool.Query(r.Context(), nearCopyChecksV2PageQuery, key, query.From, query.To, query.Limit, query.Offset)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	checks, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (model.NearCopyCheck, error) {
		var check model.NearCopyCheck
		err := scanNearCopyCheck(row, &check)
		return check, err
	})
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, newPage(checks, total, query.pageQuery))
}

func (s *server) getNearCopyCheckV2(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	pool, err := s.readyPool()
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	id := r.PathValue("id")
	err = pgx.ErrNoRows
	var check model.NearCopyCheck
	if _, parsed := uuid.Parse(id); parsed == nil {
		check, err = readNearCopyCheck(r.Context(), pool, id)
	}
	if errors.Is(err, pgx.ErrNoRows) {
		writeError(w, r, apicode.NearCopyCheckNotFound, "no near-copy check has the id "+id)
		return
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, check)
}

type prioritiesV2Query struct {
	pageQuery
	Project []string `query:"project"`
	Include []string `query:"include,comma" enum:"fault_issues"`
}

type prioritiesV2 struct {
	page[displaymodel.PriorityRow]
	WorkUnderNoPriority workUnderNoPriorityV2 `json:"work_under_no_priority"`
	PriorityWorkParked  priorityWorkParkedV2  `json:"priority_work_parked"`
	Empty               string                `json:"empty,omitempty"`
}

type workUnderNoPriorityV2 struct {
	Count     int                    `json:"count"`
	ByProject *map[string]int        `json:"by_project,omitempty"`
	Issues    *[]model.PriorityIssue `json:"issues,omitempty"`
}

type priorityWorkParkedV2 struct {
	Count      int                    `json:"count"`
	ByPriority *map[string]int        `json:"by_priority,omitempty"`
	Issues     *[]model.PriorityIssue `json:"issues,omitempty"`
}

func (s *server) listPrioritiesV2(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	query := v2Query[prioritiesV2Query](r)
	projects := make([]string, 0, len(query.Project))
	for _, project := range query.Project {
		if named := strings.TrimSpace(project); named != "" {
			projects = append(projects, named)
		}
	}
	withIssues := slices.Contains(query.Include, "fault_issues")
	summary := query.Limit == 0 && !withIssues
	body, live, err := s.readPriorities(r.Context(), projects, summary)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	answer := prioritiesV2{
		page:                newPage[displaymodel.PriorityRow](nil, live, query.pageQuery),
		WorkUnderNoPriority: workUnderNoPriorityV2{Count: body.WorkUnderNoPriority.Count},
		PriorityWorkParked:  priorityWorkParkedV2{Count: body.PriorityWorkParked.Count},
		Empty:               body.Empty,
	}
	if query.Limit > 0 {
		answer.page = pageOf(body.Priorities, query.pageQuery)
		s.readPriorityTrees(r, answer.Items)
		s.readPriorityReferences(r, answer.Items)
	}
	if !summary {
		answer.WorkUnderNoPriority.ByProject = &body.WorkUnderNoPriority.ByProject
		answer.PriorityWorkParked.ByPriority = &body.PriorityWorkParked.ByPriority
	}
	if withIssues {
		answer.WorkUnderNoPriority.Issues = &body.WorkUnderNoPriority.Issues
		answer.PriorityWorkParked.Issues = &body.PriorityWorkParked.Issues
	}
	WriteJSON(w, http.StatusOK, answer)
}

func (s *server) createPriorityV2(w http.ResponseWriter, r *http.Request) {
	s.createPriorityFrom(w, r, v2Body[createPriorityInput](r))
}

func (s *server) requirePriorityV2(w http.ResponseWriter, r *http.Request, id string) bool {
	_, held, err := prioritystore.Read(r.Context(), s.deps.Store.Pool, id)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return false
	}
	if !held {
		writeError(w, r, apicode.PriorityNotFound, fmt.Sprintf("no priority of the id %q", id))
	}
	return held
}

func (s *server) deletePriorityV2(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) || !s.requirePriorityV2(w, r, r.PathValue("id")) {
		return
	}
	actor, ok := s.requireActor(w, r, v2Body[actorInput](r).Actor)
	if !ok {
		return
	}
	s.deletePriorityAs(w, r, actor)
}

func (s *server) patchPriorityV2(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) || !s.requirePriorityV2(w, r, r.PathValue("id")) {
		return
	}
	s.patchPriorityFrom(w, r, v2Body[patchPriorityInput](r))
}

type priorityActsV2Query struct {
	pageQuery
	Sort querySort `query:"sort" enum:"at" default:"-at"`
}

func (s *server) listPriorityActsV2(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	id := r.PathValue("id")
	if !s.requirePriorityV2(w, r, id) {
		return
	}
	query := v2Query[priorityActsV2Query](r)
	acts, err := priorityActsOf(r.Context(), s.deps.Store.Pool, id)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if !query.Sort.Descending {
		slices.Reverse(acts)
	}
	page := pageOf(acts, query.pageQuery)
	reader := s.readDisplayTrees(r.Context(), wantsDisplayTrees(r))
	shapePriorityActs(reader, page.Items)
	reader.resolve()
	WriteJSON(w, http.StatusOK, page)
}

type relatedCheckStatsV2Query struct {
	Project    []string   `query:"project"`
	SourceKind string     `query:"source_kind" enum:"issue,ask,decision_block"`
	From       *time.Time `query:"from"`
	To         *time.Time `query:"to"`
}

type relatedCheckStatsV2 struct {
	Project            []string                 `json:"project"`
	SourceKind         *string                  `json:"source_kind"`
	From               *time.Time               `json:"from"`
	To                 *time.Time               `json:"to"`
	Total              int                      `json:"total"`
	BySourceKind       map[string]int           `json:"by_source_kind"`
	ByOutcome          map[string]int           `json:"by_outcome"`
	BySearch           map[string]int           `json:"by_search"`
	ByReason           map[string]int           `json:"by_reason"`
	Completed          int                      `json:"completed"`
	SkippedForTime     int                      `json:"skipped_for_time"`
	OtherProjectOffers int                      `json:"other_project_offers"`
	KeywordMS          model.RelatedCheckTiming `json:"keyword_ms"`
	TotalMS            model.RelatedCheckTiming `json:"total_ms"`
}

func (s *server) getRelatedCheckStatsV2(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	query := v2Query[relatedCheckStatsV2Query](r)
	projects := []string{}
	for _, project := range query.Project {
		project = strings.TrimSpace(project)
		if !projectKeyPattern.MatchString(project) {
			writeError(w, r, apicode.InvalidProject, projectKeyProblem("project", project))
			return
		}
		if !slices.Contains(projects, project) {
			projects = append(projects, project)
		}
	}
	if query.From != nil && query.To != nil && !query.From.Before(*query.To) {
		writeError(w, r, apicode.InvalidQuery, "from must be before to")
		return
	}
	report := model.RelatedChecksReport{From: query.From, To: query.To}
	if query.SourceKind != "" {
		report.SourceKind = &query.SourceKind
	}
	var filter []string
	if len(projects) > 0 {
		filter = projects
	}
	if err := s.relatedChecksReportOf(r.Context(), &report, filter); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, relatedCheckStatsV2{
		Project: projects, SourceKind: report.SourceKind, From: report.From, To: report.To,
		Total: report.Total, BySourceKind: report.BySourceKind, ByOutcome: report.ByOutcome, BySearch: report.BySearch,
		ByReason: report.ByReason, Completed: report.Completed, SkippedForTime: report.SkippedForTime,
		OtherProjectOffers: report.OtherProjectOffers, KeywordMS: report.KeywordMS, TotalMS: report.TotalMS,
	})
}
