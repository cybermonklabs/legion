package api

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func taskTakeOwners(issue, teamIssue string) []store.Owner {
	owners := []store.Owner{store.IssueOwner(issue)}
	if teamIssue != "" && teamIssue != issue {
		owners = append(owners, store.IssueOwner(teamIssue))
	}
	return owners
}

func taskDependencyContext(ctx context.Context, callerProject string) context.Context {
	seen := referenceSeen(ctx)
	return workflowstore.WithDependencyVisibility(ctx, func(project string, private bool) bool {
		return seen(project) && (!private || callerProject == "" || callerProject == project)
	})
}

func taskRunAuthority(ctx context.Context, q store.Queryer, issue, run string) (project, teamIssue string, err error) {
	err = q.QueryRow(ctx, `select team_project, coalesce(task->>'team_issue', '')
		from workflow_task_attempts where issue_key = $1 and id = $2`, issue, run).Scan(&project, &teamIssue)
	if errors.Is(err, pgx.ErrNoRows) {
		err = nil
	}
	return
}

func taskSourceScope(ctx context.Context, q queryer, writer issueWriter, issue string) error {
	project, private, err := issueProject(ctx, q, issue)
	if err != nil {
		return err
	}
	if private && writer.callerProject != "" && writer.callerProject != project {
		return outsideProjectScopeError(writer.callerProject)
	}
	return nil
}

func currentTaskArchitect(ctx context.Context, q store.Queryer, issue string) (string, error) {
	var session string
	var proven bool
	err := q.QueryRow(ctx, `select session, daemon_proven from issue_role_session_holders
		where issue_key = $1 and role = 'architect'
		order by works_step desc, recorded_at desc, session collate "C" desc limit 1`, issue).Scan(&session, &proven)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && !proven {
		return "", nil
	}
	return session, err
}

func activeTaskTeamRun(ctx context.Context, q store.Queryer, issue, project, run string) (string, error) {
	var attempt string
	err := q.QueryRow(ctx, `select a.id::text
		from issues i join workflow_task_slots slot on slot.issue_key = i.key and slot.task_key = $4
		join workflow_task_attempts a on a.issue_key = i.key and a.id = slot.attempt
		where i.key = $1 and i.project_key = $2 and a.team_project = $2 and a.team_run = $3
			and coalesce(a.task->>'team_issue', i.key) = i.key
			and i.closed_at is null and i.status = any($5::text[])
			and exists (select 1 from unnest(i.labels) label where lower(label) = 'legion')
			and slot.closed_at is null and not slot.cancelled`, issue, project, run,
		workflowstore.PlanningTaskKey, model.IssueStatusesInFlight).Scan(&attempt)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", errorf(apicode.RunReportForbidden, "the team run needs its own active issue's current plan grant")
	}
	if err != nil {
		return "", err
	}
	architect, err := currentTaskArchitect(ctx, q, issue)
	if err == nil && architect == "" {
		err = errorf(apicode.RunReportForbidden, "the taking team needs a proven current architect")
	}
	return attempt, err
}

func requireActiveTaskIssue(ctx context.Context, q store.Queryer, issue string) error {
	var active bool
	if err := q.QueryRow(ctx, `select closed_at is null and status = any($2::text[])
		and exists (select 1 from unnest(labels) label where lower(label) = 'legion') from issues where key = $1`,
		issue, model.IssueStatusesInFlight).Scan(&active); err != nil {
		return err
	}
	if !active {
		return errorf(apicode.RunReportForbidden, "the local team needs an active Legion issue")
	}
	architect, err := currentTaskArchitect(ctx, q, issue)
	if err == nil && architect == "" {
		err = errorf(apicode.RunReportForbidden, "the taking team needs a proven current architect")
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

func authorizeTaskTake(ctx context.Context, q store.Queryer, writer issueWriter, workflow *workflowstore.TaskWorkflow, task workflowstore.PlanTask, input workflowstore.TaskTake) (workflowstore.TaskAuthority, error) {
	var authority workflowstore.TaskAuthority
	if input.TeamIssue == "" || input.TeamIssue == workflow.Issue {
		if !writer.provesProjectDaemon(workflow.Project) || slices.Contains(model.IssueStatusesParked, workflow.Status) || input.Capability != nil {
			return authority, errReportDaemon
		}
		if task.TaskKey() == workflowstore.PlanningTaskKey {
			return authority, requireActiveTaskIssue(ctx, q, workflow.Issue)
		}
		if held := workflow.Attempt(workflow.PlanCustody.Attempt); held != nil {
			if !held.Current || held.TeamProject != workflow.Project || held.TeamRun != input.TeamRun || held.TeamIssue != "" {
				return authority, errorf(apicode.RunReportForbidden, "the local take requires the current plan team's run")
			}
			attempt, err := activeTaskTeamRun(ctx, q, workflow.Issue, workflow.Project, input.TeamRun)
			if err != nil {
				return authority, err
			}
			authority.TeamIssue, authority.TeamPlanAttempt = workflow.Issue, attempt
		}
		if workflow.PlanCustody.Attempt == "" && workflow.PlanCustody.ReleaseID != "" {
			return authority, errorf(apicode.RunReportForbidden, "take the released plan task before starting work for the local issue")
		}
		return authority, nil
	}
	if !writer.provesProjectDaemon(writer.callerProject) {
		return authority, errReportDaemon
	}
	repository := taskSourceRepository(workflow, task)
	if input.Capability == nil || input.Capability.Role != task.Role || repository == "" || !strings.EqualFold(repository, input.Capability.Repository) {
		return authority, errorf(apicode.RunReportForbidden, "the taking daemon must confirm access and tools for the source task's repository and role")
	}
	attempt, err := activeTaskTeamRun(ctx, q, input.TeamIssue, writer.callerProject, input.TeamRun)
	if err != nil {
		return authority, err
	}
	if task.TaskKey() == workflowstore.PlanningTaskKey &&
		workflow.PlanCustody.Attempt == "" && workflow.PlanCustody.ReleaseID == "" &&
		workflow.Open && slices.Contains(model.IssueStatusesInFlight, workflow.Status) {
		architect, err := currentTaskArchitect(ctx, q, workflow.Issue)
		if err != nil {
			return authority, err
		}
		if architect != "" {
			return authority, errorf(apicode.RunReportConflict, "the original source architect %s still holds its plan", architect)
		}
	}
	return workflowstore.TaskAuthority{TeamIssue: input.TeamIssue, TeamPlanAttempt: attempt, Capability: input.Capability}, nil
}

func taskAttemptTeamCurrent(ctx context.Context, q store.Queryer, source string, attempt *workflowstore.TaskAttempt) error {
	issue, expected := attempt.TeamIssue, attempt.Authority.TeamPlanAttempt
	if issue == "" && attempt.TaskKey == workflowstore.PlanningTaskKey {
		issue, expected = source, attempt.ID
	}
	if issue == "" {
		return nil
	}
	current, err := activeTaskTeamRun(ctx, q, issue, attempt.TeamProject, attempt.TeamRun)
	var refusal *apiError
	if errors.As(err, &refusal) || err == nil && current != expected {
		return errReportStale
	}
	return err
}

func applyTaskApprovalReadiness(ctx context.Context, tx pgx.Tx, workflow *workflowstore.TaskWorkflow) error {
	checked, held := false, false
	for i := range workflow.Tasks {
		slot := &workflow.Tasks[i]
		task := workflow.PlanTask(slot.ID)
		if !slot.Ready || task == nil || !task.RequiresSourceApproval() {
			continue
		}
		if !checked {
			err := requireTaskSourceApproval(ctx, tx, workflow.Issue, *task)
			var refusal *apiError
			held = errors.As(err, &refusal)
			if err != nil && !held {
				return err
			}
			checked = true
		}
		slot.Ready = !held
	}
	return nil
}

func requireTaskSourceApproval(ctx context.Context, tx pgx.Tx, issue string, task workflowstore.PlanTask) error {
	if !task.RequiresSourceApproval() {
		return nil
	}
	record, err := readDesignGateRecord(ctx, tx, issue)
	if err != nil {
		return err
	}
	gates, err := configuredTaskApprovalDocuments(ctx, tx, issue)
	if err != nil {
		return err
	}
	maps.Copy(gates, publishedTaskApprovalDocuments(record.gates))
	for _, step := range model.GatedStepsKnown {
		artifact, required := gates[step]
		if !required {
			continue
		}
		approved, err := sourceTaskDocumentApproved(ctx, tx, issue, artifact)
		if err != nil {
			return err
		}
		if !approved {
			return errorf(apicode.RunReportConflict, "the original source still needs its %s approval", step)
		}
	}
	return nil
}

func publishedTaskApprovalDocuments(gates []issueDesignGate) map[string]string {
	documents := make(map[string]string, len(gates))
	for _, gate := range gates {
		if gate.Holds == nil || *gate.Holds {
			documents[gate.Step] = gate.ArtifactID
		}
	}
	return documents
}

func taskApprovalGateScopeChanged(ctx context.Context, q store.Queryer, issue string, before, after []issueDesignGate) (bool, error) {
	previous, current := publishedTaskApprovalDocuments(before), publishedTaskApprovalDocuments(after)
	if maps.Equal(previous, current) {
		return false, nil
	}
	configured, err := configuredTaskApprovalDocuments(ctx, q, issue)
	if err != nil {
		return false, err
	}
	effectiveBefore := maps.Clone(configured)
	maps.Copy(effectiveBefore, previous)
	maps.Copy(configured, current)
	return !maps.Equal(effectiveBefore, configured), nil
}

func configuredTaskApprovalDocuments(ctx context.Context, q store.Queryer, issue string) (map[string]string, error) {
	rows, err := q.Query(ctx, inboxsql.GateArtifactsTerms+`
		select required.step, coalesce((select d.id::text from gate_artifacts d where d.key = i.key
			and case when required.step = $2 then d.is_primary else d.is_verification end
			order by d.id limit 1), '')
		from gate_issues i, unnest(i.steps) required(step)`, []string{issue}, model.GatedStepSpec)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	gates := make(map[string]string)
	for rows.Next() {
		var step, artifact string
		if err := rows.Scan(&step, &artifact); err != nil {
			return nil, err
		}
		gates[step] = artifact
	}
	return gates, rows.Err()
}

type taskApprovalBasis struct {
	version  int
	approved bool
}

func readTaskApprovalBasis(ctx context.Context, q store.Queryer, artifact string) (taskApprovalBasis, error) {
	var basis taskApprovalBasis
	// A review of an unrequested draft can supersede a review only on that same version.
	err := q.QueryRow(ctx, `with authorized as (
		select id, version, state, ask_id, event_seq, created_at from artifact_reviews
		where artifact_id = $1 and `+docs.DesignReviewAuthoritySQL+`
	)
	select version, state = 'approved' from authorized artifact_reviews
	where version in (
		select review.version from authorized review
		where review.state = 'approved' or exists (
			select 1 from asks a, jsonb_array_elements(a.approval->'documents') d
			where a.id = review.ask_id and d->>'artifact_id' = $1::uuid::text
				and d->>'requested_version' = review.version::text
		)
	)
	order by version desc, `+docs.ReviewOrder+` limit 1`, artifact).Scan(&basis.version, &basis.approved)
	if errors.Is(err, pgx.ErrNoRows) {
		return taskApprovalBasis{}, nil
	}
	return basis, err
}

func sourceTaskDocumentApproved(ctx context.Context, tx pgx.Tx, issue, artifact string) (bool, error) {
	var eligible bool
	if err := tx.QueryRow(ctx, `select exists (select 1 from artifacts a where a.issue_key = $1
		and a.id::text = $2 and a.kind = 'doc'
		and not exists (select 1 from artifact_retirements r where r.artifact_id = a.id)
		and not exists (select 1 from artifact_deletions d where d.artifact_id = a.id and d.deleted_at is not null))`,
		issue, artifact).Scan(&eligible); err != nil || !eligible {
		return false, err
	}
	basis, err := readTaskApprovalBasis(ctx, tx, artifact)
	if err != nil || !basis.approved {
		return false, err
	}
	request, err := docs.OpenApprovalAsk(ctx, tx, artifact)
	if err != nil || request == nil {
		return err == nil, err
	}
	document := request.Approval.Document(artifact)
	return document == nil || document.RequestedVersion <= basis.version, nil
}

func taskApprovalReviewChanged(ctx context.Context, tx pgx.Tx, artifact string, version int, state string, requested bool) error {
	basis, err := readTaskApprovalBasis(ctx, tx, artifact)
	if err != nil || version < basis.version {
		return err
	}
	switch state {
	case "approved":
		if basis.approved && version == basis.version {
			return nil
		}
	case "changes_requested":
		if !(version == basis.version && basis.approved || version > basis.version && requested) {
			return nil
		}
	}
	return advanceTaskApprovalBasis(ctx, tx, artifact)
}

func taskApprovalRequestChanged(ctx context.Context, tx pgx.Tx, previous, current []model.AskApprovalDocument) error {
	for _, document := range current {
		if slices.ContainsFunc(previous, func(before model.AskApprovalDocument) bool {
			return before.ArtifactID == document.ArtifactID && before.RequestedVersion == document.RequestedVersion
		}) {
			continue
		}
		basis, err := readTaskApprovalBasis(ctx, tx, document.ArtifactID)
		if err != nil {
			return err
		}
		if document.RequestedVersion > basis.version {
			if err := advanceTaskApprovalBasis(ctx, tx, document.ArtifactID); err != nil {
				return err
			}
		}
	}
	return nil
}

func advanceTaskApprovalBasis(ctx context.Context, tx pgx.Tx, artifact string) error {
	var issue string
	err := tx.QueryRow(ctx, `select coalesce(issue_key, '') from artifacts where id = $1 and kind = 'doc'`,
		artifact).Scan(&issue)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil || issue == "" {
		return err
	}
	plan, err := workflowstore.NewestPlan(ctx, tx, issue)
	if err != nil || !plan.TaskForm() {
		return err
	}
	configured, err := configuredTaskApprovalDocuments(ctx, tx, issue)
	if err != nil {
		return err
	}
	published, available, err := tryTaskApprovalDocuments(ctx, tx, issue)
	if err != nil {
		return err
	}
	// Keep the approval write independent of the gate-list read while fencing old readiness when its scope is unknown.
	if !available {
		return workflowstore.TaskDesignReadinessChanged(ctx, tx, issue)
	}
	maps.Copy(configured, published)
	for _, id := range configured {
		if id == artifact {
			return workflowstore.TaskDesignReadinessChanged(ctx, tx, issue)
		}
	}
	return nil
}

func tryTaskApprovalDocuments(ctx context.Context, tx pgx.Tx, issue string) (map[string]string, bool, error) {
	probe, err := tx.Begin(ctx)
	if err != nil {
		return nil, false, err
	}
	var documents map[string]string
	if _, err = probe.Exec(ctx, `lock table design_gates in access share mode nowait`); err == nil {
		err = probe.QueryRow(ctx, `select coalesce(jsonb_object_agg(step, artifact_id), '{}'::jsonb)
			from design_gates where issue = $1 and step = any($2::text[]) and holds is distinct from false`,
			issue, model.GatedStepsKnown).Scan(&documents)
	}
	if rollbackErr := probe.Rollback(ctx); rollbackErr != nil {
		return nil, false, errors.Join(err, rollbackErr)
	}
	return documents, err == nil, nil
}

type taskPlanHolder struct {
	Attempt         string
	TeamIssue       string
	TeamProject     string
	TeamRun         string
	TeamPlanAttempt string
	Current         bool
	Recorded        bool
}

func readTaskPlanHolder(ctx context.Context, q store.Queryer, issue string) (taskPlanHolder, error) {
	var held taskPlanHolder
	err := q.QueryRow(ctx, `select coalesce(a.id::text, ''), coalesce(a.task->>'team_issue', s.issue_key),
		coalesce(a.team_project, ''), coalesce(a.team_run::text, ''), coalesce(a.task->>'team_plan_attempt', ''),
		(s.closed_at is null and not s.cancelled and a.id is not null)
		from workflow_task_slots s left join workflow_task_attempts a on a.issue_key = s.issue_key and a.id = s.attempt
		where s.issue_key = $1 and s.task_key = $2`, issue, workflowstore.PlanningTaskKey).
		Scan(&held.Attempt, &held.TeamIssue, &held.TeamProject, &held.TeamRun, &held.TeamPlanAttempt, &held.Current)
	if errors.Is(err, pgx.ErrNoRows) {
		return taskPlanHolder{}, nil
	}
	held.Recorded = err == nil
	return held, err
}

func taskPlanHasCustody(ctx context.Context, q store.Queryer, issue string) (bool, error) {
	held, err := readTaskPlanHolder(ctx, q, issue)
	return held.Recorded, err
}

func requireTaskPlanWrite(ctx context.Context, q queryer, writer issueWriter, issue, project, planAttempt string) error {
	return requireTaskPlanSelection(ctx, q, writer, issue, project, planAttempt, "")
}

func requireTaskPlanSelection(ctx context.Context, q queryer, writer issueWriter, issue, project, planAttempt, architectSession string) error {
	if err := taskSourceScope(ctx, q, writer, issue); err != nil {
		return err
	}
	held, err := readTaskPlanHolder(ctx, q, issue)
	if err != nil {
		return err
	}
	if !held.Recorded {
		if planAttempt == "" && writer.provesProjectDaemon(project) {
			return nil
		}
		return errorf(apicode.RunReportForbidden, "take the issue's plan task before writing its plan")
	}
	if !held.Current || planAttempt != "" && planAttempt != held.Attempt {
		return errReportStale
	}
	if held.TeamIssue != issue {
		attempt, err := activeTaskTeamRun(ctx, q, held.TeamIssue, held.TeamProject, held.TeamRun)
		if err != nil {
			return err
		}
		if attempt != held.TeamPlanAttempt {
			return errReportStale
		}
	} else if err := requireActiveTaskIssue(ctx, q, issue); err != nil {
		return err
	}
	architect, err := currentTaskArchitect(ctx, q, held.TeamIssue)
	if err != nil {
		return err
	}
	if architect == "" {
		return errorf(apicode.RunReportForbidden, "the plan holder needs its proven current architect")
	}
	if planAttempt != "" && architectSession == architect && writer.provesProjectDaemon(held.TeamProject) {
		return nil
	}
	if writer.caller.ID == architect && writer.caller.Proven && credentialProvesSession(writer.caller) &&
		writer.credential != nil && writer.credential.Session == architect && writer.callerProject == held.TeamProject {
		return nil
	}
	return errorf(apicode.RunReportForbidden, "only the plan holder's current architect can write the plan")
}
