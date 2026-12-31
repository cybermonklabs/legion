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
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/architecture"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/prioritystore"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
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
	keptProjectUnseenRefusal         = apicode.Refusal{Condition: apicode.KeptProjectUnseen, Code: apicode.ProjectNotFound}
	excludeIssueInvalidRefusal       = apicode.Refusal{Condition: apicode.ExcludeIssueInvalid, Code: apicode.ExcludeIssueInput}

	priorityInputRefusal   = apicode.Refusal{Condition: apicode.PriorityInputInvalid, Code: apicode.PriorityInput}
	priorityIDHeldRefusal  = apicode.Refusal{Condition: apicode.PriorityIDHeld, Code: apicode.PriorityExists}
	priorityWrittenRefusal = apicode.Refusal{Condition: apicode.PriorityWrittenSinceRead, Code: apicode.PriorityChanged}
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
	core.PageQuery `dispatch:"private"`
	Include        []string `query:"include,comma" enum:"default_assignee"`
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

var projectV2Select = `
		select p.key, p.name, coalesce(open_asks.total, 0), p.gated_steps, p.default_repo, p.proven_sessions, p.created_at, p.default_assignee
		from projects p` + projectOpenAsksJoin

const projectV2Page = `
		order by p.key
		limit $2 offset $3`

var projectV2Query = projectV2Select + `
		where $1::text is null or p.key = $1` + projectV2Page

var projectV2Visibility = ` where ` + access.ProjectClause("p.key", "$1")

var projectListV2SQL = projectV2Select + projectV2Visibility + projectV2Page
var projectCountV2SQL = `select count(*) from projects p` + projectV2Visibility

func (s *server) readProjectsV2(r *http.Request, key *string, limit, offset int, withDefault bool) ([]projectV2, error) {
	rows, err := s.Deps.Store.Pool.Query(r.Context(), projectV2Query, key, limit, offset)
	if err != nil {
		return nil, err
	}
	return collectProjectsV2(rows, withDefault)
}

func collectProjectsV2(rows pgx.Rows, withDefault bool) ([]projectV2, error) {
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (projectV2, error) {
		var project projectV2
		var assignee string
		if err := row.Scan(&project.Key, &project.Name, &project.OpenAsks, &project.GatedSteps, &project.DefaultRepository, &project.ProvenSessions, &project.CreatedAt, &assignee); err != nil {
			return projectV2{}, err
		}
		// kept for one release: check-narrowings
		project.GatedSteps = core.GatedStepsWithout(project.GatedSteps)
		if withDefault {
			project.DefaultAssignee = &assignee
		}
		return project, nil
	})
}

func (s *server) listProjectsV2(w http.ResponseWriter, r *http.Request) {
	query := core.V2Query[projectListV2Query](r)
	viewer, err := s.RequestViewer(r.Context())
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	visibility := access.VisibilityArgument(viewer)
	var total int
	if err := s.Deps.Store.Pool.QueryRow(r.Context(), projectCountV2SQL, visibility).Scan(&total); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	rows, err := s.Deps.Store.Pool.Query(r.Context(), projectListV2SQL, visibility, query.Limit, query.Offset)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	projects, err := collectProjectsV2(rows, slices.Contains(query.Include, "default_assignee"))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, core.NewPage(projects, total, query.PageQuery))
}

func (s *server) createProjectV2(w http.ResponseWriter, r *http.Request) {
	created, ok := s.createProjectFrom(w, r, core.V2Body[createProjectInput](r))
	if !ok {
		return
	}
	core.WriteJSON(w, http.StatusCreated, projectV2{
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
	key := r.PathValue("key")
	project, err := s.LoadProject(r.Context(), s.Deps.Store.Pool, key)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	body := core.V2Body[patchProjectV2Input](r)
	covers, scoped, err := s.CallerProject(r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if scoped && len(body.DefaultRepository) > 0 {
		core.WriteError(w, r, apicode.ProjectScopeDeployment, fmt.Sprintf(
			"this request's credential names project %s, and a project's default_repository belongs to the deployment rather than to a project",
			covers))
		return
	}
	repo, repoNamed, err := core.ParseIssueRepo(body.DefaultRepository, "default_repository", apicode.InvalidProject)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if body.DefaultAssignee == nil && body.GatedSteps == nil && !repoNamed && body.ProvenSessions == nil {
		core.WriteError(w, r, apicode.InvalidProject, "a patch of a project names default_assignee, gated_steps, default_repository, proven_sessions or more than one of them")
		return
	}
	var actor model.Actor
	var ok bool
	if body.DefaultAssignee != nil || (body.ProvenSessions != nil && !*body.ProvenSessions) {
		actor, ok = s.settingsWriter(w, r, body.Actor)
	} else {
		actor, ok = s.RequireActor(w, r, body.Actor)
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

	tx, err := s.Begin(r.Context())
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(r.Context())
	if body.ProvenSessions != nil {
		if err := lockProvenSessions(r.Context(), tx, key); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	var events []model.Event
	if body.DefaultAssignee != nil {
		event, err := s.writeProjectDefaultAssignee(r.Context(), tx, actor, key, assignee)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		events = append(events, event)
	}
	if body.ProvenSessions != nil {
		event, err := s.writeProjectProvenSessions(r.Context(), tx, actor, &project, *body.ProvenSessions)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		if event != nil {
			events = append(events, *event)
		}
	}
	if body.GatedSteps != nil {
		event, err := s.writeProjectGatedSteps(r.Context(), tx, actor, &project, steps)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		if event != nil {
			events = append(events, *event)
		}
	}
	if repoNamed {
		_, event, err := s.writeProjectDefaultRepository(r.Context(), tx, actor, key, repo)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		if event != nil {
			events = append(events, *event)
		}
	}
	if err := tx.Commit(r.Context()); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.Publish(r.Context(), events...)
	if repoNamed {
		s.recordProjectRepository(r.Context(), repo)
	}
	patched, err := s.readProjectsV2(r, &key, 1, 0, body.DefaultAssignee != nil)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if len(patched) == 0 {
		s.WriteHandlerError(w, r, core.Errorf(apicode.ProjectNotFound, "project not found"))
		return
	}
	core.WriteJSON(w, http.StatusOK, patched[0])
}

func (s *server) requireProjectV2(w http.ResponseWriter, r *http.Request, key string) bool {
	if _, err := s.LoadProject(r.Context(), s.Deps.Store.Pool, key); err != nil {
		s.WriteHandlerError(w, r, err)
		return false
	}
	return true
}

func (s *server) getArchitectureTreeV2(w http.ResponseWriter, r *http.Request) {
	if !s.requireProjectV2(w, r, r.PathValue("key")) {
		return
	}
	s.getArchitectureTree(w, r)
}

type projectPlansV2Query struct {
	core.PageQuery `dispatch:"private"`
	From           *time.Time `query:"from"`
	To             *time.Time `query:"to"`
	PlannedOrRated bool       `query:"planned_or_rated"`
}

func (s *server) listProjectPlansV2(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	if !s.requireProjectV2(w, r, key) {
		return
	}
	query := core.V2Query[projectPlansV2Query](r)
	if query.From != nil && query.To != nil && !query.From.Before(*query.To) {
		core.WriteError(w, r, apicode.InvalidQuery, "from must be before to")
		return
	}
	finished, err := projectFinishedIssues(r.Context(), s.Deps.Store.Pool, key, workflowstore.Window{Since: query.From, Until: query.To}, workflowstore.PlansFilter{PlannedOrRated: query.PlannedOrRated})
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, core.PageOf(finished.Issues, query.PageQuery))
}

type architectureSourcesV2Query struct {
	core.PageQuery `dispatch:"private"`
}

func (s *server) listProjectArchitectureSourcesV2(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	if !s.requireProjectV2(w, r, key) {
		return
	}
	sources, err := querySources(r.Context(), s.Deps.Store.Pool, `where project_key = $1 order by id`, key)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, core.PageOf(sources, core.V2Query[architectureSourcesV2Query](r).PageQuery))
}

func (s *server) deleteArchitectureSourceV2(w http.ResponseWriter, r *http.Request) {
	if !s.requireProjectV2(w, r, r.PathValue("key")) {
		return
	}
	actor, ok := s.RequireActor(w, r, core.V2Body[core.ActorInput](r).Actor)
	if !ok {
		return
	}
	s.deleteArchitectureSourceAs(w, r, actor)
}

func (s *server) putArchitectureSourceV2(w http.ResponseWriter, r *http.Request) {
	if !s.requireProjectV2(w, r, r.PathValue("key")) {
		return
	}
	s.putArchitectureSourceFrom(w, r, core.V2Body[putArchitectureSourceInput](r), architectureSourceSaveChangesNothing)
}

func architectureSourceSaveChangesNothing(stored model.ArchitectureSource, input putArchitectureSourceInput) bool {
	return stored.Enabled &&
		apiform.ChangesNothing(input, putArchitectureSourceInput{Branch: stored.Branch, Actor: input.Actor}, apiform.NoSetterRecorded, "")
}

type architectureSyncV2Input struct {
	Repos []string `json:"repos"`
}

func (s *server) syncArchitectureV2(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	if !s.requireProjectV2(w, r, key) {
		return
	}
	repos := core.V2Body[architectureSyncV2Input](r).Repos
	if len(repos) == 0 {
		sources, ok := s.syncProjectSources(w, r)
		if !ok {
			return
		}
		core.WriteJSON(w, http.StatusOK, core.PageOf(sources, core.PageQuery{}))
		return
	}
	held, err := namedArchitectureSources(r.Context(), s.Deps.Store.Pool, key, repos)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	sources := make([]model.ArchitectureSource, 0, len(held))
	for _, source := range held {
		synced, err := s.Deps.Architecture.Sync(r.Context(), key, source.Repo)
		switch {
		case errors.Is(err, architecture.ErrNoSource):
			s.WriteHandlerError(w, r, sourceNotFoundError(key, source.Repo))
			return
		case err != nil && synced.Project == "":
			s.WriteHandlerError(w, r, err)
			return
		}
		sources = append(sources, shownSource(r.Context(), synced))
	}
	core.WriteJSON(w, http.StatusOK, core.PageOf(sources, core.PageQuery{}))
}

func projectSourcesRefusal(ctx context.Context, q core.Queryer, key string) error {
	var held bool
	if err := q.QueryRow(ctx, `select exists (select 1 from architecture_sources where project_key = $1)`, key).Scan(&held); err != nil {
		return fmt.Errorf("read whether %s holds an architecture source: %w", key, err)
	}
	if !held {
		return projectSourceMissingError(key)
	}
	return nil
}

func namedArchitectureSources(ctx context.Context, q core.Queryer, key string, repos []string) ([]model.ArchitectureSource, error) {
	named := make([]string, 0, len(repos))
	for _, raw := range repos {
		owner, name, err := core.ParseSourceRepo(raw)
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
		if !slices.ContainsFunc(held, func(source model.ArchitectureSource) bool { return source.Repo == repo }) {
			return nil, sourceNotFoundError(key, repo)
		}
	}
	return held, nil
}

type relatedSearchV2Query struct {
	Include []string `query:"include,comma" enum:"other_projects"`
}

func (s *server) postRelatedSearchV2(w http.ResponseWriter, r *http.Request) {
	if !s.requireProjectV2(w, r, r.PathValue("key")) {
		return
	}
	request := core.V2Body[core.RelatedRequest](r)
	if length := text.Units16(request.Title); length > contracts.IssueTitleMax {
		core.CapExceeded(w, r, "title", length, contracts.IssueTitleMax)
		return
	}
	s.answerRelated(w, r, request, slices.Contains(core.V2Query[relatedSearchV2Query](r).Include, "other_projects"))
}

type nearCopyChecksV2Query struct {
	core.PageQuery `dispatch:"private"`
	From           *time.Time `query:"from"`
	To             *time.Time `query:"to"`
}

const (
	nearCopyChecksV2PageQuery = `
select ` + core.NearCopyCheckColumns + `, null::text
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
	pool, err := s.ReadyPool()
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	key := r.PathValue("key")
	if !s.requireProjectV2(w, r, key) {
		return
	}
	query := core.V2Query[nearCopyChecksV2Query](r)
	if query.From != nil && query.To != nil && !query.From.Before(*query.To) {
		core.WriteError(w, r, apicode.InvalidQuery, "from must be before to")
		return
	}
	var total int
	if err := pool.QueryRow(r.Context(), nearCopyChecksV2CountQuery, key, query.From, query.To).Scan(&total); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	rows, err := pool.Query(r.Context(), nearCopyChecksV2PageQuery, key, query.From, query.To, query.Limit, query.Offset)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	checks, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (model.NearCopyCheck, error) {
		var check model.NearCopyCheck
		err := core.ScanNearCopyCheck(row, &check)
		return check, err
	})
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if err := core.ProjectNearCopyParents(r.Context(), pool, checks); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, core.NewPage(checks, total, query.PageQuery))
}

func (s *server) getNearCopyCheckV2(w http.ResponseWriter, r *http.Request) {
	pool, err := s.ReadyPool()
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	id := r.PathValue("id")
	err = pgx.ErrNoRows
	var check model.NearCopyCheck
	if _, parsed := uuid.Parse(id); parsed == nil {
		check, err = readNearCopyCheck(r.Context(), pool, id)
	}
	if errors.Is(err, pgx.ErrNoRows) {
		core.WriteError(w, r, apicode.NearCopyCheckNotFound, "no near-copy check has the id "+id)
		return
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, check)
}

type prioritiesV2Query struct {
	core.PageQuery `dispatch:"private"`
	Project        []string `query:"project"`
	Include        []string `query:"include,comma" enum:"fault_issues"`
}

type prioritiesV2 struct {
	core.Page[displaymodel.PriorityRow] `dispatch:"private"`
	WorkUnderNoPriority                 workUnderNoPriorityV2 `json:"work_under_no_priority"`
	PriorityWorkParked                  priorityWorkParkedV2  `json:"priority_work_parked"`
	Empty                               string                `json:"empty,omitempty"`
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
	query := core.V2Query[prioritiesV2Query](r)
	projects := make([]string, 0, len(query.Project))
	for _, project := range query.Project {
		if named := strings.TrimSpace(project); named != "" {
			projects = append(projects, named)
		}
	}
	withIssues := slices.Contains(query.Include, "fault_issues")
	summary := query.Limit == 0 && !withIssues
	accesslog.NotePrioritiesForm(r.Context(), accesslog.PrioritiesV2, accesslog.PrioritiesForm(summary))
	body, live, err := s.readPriorities(r.Context(), projects, summary)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	answer := prioritiesV2{
		Page:                core.NewPage[displaymodel.PriorityRow](nil, live, query.PageQuery),
		WorkUnderNoPriority: workUnderNoPriorityV2{Count: body.WorkUnderNoPriority.Count},
		PriorityWorkParked:  priorityWorkParkedV2{Count: body.PriorityWorkParked.Count},
		Empty:               body.Empty,
	}
	if query.Limit > 0 {
		answer.Page = core.PageOf(body.Priorities, query.PageQuery)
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
	core.WriteJSON(w, http.StatusOK, answer)
}

func (s *server) createPriorityV2(w http.ResponseWriter, r *http.Request) {
	s.createPriorityFrom(w, r, core.V2Body[createPriorityInput](r))
}

// refused with the same code by the store itself (refusePriorityWrite).
func (s *server) requirePriorityV2(w http.ResponseWriter, r *http.Request, id string) bool {
	_, held, err := prioritystore.Read(r.Context(), s.Deps.Store.Pool, id)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return false
	}
	if !held {
		core.WriteError(w, r, apicode.PriorityNotFound, fmt.Sprintf("no priority of the id %q", id))
	}
	return held
}

func (s *server) deletePriorityV2(w http.ResponseWriter, r *http.Request) {
	if !s.requirePriorityV2(w, r, r.PathValue("id")) {
		return
	}
	actor, ok := s.RequireActor(w, r, core.V2Body[core.ActorInput](r).Actor)
	if !ok {
		return
	}
	s.deletePriorityAs(w, r, actor)
}

func (s *server) patchPriorityV2(w http.ResponseWriter, r *http.Request) {
	if !s.requirePriorityV2(w, r, r.PathValue("id")) {
		return
	}
	s.patchPriorityFrom(w, r, core.V2Body[patchPriorityInput](r))
}

type priorityActsV2Query struct {
	core.PageQuery `dispatch:"private"`
	Sort           core.QuerySort `query:"sort" enum:"at" default:"-at"`
}

func (s *server) listPriorityActsV2(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !s.requirePriorityV2(w, r, id) {
		return
	}
	query := core.V2Query[priorityActsV2Query](r)
	acts, err := priorityActsOf(r.Context(), s.Deps.Store.Pool, id)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if !query.Sort.Descending {
		slices.Reverse(acts)
	}
	page := core.PageOf(acts, query.PageQuery)
	reader := s.ReadDisplayTrees(r.Context(), texttrees.Wanted(r))
	shapePriorityActs(reader, page.Items)
	reader.Resolve()
	core.WriteJSON(w, http.StatusOK, page)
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
	query := core.V2Query[relatedCheckStatsV2Query](r)
	projects := []string{}
	for _, project := range query.Project {
		project = strings.TrimSpace(project)
		if !core.ProjectKeyPattern.MatchString(project) {
			core.WriteError(w, r, apicode.InvalidProject, core.ProjectKeyProblem("project", project))
			return
		}
		if !slices.Contains(projects, project) {
			projects = append(projects, project)
		}
	}
	if query.From != nil && query.To != nil && !query.From.Before(*query.To) {
		core.WriteError(w, r, apicode.InvalidQuery, "from must be before to")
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
	if err := asks.ReportRelatedChecksUnchecked(r.Context(), s.Deps.Store.Pool, &report, core.SeenProjects(r.Context(), filter)); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, relatedCheckStatsV2{
		Project: projects, SourceKind: report.SourceKind, From: report.From, To: report.To,
		Total: report.Total, BySourceKind: report.BySourceKind, ByOutcome: report.ByOutcome, BySearch: report.BySearch,
		ByReason: report.ByReason, Completed: report.Completed, SkippedForTime: report.SkippedForTime,
		OtherProjectOffers: report.OtherProjectOffers, KeywordMS: report.KeywordMS, TotalMS: report.TotalMS,
	})
}
