package api

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchbody/lineending"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"github.com/sjawhar/envoy/internal/legionclaim"
)

type stepIdentityInput struct {
	Actor      *model.Actor `json:"actor"`
	Task       *string      `json:"task"`
	Step       *int         `json:"step"`
	Kind       *string      `json:"kind" enum:"step,retro,merge"`
	Role       *string      `json:"role"`
	Type       *string      `json:"type"`
	Agent      *string      `json:"agent"`
	Generation *int64       `json:"generation"`
}

func (input stepIdentityInput) identityWrite() workflowstore.StepWrite {
	return workflowstore.StepWrite{
		Task: input.Task, Kind: input.Kind, Role: input.Role, Type: input.Type, Agent: input.Agent,
		Generation: input.Generation, Place: input.Step,
	}
}

type stepRecordInput struct {
	stepIdentityInput
	Session     *string            `json:"session"`
	Model       *string            `json:"model"`
	SetModel    *string            `json:"set_model"`
	Profile     *string            `json:"profile"`
	Answers     *[]stepAnswerInput `json:"answers"`
	StartedAt   *time.Time         `json:"started_at"`
	EndedAt     *time.Time         `json:"ended_at"`
	Result      *string            `json:"result" enum:"passed,failed,stopped"`
	ReturnedTo  *int               `json:"returned_to"`
	Report      *string            `json:"report"`
	Repo        *string            `json:"repo"`
	PullRequest *int               `json:"pull_request"`
}

type stepWriteInput struct {
	stepRecordInput
	EndCommit    *string `json:"end_commit"`
	StartOrdinal *int64  `json:"start_ordinal" minimum:"1"`
}

type stepAnswerInput struct {
	Model string `json:"model" required:"true"`
	Calls int64  `json:"calls" required:"true"`
}

func (input stepRecordInput) write() workflowstore.StepWrite {
	write := input.identityWrite()
	write.Session, write.Model, write.SetModel, write.Profile = input.Session, input.Model, input.SetModel, input.Profile
	write.Result, write.Report, write.ReturnedTo = input.Result, input.Report, input.ReturnedTo
	write.StartedAt, write.EndedAt = input.StartedAt, input.EndedAt
	if input.Answers != nil {
		answers := make([]workflowstore.StepAnswer, len(*input.Answers))
		for index, answer := range *input.Answers {
			answers[index] = workflowstore.StepAnswer(answer)
		}
		write.Answers = &answers
	}
	if repo := deref(input.Repo); repo != "" || input.PullRequest != nil {
		pulled := workflowstore.StepPullRequest{Repo: repo}
		if input.PullRequest != nil {
			pulled.Number = *input.PullRequest
		}
		write.PullRequest = &pulled
	}
	return write
}

type stepRatingInput struct {
	stepRecordInput
	Rating       *int    `json:"rating" required:"true"`
	RatingReason *string `json:"rating_reason" required:"true"`
}

type stepExperimentInput struct {
	stepRecordInput
	Experiment *string `json:"experiment" required:"true"`
	Variant    *string `json:"variant" required:"true"`
}

type stepCommitsInput struct {
	stepIdentityInput
	StartCommit *string `json:"start_commit"`
	EndCommit   *string `json:"end_commit"`
	FixCheck    *string `json:"fix_check"`
}

func (s *server) putIssueStep(w http.ResponseWriter, r *http.Request) {
	var input stepWriteInput
	if err := decodeJSON(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.putIssueStepFrom(w, r, input, apicode.StepInput, nil)
}

func (s *server) putIssueStepFrom(w http.ResponseWriter, r *http.Request, input stepWriteInput, unmade apicode.Code, unchanged func(workflowstore.StepRead) bool) {
	actor, assignee, ok := s.stepWriter(w, r, input.Actor)
	if !ok {
		return
	}
	write := input.write()
	write.StartOrdinal = input.StartOrdinal
	if assignee {
		write.EndCommit = input.EndCommit
	}
	s.writeIssueStep(w, r, write, actor, r.PathValue("key"), assignee, unmade, unchanged)
}

func (s *server) putIssueStepRating(w http.ResponseWriter, r *http.Request) {
	var input stepRatingInput
	if err := decodeJSON(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.putIssueStepRatingFrom(w, r, input, apicode.StepInput, nil)
}

func (s *server) putIssueStepRatingFrom(w http.ResponseWriter, r *http.Request, input stepRatingInput, unmade apicode.Code, unchanged func(workflowstore.StepRead) bool) {
	actor, ok := s.requireActor(w, r, input.Actor)
	if !ok {
		return
	}
	key := r.PathValue("key")
	if input.Rating == nil {
		writeError(w, r, apicode.StepInput, fmt.Sprintf(
			"rating is required: the rating route writes a retro's rating, %d to %d, with its rating_reason", contracts.PlanRatingLeast, contracts.PlanRatingMost))
		return
	}
	write := input.write()
	write.Rating = &workflowstore.StepRating{Rating: *input.Rating}
	if input.RatingReason != nil {
		write.Rating.Reason = lineending.ToLF(*input.RatingReason)
	}
	s.writeIssueStep(w, r, write, actor, key, false, unmade, unchanged)
}

func (s *server) putIssueStepExperiment(w http.ResponseWriter, r *http.Request) {
	var input stepExperimentInput
	if err := decodeJSON(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.putIssueStepExperimentFrom(w, r, input, apicode.StepInput, nil)
}

func (s *server) putIssueStepExperimentFrom(w http.ResponseWriter, r *http.Request, input stepExperimentInput, unmade apicode.Code, unchanged func(workflowstore.StepRead) bool) {
	actor, ok := s.requireActor(w, r, input.Actor)
	if !ok {
		return
	}
	key := r.PathValue("key")
	if input.Experiment == nil && input.Variant == nil {
		writeError(w, r, apicode.StepInput,
			"experiment and variant are required: the experiment route writes the experiment and the variant of the run's issue")
		return
	}
	write := input.write()
	write.Experiment = &workflowstore.StepExperiment{}
	if input.Experiment != nil {
		write.Experiment.Experiment = *input.Experiment
	}
	if input.Variant != nil {
		write.Experiment.Variant = *input.Variant
	}
	s.writeIssueStep(w, r, write, actor, key, false, unmade, unchanged)
}

func (s *server) putIssueStepCommits(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	if !s.requireIssueV2(w, r, key) {
		return
	}
	input := v2Body[stepCommitsInput](r)
	actor, assignee, ok := s.stepWriter(w, r, input.Actor)
	if !ok {
		return
	}
	if input.FixCheck != nil {
		warnOfALoneCR(r, "fix_check", *input.FixCheck)
	}
	write := input.identityWrite()
	write.StartCommit, write.EndCommit, write.FixCheck = input.StartCommit, input.EndCommit, input.FixCheck
	unchanged := func(stored workflowstore.StepRead) bool {
		return putChangesNothing(input, commitsHeld(input, stored), noSetterRecorded, "")
	}
	s.writeIssueStep(w, r, write, actor, key, assignee, apicode.StepNotFound, unchanged)
}

func (s *server) writeIssueStep(w http.ResponseWriter, r *http.Request, write workflowstore.StepWrite, actor model.Actor, key string, assignee bool, unmade apicode.Code, unchanged func(workflowstore.StepRead) bool) {
	if unchanged != nil && !assignee {
		if id, err := uuid.Parse(r.PathValue("id")); err == nil {
			steps, err := workflowstore.IssueSteps(r.Context(), s.deps.Store.Pool, key)
			if err != nil {
				s.writeHandlerError(w, r, err)
				return
			}
			index := slices.IndexFunc(steps, func(step workflowstore.StepRead) bool { return step.ID == id.String() })
			if index >= 0 && unchanged(steps[index]) {
				WriteJSON(w, http.StatusOK, steps[index].Record())
				return
			}
		}
	}

	tx, err := s.begin(r.Context())
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(r.Context())
	project, ok := s.lockRecordedIssue(w, r, tx, key)
	if !ok {
		return
	}
	write.ID, write.Issue, write.Project = r.PathValue("id"), key, &project
	put := workflowstore.PutStep
	if assignee {
		if err := refuseAllButTheAssignee(r.Context(), tx, key, actor); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		put = workflowstore.PutOwnAcceptance
	}
	written, set, err := put(r.Context(), tx, write, actor, time.Now())
	switch {
	case errors.Is(err, workflowstore.ErrStepUnmade):
		writeError(w, r, unmade, err.Error())
		return
	case errors.Is(err, workflowstore.ErrStepInput):
		writeError(w, r, apicode.StepInput, err.Error())
		return
	case errors.Is(err, workflowstore.ErrStepOtherIssue):
		writeError(w, r, apicode.StepOtherIssue, err.Error())
		return
	case errors.Is(err, workflowstore.ErrStepOtherWriter):
		writeError(w, r, apicode.StepWriter, err.Error()+"; otherwise "+issueDaemonText("a step record", key))
		return
	case err != nil:
		s.writeHandlerError(w, r, err)
		return
	}
	steps, err := workflowstore.IssueSteps(r.Context(), tx, key)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	index := slices.IndexFunc(steps, func(step workflowstore.StepRead) bool { return step.ID == written.ID })
	if index < 0 {
		s.writeHandlerError(w, r, fmt.Errorf("the read of %s does not list step %s, which this write holds", key, written.ID))
		return
	}
	record := steps[index].Record()
	s.commitRecordWrite(w, r, tx, nil, actor, set, model.StepRecordedEventType, func(changed []string) any {
		return model.StepRecordedEventPayload{StepRecord: record, Changed: changed}
	}, record)
}

func (s *server) commitRecordWrite(w http.ResponseWriter, r *http.Request, tx pgx.Tx, issue *string, actor model.Actor, set []string, eventType string, payloadOf func(changed []string) any, record any, appended ...model.Event) {
	changed := workflowstore.RecordFields(set)
	if len(changed) > 0 {
		event, err := s.appendEvent(r.Context(), tx, model.Event{IssueKey: issue, Type: eventType, Actor: actor, Payload: payloadOf(changed)})
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		appended = append(appended, event)
	}
	if err := tx.Commit(r.Context()); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.publish(r.Context(), appended...)
	WriteJSON(w, http.StatusOK, record)
}

func issueDaemonText(record, key string) string {
	return fmt.Sprintf(
		"a Legion daemon writes %s of %s: the session %s, on a credential that acts for no person or on the daemon's own broker token, which holds %s and proves that session, or the session legion-daemon:<P> of another project's daemon whose broker token holds %s, names P and proves that session",
		record, key, legionDaemonSessionOf(key), model.ScopeLegionStatus, model.ScopeLegionStatus)
}

const stepAssigneeText = "A credential that acts for a person, a sign-in, a personal agent token or a broker token " +
	"that holds person, writes only a run of role acceptance and kind step, and only as the issue's assignee, on " +
	"any issue, Legion's included: the run records that person as its maker, with the session the credential " +
	"acted through, and the person writes only a run it made. Its id is a random (version 4) uuid, or its " +
	"acceptance id: the version 5 uuid, in the namespace defc261e-1c99-5eb3-8b55-0df00d117e45, of the name " +
	"<issue>/<repo>/<pull_request>/<end_commit> of the record's own values, so the write that makes it names its " +
	"repo, pull_request and end_commit; any other id is 400 STEP_INPUT. It states only its task, step, kind, " +
	"role, generation, started_at, ended_at, result, repo, pull_request, start_commit and end_commit. The " +
	"issue's claim confers nothing. The merge bot's gate can count such a run only on a non-Legion pull " +
	"request. A pull request is Legion if it uses its issue's Legion branch or a record from a proven " +
	"Legion daemon session for the issue names it. Another person, an issue with no assignee, a run " +
	"another writer made, a run of another role or kind, any other field and any other route of the " +
	"run are 403 STEP_WRITER, even where the body changes nothing the run holds. "

func (s *server) stepWriter(w http.ResponseWriter, r *http.Request, supplied *model.Actor) (actor model.Actor, assignee, ok bool) {
	if s.callerHoldsScope(r, model.ScopePerson) {
		person, ok := s.actingPerson(w, r)
		if ok {
			person, ok = s.actSessionFromBody(w, r, person, supplied)
		}
		return person, true, ok
	}
	actor, ok = s.requireActor(w, r, supplied)
	return actor, false, ok
}

func refuseAllButTheAssignee(ctx context.Context, tx pgx.Tx, key string, actor model.Actor) error {
	var assignee *string
	if err := tx.QueryRow(ctx, `select assignee from issues where key = $1`, key).Scan(&assignee); err != nil {
		return fmt.Errorf("read the assignee of %s: %w", key, err)
	}
	if assignee == nil || model.CanonicalLogin(*assignee) != actor.ID {
		held := "no assignee"
		if assignee != nil {
			held = "the assignee " + *assignee
		}
		return errorf(apicode.StepWriter,
			"a person records an acceptance only of an issue it is the assignee of, and %s has %s; %s is not that person; otherwise %s",
			key, held, actor.ID, issueDaemonText("a step record", key))
	}
	return nil
}

func (s *server) lockRecordedIssue(w http.ResponseWriter, r *http.Request, tx pgx.Tx, key string) (string, bool) {
	err := refuseMissingIssue(r.Context(), tx, key)
	if err == nil {
		err = store.LockOwnersShared(r.Context(), tx, store.IssueOwner(key))
	}
	var project string
	if err == nil {
		err = tx.QueryRow(r.Context(), `
		select project_key from issues where key = $1
	`, key).Scan(&project)
	}
	if err != nil {
		s.writeHandlerError(w, r, issueNotFoundOf(err, key))
		return "", false
	}
	return project, true
}

func (s *server) listIssueSteps(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	read, err := s.readIssueSteps(r.Context(), key)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, read)
}

func (s *server) readIssueSteps(ctx context.Context, key string) (model.IssueSteps, error) {
	q := s.deps.Store.Pool
	steps, err := workflowstore.IssueSteps(ctx, q, key)
	if err != nil {
		return model.IssueSteps{}, err
	}
	if len(steps) == 0 {
		var held bool
		if err := q.QueryRow(ctx, `select exists(select 1 from issues where key = $1)`, key).Scan(&held); err != nil {
			return model.IssueSteps{}, err
		}
		if !held {
			return model.IssueSteps{}, pgx.ErrNoRows
		}
	}
	plans, err := workflowstore.IssuesPlans(ctx, q, []string{key})
	if err != nil {
		return model.IssueSteps{}, err
	}
	native, err := workflowstore.IssueNativeSteps(ctx, q, key, plans[key].Versions, referenceSeen(ctx))
	if err != nil {
		return model.IssueSteps{}, err
	}
	read := issueStepTasks(key, plans[key].Versions, steps)
	tasks, recorded := make(map[string]int), make(map[string]bool)
	for index, task := range read.Tasks {
		tasks[task.Task] = index
		for _, step := range task.Steps {
			recorded[step.ID] = true
		}
	}
	for _, step := range native {
		if recorded[step.ID] {
			continue
		}
		index, known := tasks[step.Task]
		if !known {
			index = len(read.Tasks)
			tasks[step.Task] = index
			read.Tasks = append(read.Tasks, model.StepTask{Task: step.Task, Document: step.PlanDocument})
		}
		read.Tasks[index].Steps = append(read.Tasks[index].Steps, step)
	}
	viewer, caller := viewerFrom(ctx)
	if !caller || access.SeesEveryRow(viewer) {
		return read, nil
	}
	if err := pgx.BeginTxFunc(ctx, q, readOneSnapshot, func(tx pgx.Tx) error {
		return hideStepIdentities(ctx, tx, viewer, read.Tasks)
	}); err != nil {
		return model.IssueSteps{}, fmt.Errorf("read which identities in the steps of %s the caller sees: %w", key, err)
	}
	return read, nil
}

type firstStepRecords struct {
	records []model.StepRecord
	runs    int
}

func issuesFirstStepRecords(ctx context.Context, q store.Queryer, keys []string, limit int) (map[string]firstStepRecords, error) {
	plans, err := workflowstore.IssuesPlans(ctx, q, keys)
	if err != nil {
		return nil, err
	}
	planned := make(map[string][]string, len(plans))
	for key, held := range plans {
		if len(held.Versions) == 0 {
			continue
		}
		tasks := held.Versions[len(held.Versions)-1].Plan.Tasks
		planned[key] = make([]string, len(tasks))
		for index, task := range tasks {
			planned[key][index] = task.ID
		}
	}
	runs, err := workflowstore.IssuesFirstStepReads(ctx, q, keys, planned, limit)
	if err != nil {
		return nil, err
	}
	read := make(map[string]firstStepRecords, len(keys))
	for _, key := range keys {
		tasks := issueStepTasks(key, plans[key].Versions, runs[key].Steps).Tasks
		read[key] = firstStepRecords{records: stepRecordsOf(tasks), runs: runs[key].Runs}
	}
	return read, nil
}

type stepIdentityName struct{ kind, id string }

func namedStepPullRequest(step model.StepRecord) (stepIdentityName, bool) {
	if step.Repo == nil || step.PullRequest == nil {
		return stepIdentityName{}, false
	}
	return stepIdentityName{"pull request", fmt.Sprintf("%s#%d", *step.Repo, *step.PullRequest)}, true
}

var seenStepIdentitiesSQL = `
	select 'session', seen.id from (` + access.RosterSessionsSQL + `) seen(id)
	union all
	select 'report', h.id::text from handoffs h
	where h.id = any($3::uuid[]) and ` + access.IssueProjectClause("h.issue_key", "$2") + `
	union all
	select 'document', a.id::text from artifacts a
	where a.id = any($4::uuid[]) and ` + access.DocumentClause("a", "$2") + `
	union all
	select 'project', named.key from unnest($5::text[]) named(key)
	where not exists (select from projects p where p.key = named.key and not ` + access.ProjectClause("p.key", "$2") + `)
	union all
	select 'pull request', a.repo || '#' || a.number
	from public.pull_request_items_admission($6::text[], $7::integer[]) a
	where a.admitted`

func hideListedStepIdentities(ctx context.Context, tx pgx.Tx, read map[string]firstStepRecords) error {
	viewer, held := viewerFrom(ctx)
	if !held || access.SeesEveryRow(viewer) {
		return nil
	}
	tasks := make([]model.StepTask, 0, len(read))
	for _, first := range read {
		tasks = append(tasks, model.StepTask{Steps: first.records})
	}
	return hideStepIdentities(ctx, tx, viewer, tasks)
}

func hideStepIdentities(ctx context.Context, tx pgx.Tx, viewer model.Viewer, tasks []model.StepTask) error {
	named := map[stepIdentityName]bool{}
	ids := map[string][]string{}
	name := func(kind, id string) {
		if identity := (stepIdentityName{kind, id}); !named[identity] {
			named[identity] = true
			ids[kind] = append(ids[kind], id)
		}
	}
	var repos []string
	var numbers []int32
	for _, task := range tasks {
		if task.Document != nil {
			name("document", task.Document.ArtifactID)
		}
		for _, step := range task.Steps {
			if step.Session != "" {
				name("session", step.Session)
			}
			if step.Report != nil {
				name("report", *step.Report)
			}
			if step.PlanDocument != nil {
				name("document", step.PlanDocument.ArtifactID)
			}
			for _, project := range legionclaim.RoleProjects(step.Agent) {
				name("project", project)
			}
			if pull, held := namedStepPullRequest(step); held && !named[pull] {
				named[pull] = true
				if *step.PullRequest <= math.MaxInt32 {
					repos, numbers = append(repos, *step.Repo), append(numbers, int32(*step.PullRequest))
				}
			}
		}
	}
	if len(named) == 0 {
		return nil
	}
	if err := store.SetViewer(ctx, tx, store.Viewer{Sees: viewer.Sees, Person: viewer.Person, Session: viewer.Session, Open: viewer.Open}); err != nil {
		return err
	}
	rows, err := tx.Query(ctx, seenStepIdentitiesSQL, ids["session"], access.VisibilityArgument(viewer), ids["report"], ids["document"], ids["project"], repos, numbers)
	if err != nil {
		return err
	}
	seen := make(map[stepIdentityName]bool, len(named))
	var identity stepIdentityName
	if _, err := pgx.ForEachRow(rows, []any{&identity.kind, &identity.id}, func() error {
		seen[identity] = true
		return nil
	}); err != nil {
		return err
	}
	unseen := func(document *model.StepPlanDocument) bool {
		return document != nil && !seen[stepIdentityName{"document", document.ArtifactID}]
	}
	for at := range tasks {
		if unseen(tasks[at].Document) {
			tasks[at].Document = nil
		}
		for index := range tasks[at].Steps {
			step := &tasks[at].Steps[index]
			if !seen[stepIdentityName{"session", step.Session}] {
				step.Session = ""
			}
			if step.Report != nil && !seen[stepIdentityName{"report", *step.Report}] {
				step.Report = nil
			}
			if unseen(step.PlanDocument) {
				step.PlanDocument = nil
			}
			if slices.ContainsFunc(legionclaim.RoleProjects(step.Agent), func(project string) bool {
				return !seen[stepIdentityName{"project", project}]
			}) {
				step.Agent = ""
			}
			if pull, held := namedStepPullRequest(*step); held && !seen[pull] {
				step.Repo, step.PullRequest = nil, nil
			}
		}
	}
	return nil
}

func stepRecordsOf(tasks []model.StepTask) []model.StepRecord {
	runs := 0
	for _, task := range tasks {
		runs += len(task.Steps)
	}
	records := make([]model.StepRecord, 0, runs)
	for _, task := range tasks {
		records = append(records, task.Steps...)
	}
	return records
}

func issueStepTasks(issue string, plans []workflowstore.MadePlan, steps []workflowstore.StepRead) model.IssueSteps {
	read := model.IssueSteps{Issue: issue, Tasks: []model.StepTask{}}
	tasks := map[string]int{}
	var plan *workflowstore.Plan
	if len(plans) > 0 {
		plan = &plans[len(plans)-1].Plan
	}
	if plan != nil {
		type stepOf struct {
			task string
			step int
			role string
		}
		newest := map[stepOf]string{}
		for _, step := range steps {
			if step.Generation == plan.Generation && step.Kind == workflowstore.StepKindStep {
				newest[stepOf{step.Task, step.Place, step.Role}] = step.Result
			}
		}
		document := stepPlanDocument(plan.Document)
		for _, task := range plan.Tasks {
			tasks[task.ID] = len(read.Tasks)
			planned := model.StepTask{Task: task.ID, Document: document, Planned: make([]model.PlannedStep, 0, len(task.Steps)), Steps: []model.StepRecord{}}
			for _, word := range task.Steps {
				for _, name := range workflowstore.JoinedSteps(word) {
					place := len(planned.Planned) + 1
					role, _, _ := strings.Cut(name, ":")
					state := contracts.PlannedStepNotStarted
					if result, ran := newest[stepOf{task.ID, place, role}]; ran {
						state = cmp.Or(result, contracts.PlannedStepRunning)
					}
					planned.Planned = append(planned.Planned, model.PlannedStep{Step: place, Name: name, State: state})
				}
			}
			if task.Needs != nil {
				needs := append([]string{}, (*task.Needs)...)
				planned.Needs = &needs
			}
			read.Tasks = append(read.Tasks, planned)
		}
	}
	for _, step := range steps {
		index, known := tasks[step.Task]
		if !known {
			index = len(read.Tasks)
			tasks[step.Task] = index
			read.Tasks = append(read.Tasks, model.StepTask{Task: step.Task})
		}
		record := step.Record()
		record.PlanDocument = stepPlanDocument(planInForce(plans, step))
		read.Tasks[index].Steps = append(read.Tasks[index].Steps, record)
	}
	return read
}

func planInForce(plans []workflowstore.MadePlan, step workflowstore.StepRead) *workflowstore.PlanDocument {
	for index := len(plans) - 1; index >= 0; index-- {
		plan := &plans[index]
		if plan.Plan.Generation == step.Generation && (step.StartedAt == nil || !plan.Made.After(*step.StartedAt)) {
			document := plan.Plan.Document
			if document == nil || document.Version == 0 {
				return nil
			}
			return document
		}
	}
	return nil
}

func stepPlanDocument(document *workflowstore.PlanDocument) *model.StepPlanDocument {
	if document == nil {
		return nil
	}
	return &model.StepPlanDocument{ArtifactID: document.ArtifactID, Version: document.Version}
}
