package api

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asks"

	"github.com/sjawhar/envoy/internal/dispatch/docs"

	"github.com/sjawhar/envoy/internal/dispatch/model"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func taskTakeOwners(issue, teamIssue string) []store.Owner {
	owners := []store.Owner{store.IssueOwner(issue)}
	if teamIssue != "" && teamIssue != issue {
		owners = append(owners, store.IssueOwner(teamIssue))
	}
	return owners
}

var errTeamArchitectUnproven = core.Errorf(apicode.RunReportForbidden, "the take requires the executing team's proven current architect session")

func checkTakeTeamIssue(ctx context.Context, tx pgx.Tx, writer core.IssueWriter, issue, teamIssue string) error {
	if teamIssue == "" || teamIssue == issue {
		return nil
	}
	if core.LegionProjectOf(teamIssue) != writer.CallerProject {
		return core.Errorf(apicode.RunReportForbidden, "the executing daemon must name its own team's issue")
	}
	project, _, err := core.IssueProject(ctx, tx, teamIssue)
	if err == nil && project == "" {
		err = errTeamArchitectUnproven
	}
	return err
}

func taskSourceRepository(workflow *workflowstore.TaskWorkflow, task workflowstore.PlanTask) string {
	if task.Repository != "" {
		return task.Repository
	}
	if workflow.Repository != nil {
		return *workflow.Repository
	}
	return ""
}

func authorizeTaskTake(ctx context.Context, tx pgx.Tx, writer core.IssueWriter, workflow *workflowstore.TaskWorkflow, task workflowstore.PlanTask, input workflowstore.TaskTake, tookNativePlan *bool, requireArchitectSession bool) (workflowstore.TaskAuthority, error) {
	var authority workflowstore.TaskAuthority
	if input.TeamIssue == "" || input.TeamIssue == workflow.Issue {
		if !writer.ProvesProjectDaemon(workflow.Project) || slices.Contains(model.IssueStatusesParked, workflow.Status) || input.Capability != nil {
			return authority, errReportDaemon
		}
		if task.TaskKey() == workflowstore.PlanningTaskKey {
			return authority, core.RequireActiveTaskIssue(ctx, tx, workflow.Issue)
		}
		if held := workflow.Attempt(workflow.PlanCustody.Attempt); held != nil {
			if !held.Current || held.TeamProject != workflow.Project || held.TeamRun != input.TeamRun || held.TeamIssue != "" {
				return authority, core.Errorf(apicode.RunReportForbidden, "the local take requires the current plan team's run")
			}
			attempt, err := core.ActiveTaskTeamRun(ctx, tx, workflow.Issue, workflow.Project, input.TeamRun)
			if err != nil {
				return authority, err
			}
			authority.TeamIssue, authority.TeamPlanAttempt = workflow.Issue, attempt
		}
		if workflow.PlanCustody.Attempt == "" && workflow.PlanCustody.ReleaseID != "" {
			return authority, core.Errorf(apicode.RunReportForbidden, "take the released plan task before starting work for the local issue")
		}
		return authority, nil
	}
	if !writer.ProvesProjectDaemon(writer.CallerProject) {
		return authority, errReportDaemon
	}
	attempt, err := authorizedOutsideTeamPlan(ctx, tx, input, writer.CallerProject, requireArchitectSession)
	if err != nil {
		return authority, err
	}
	repository := taskSourceRepository(workflow, task)
	if input.Capability == nil || input.Capability.Role != task.Role || repository == "" || !strings.EqualFold(repository, input.Capability.Repository) {
		return authority, core.Errorf(apicode.RunReportForbidden, "the taking daemon must confirm access and tools for the source task's repository and role")
	}
	if task.TaskKey() == workflowstore.PlanningTaskKey &&
		workflow.PlanCustody.Attempt == "" && workflow.PlanCustody.ReleaseID == "" &&
		workflow.Open && slices.Contains(model.IssueStatusesInFlight, workflow.Status) {
		architect, _, err := core.RecordedTaskArchitect(ctx, tx, workflow.Issue)
		if err != nil {
			return authority, err
		}
		if architect != "" {
			return authority, core.Errorf(apicode.RunReportConflict, "the original source architect still holds its plan")
		}
	}
	if attempt == "" {
		attempt, err = takeNativeTeamPlan(ctx, tx, writer, input)
		if err != nil {
			return authority, err
		}
		*tookNativePlan = true
	}
	return workflowstore.TaskAuthority{TeamIssue: input.TeamIssue, TeamPlanAttempt: attempt, Capability: input.Capability}, nil
}

func (s *server) requiresOutsideTaskArchitectSession(r *http.Request) bool {
	if !s.Deps.AllowOmittedArchitectSession {
		return true
	}
	decoded, _ := core.DecodedV2(r)
	for key := range decoded.Members {
		if strings.EqualFold(key, "architect_session") {
			return true
		}
	}
	return false
}

func authorizedOutsideTeamPlan(ctx context.Context, tx pgx.Tx, input workflowstore.TaskTake, project string, requireArchitectSession bool) (string, error) {
	architect, err := core.CurrentTaskArchitect(ctx, tx, input.TeamIssue)
	if err != nil {
		return "", err
	}
	omitted := !requireArchitectSession && input.ArchitectSession == ""
	if architect == "" || !omitted && architect != input.ArchitectSession {
		return "", errTeamArchitectUnproven
	}
	attempt, err := core.ReadActiveTaskTeamRun(ctx, tx, input.TeamIssue, project, input.TeamRun)
	if err == nil && omitted && attempt == "" {
		return "", core.Errorf(apicode.RunReportForbidden, "the team run needs its own active issue's current plan grant")
	}
	return attempt, err
}

func takeNativeTeamPlan(ctx context.Context, tx pgx.Tx, writer core.IssueWriter, input workflowstore.TaskTake) (string, error) {
	if err := core.RequireActiveTaskIssue(ctx, tx, input.TeamIssue); err != nil {
		return "", err
	}
	team, err := workflowstore.ReadTaskWorkflow(core.TaskDependencyContext(ctx, writer.CallerProject), tx, input.TeamIssue)
	if err != nil {
		return "", err
	}
	slot, definition := team.MatchTask(workflowstore.PlanningTaskKey)
	if !writer.ProvesProjectDaemon(team.Project) || slot == nil || definition == nil || !slot.Ready {
		return "", core.Errorf(apicode.RunReportForbidden, "the team run needs its own active issue's current plan grant")
	}
	grant, changed, err := team.Take(ctx, tx, slot.Key, team.Project, workflowstore.TaskTake{
		TeamRun: input.TeamRun, RequestID: uuid.NewString(), ReadinessRevision: slot.ReadinessRevision,
	}, workflowstore.TaskAuthority{}, func() error {
		return requireTaskSourceApproval(ctx, tx, team, *definition)
	})
	if err != nil {
		return "", err
	}
	if !changed {
		return "", workflowstore.ErrTaskStale
	}
	return grant.Attempt, nil
}

func taskAttemptTeamCurrent(ctx context.Context, q store.Queryer, source string, attempt *workflowstore.TaskAttempt) error {
	issue, expected := attempt.TeamIssue, attempt.Authority.TeamPlanAttempt
	if issue == "" && attempt.TaskKey == workflowstore.PlanningTaskKey {
		issue, expected = source, attempt.ID
	}
	if issue == "" {
		return nil
	}
	current, err := core.ActiveTaskTeamRun(ctx, q, issue, attempt.TeamProject, attempt.TeamRun)
	var refusal *apicode.Refused
	if errors.As(err, &refusal) || err == nil && current != expected {
		return core.ErrReportStale
	}
	return err
}

func applyTaskApprovalReadiness(ctx context.Context, tx pgx.Tx, workflow *workflowstore.TaskWorkflow) error {
	var source *taskSourceApproval
	for i := range workflow.Tasks {
		slot := &workflow.Tasks[i]
		task := workflow.PlanTask(slot.ID)
		attempt := workflow.Attempt(slot.Attempt)
		launchNeedsApproval := slot.LaunchReady && attempt != nil && workflowstore.PlanTask(attempt.Definition).RequiresSourceApproval() &&
			!hasBoundTaskSession(attempt, 0)
		if !launchNeedsApproval && (!slot.Ready || task == nil || !task.RequiresSourceApproval()) {
			continue
		}
		if source == nil {
			var err error
			source, err = readTaskSourceApproval(ctx, tx, workflow)
			if err != nil {
				return err
			}
		}
		if err := source.require(ctx, tx, slot.ID); err != nil {
			var refusal *apicode.Refused
			if !errors.As(err, &refusal) {
				return err
			}
			if task != nil && task.RequiresSourceApproval() {
				slot.Ready = false
			}
			if launchNeedsApproval {
				slot.LaunchReady = false
			}
		}
	}
	return nil
}

func requireTaskSourceApproval(ctx context.Context, tx pgx.Tx, workflow *workflowstore.TaskWorkflow, task workflowstore.PlanTask) error {
	if !task.RequiresSourceApproval() {
		return nil
	}
	source, err := readTaskSourceApproval(ctx, tx, workflow)
	if err != nil {
		return err
	}
	return source.require(ctx, tx, task.ID)
}

func hasBoundTaskSession(attempt *workflowstore.TaskAttempt, number int64) bool {
	latest := attempt.LatestLaunch()
	return latest != nil && !latest.Retired && latest.Session != "" && (number == 0 || latest.Number == number)
}

type taskApprovalDocument struct {
	artifact string
	version  int
}

type taskSourceApproval struct {
	issue        string
	gates        map[string]string
	cited        map[string][]text.Ref
	artifacts    map[string]string
	approved     map[taskApprovalDocument]core.TaskApprovalBasis
	requirements map[taskApprovalDocument]map[string]bool
}

func readTaskSourceApproval(ctx context.Context, tx pgx.Tx, workflow *workflowstore.TaskWorkflow) (*taskSourceApproval, error) {
	issue := workflow.Issue
	record, err := core.ReadDesignGateRecord(ctx, tx, issue)
	if err != nil {
		return nil, err
	}
	gates, err := core.ConfiguredTaskApprovalDocuments(ctx, tx, issue)
	if err != nil {
		return nil, err
	}
	maps.Copy(gates, core.PublishedTaskApprovalDocuments(record.Gates))
	source := &taskSourceApproval{
		issue: issue, gates: gates,
		artifacts:    make(map[string]string),
		approved:     make(map[taskApprovalDocument]core.TaskApprovalBasis),
		requirements: make(map[taskApprovalDocument]map[string]bool),
	}
	if _, required := gates[model.GatedStepSpec]; required && workflow.Plan != nil && workflow.Plan.Document != nil {
		source.cited, err = core.ReadTaskSpecCitations(ctx, tx, *workflow.Plan.Document)
	}
	return source, err
}

func (source *taskSourceApproval) require(ctx context.Context, tx pgx.Tx, task string) error {
	for _, step := range model.GatedStepsKnown {
		artifact, required := source.gates[step]
		if !required {
			continue
		}
		var citations []text.Ref
		if step == model.GatedStepSpec {
			citations = source.cited[task]
		}
		approved, err := source.documentApproved(ctx, tx, artifact, citations)
		if err != nil {
			return err
		}
		if !approved {
			return core.Errorf(apicode.RunReportConflict, "the original source still needs its %s approval", step)
		}
	}
	return nil
}

func (source *taskSourceApproval) documentApproved(ctx context.Context, tx pgx.Tx, artifact string, citations []text.Ref) (bool, error) {
	citesGate := false
	for _, ref := range citations {
		if ref.IssueKey != source.issue {
			return false, nil
		}
		named, err := source.citedArtifact(ctx, tx, ref.ID)
		if err != nil || named == "" {
			return false, err
		}
		citesGate = citesGate || named == artifact
		basis, err := source.documentApproval(ctx, tx, named, ref.Pin)
		if err != nil || !basis.Approved {
			return false, err
		}
		terms, err := source.approvedRequirements(ctx, tx, taskApprovalDocument{artifact: named, version: basis.Version})
		if err != nil || !terms[ref.Block] {
			return false, err
		}
	}
	if citesGate {
		return true, nil
	}
	basis, err := source.documentApproval(ctx, tx, artifact, 0)
	return basis.Approved, err
}

func (source *taskSourceApproval) citedArtifact(ctx context.Context, q store.Queryer, slug string) (string, error) {
	if id, read := source.artifacts[slug]; read {
		return id, nil
	}
	var id string
	err := q.QueryRow(ctx, `select id::text from artifacts where issue_key = $1 and ref_key = $2`,
		source.issue, source.issue+"/"+slug).Scan(&id)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return "", err
	}
	source.artifacts[slug] = id
	return id, nil
}

func (source *taskSourceApproval) documentApproval(ctx context.Context, tx pgx.Tx, artifact string, pin int) (core.TaskApprovalBasis, error) {
	document := taskApprovalDocument{artifact: artifact, version: pin}
	if basis, read := source.approved[document]; read {
		return basis, nil
	}
	basis, err := sourceTaskDocumentApproval(ctx, tx, source.issue, artifact, pin)
	if err == nil {
		source.approved[document] = basis
	}
	return basis, err
}

func (source *taskSourceApproval) approvedRequirements(ctx context.Context, q store.Queryer, document taskApprovalDocument) (map[string]bool, error) {
	if terms, read := source.requirements[document]; read {
		return terms, nil
	}
	_, stored, err := versions.Version(ctx, q, document.artifact, document.version)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	_, blocks, err := docs.VersionBlocks(stored)
	if err != nil {
		return nil, err
	}
	terms := make(map[string]bool)
	for _, block := range blocks {
		if block.Type == "requirement" {
			terms[block.ID] = true
		}
	}
	source.requirements[document] = terms
	return terms, nil
}

func sourceTaskDocumentApproval(ctx context.Context, tx pgx.Tx, issue, artifact string, pin int) (core.TaskApprovalBasis, error) {
	var eligible bool
	if err := tx.QueryRow(ctx, `select exists (select 1 from artifacts a where a.issue_key = $1
		and a.id::text = $2 and a.kind = 'doc'
		and not exists (select 1 from artifact_retirements r where r.artifact_id = a.id)
		and not exists (select 1 from artifact_deletions d where d.artifact_id = a.id and d.deleted_at is not null))`,
		issue, artifact).Scan(&eligible); err != nil || !eligible {
		return core.TaskApprovalBasis{}, err
	}
	if pin > 0 {
		return core.ReadExactTaskApprovalBasis(ctx, tx, artifact, pin)
	}
	basis, err := core.ReadTaskApprovalBasis(ctx, tx, artifact)
	if err != nil || !basis.Approved {
		return basis, err
	}
	request, err := asks.OpenRequestUnchecked(ctx, tx, artifact)
	if err != nil || request == nil {
		return basis, err
	}
	document := request.Approval.Document(artifact)
	basis.Approved = document == nil || document.RequestedVersion <= basis.Version
	return basis, nil
}

func taskApprovalRequestChanged(ctx context.Context, tx pgx.Tx, previous, current []model.AskApprovalDocument) error {
	for _, document := range current {
		if slices.ContainsFunc(previous, func(before model.AskApprovalDocument) bool {
			return before.ArtifactID == document.ArtifactID && before.RequestedVersion == document.RequestedVersion
		}) {
			continue
		}
		basis, err := core.ReadTaskApprovalBasis(ctx, tx, document.ArtifactID)
		if err != nil {
			return err
		}
		if document.RequestedVersion > basis.Version {
			if err := core.AdvanceTaskApprovalBasis(ctx, tx, document.ArtifactID, core.TaskApprovalReadinessChange{Standing: true}); err != nil {
				return err
			}
		}
	}
	return nil
}

func judgeTaskSpecCitations(ctx context.Context, q core.Queryer, approved model.Artifact) (*core.RuleAtCall, error) {
	if approved.IssueKey == nil {
		return nil, nil
	}
	plan, err := workflowstore.NewestPlan(ctx, q, *approved.IssueKey)
	if err != nil || !plan.TaskForm() || plan.Document == nil {
		return nil, err
	}
	if _, err = core.ReadTaskSpecCitations(ctx, q, *plan.Document); err == nil {
		return nil, nil
	}
	code, unreadable := docs.RefusalCode(err)
	var refusal *apicode.Refused
	if errors.As(err, &refusal) {
		code, unreadable = refusal.Code, true
	}
	if !unreadable {
		return nil, err
	}
	return core.RuleAtCallOf(code, "an approval that changes which tasks of the issue are ready reads the requirements that its selected plan names, "+
		"and this build of Dispatch cannot read them"), nil
}
