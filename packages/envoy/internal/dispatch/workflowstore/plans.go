package workflowstore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// stepKeyForm is the key of a plan's step after its role (`acceptance:owner`): a lowercase letter,
// then lowercase letters, digits and hyphens. The role before it is a step record's role
// (roleForm), since every run of the step is a record of that role.
var stepKeyForm = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)

// StepJoin is what a plan's step word writes between the words of two steps of one task that run
// together, as the Legion daemon's plan grammar writes it (`tester+reviewer`, plan.JoinMark in
// packages/daemon/internal/plan): the word names each of those steps, one role at each place.
const StepJoin = "+"

// JoinedSteps is the steps one step word of a plan names: the word cut at each StepJoin into the
// words of the steps it joins, each `role` or `role:key`, and the word alone where it joins none.
// Every reader of a plan's step words reads each word through it, so a joined word reads as its
// steps.
func JoinedSteps(word string) []string {
	return strings.Split(word, StepJoin)
}

var planSources = []string{PlanSourceDefault, PlanSourceOwner}

// planFact is the one fact of a plan that a later version replaces whole: its source, its
// document, its version and its tasks.
var planFact = []string{AttributeSource, AttributeArtifactID, AttributeVersion, AttributeTasks, attributeMergeMode}

const attributeMergeMode = "merge_mode"
const attributeExplicitMergeVersion = "explicit_merge_version"
const ExplicitMerges = "explicit"

// PlansChannel is the Postgres notification channel a write of a plan signals its issue on, with
// the number of the newest tuple the write appended as its payload, as RunsChannel carries it. A
// plan is an input of the issue's stored Legion facts, since the metrics' fallback timeline orders
// the issue's phases by it, and the rows its write appends carry no source event (NoEvent), so the
// Legion facts consumer listens on this channel to compute the issue's row again
// (legionfacts.WorkflowSignals); the plan's own event, `plan.recorded`, is the route's
// (api/plans.go). PutPlan sends it as PutStep sends RunsChannel: inside the write's own transaction,
// so Postgres delivers it at the commit, to every Dispatch process that listens, and never for a
// write rolled back; and only where the write appended a tuple, so a write that arrives late, twice
// or out of order, which changes nothing, sends nothing.
const PlansChannel = "dispatch_workflow_plans"

// PutPlan records one generation's plan inside the caller's transaction and returns it as stored.
// The Legion daemon writes it under one ID for the run, at the start and at each later version
// of the owner's plan it takes. The first write links the node to the issue and fixes its maker.
// The issue, project and generation are set by the first write that names them. An ID already
// tied to another issue is refused ErrPlanOtherIssue.
//
// A higher document version replaces the source, document, version and tasks together (planFact).
// A default plan has no document and counts as version zero, so an owner's plan replaces it.
// Without PassesOverOwner, a write of a lower version leaves the fact intact.
// A default plan replaces an owner's plan only when the write sets PassesOverOwner, and then it
// replaces the fact, the plan group and the production check role. The plan route sets it only on
// the issue daemon's write of the default steps of plan group default over an owner's plan of
// tasks whose group is neither default nor owner-alone, when the write names that plan's current
// version and its generation and the issue holds no task attempt and no recorded step.
// A write of the same version, source and document can fill a recorded task's missing block ID
// or attesters without changing its other fields (fillPlanTaskMetadata). This lets the daemon
// record missing metadata without taking a new plan version.
//
// Every write names the generation, source and tasks, and an owner's plan also names its
// document and version. A task's needs and its attesters each name tasks of the plan, and an
// attester's place counts from 1. Invalid input is refused ErrPlanInput before writing.
//
// Only a write that appends a tuple signals PlansChannel. It sends the signal in the caller's
// transaction so it reaches listeners at commit, not if the write rolls back. It answers the
// fields it set beside the plan, as PutStep answers a run's, so its caller can append its event
// for them; a write that set none answers none.
func PutPlan(ctx context.Context, tx pgx.Tx, write PlanWrite, actor model.Actor, at time.Time) (Plan, []string, error) {
	id, stated, err := write.attributes()
	if err != nil {
		return Plan{}, nil, err
	}
	if write.MergeMode == ExplicitMerges {
		if err := checkExplicitPlanConversion(ctx, tx, id, write); err != nil {
			return Plan{}, nil, err
		}
		if _, err := tx.Exec(ctx, `select set_config('dispatch.explicit_merge_plan', $1, true)`, id); err != nil {
			return Plan{}, nil, err
		}
	}
	// A default plan states no document, so its version reads 0 (PlanWrite.Document).
	version := write.Document.Version
	maySetProductionRole := true
	written, set, err := putNode(ctx, tx, nodeWrite{
		kind: KindPlan, id: id, issue: write.Issue, stated: stated, makes: true, actor: actor, at: at,
		replaces: func(held map[string]json.RawMessage) ([]string, error) {
			heldVersion := 0
			if raw, holds := held[AttributeVersion]; holds {
				if err := json.Unmarshal(raw, &heldVersion); err != nil {
					return nil, fmt.Errorf("decode the version of plan %s: %w", id, err)
				}
			}
			if write.TextEditBaseVersion != nil && heldVersion != *write.TextEditBaseVersion {
				return nil, ErrTaskStale
			}
			maySetProductionRole = version >= heldVersion || write.PassesOverOwner
			if write.PassesOverOwner {
				return append(slices.Clone(planFact), AttributePlanGroup, AttributeProductionCheckRole), nil
			}
			if write.MergeMode == ExplicitMerges && version < heldVersion {
				return nil, ErrTaskStale
			}
			if write.MergeMode == ExplicitMerges && version == heldVersion && len(held[AttributeTasks]) != 0 &&
				len(held[attributeMergeMode]) == 0 {
				return nil, refusal(ErrPlanInput, "explicit merge tasks require a new selected plan version")
			}
			if raw := held[attributeMergeMode]; len(raw) != 0 && write.MergeMode != ExplicitMerges && version > heldVersion {
				return nil, refusal(ErrPlanInput, "a legacy write cannot replace the explicit merge graph")
			}
			if version > heldVersion {
				if len(held["legacy_merge_slots"]) != 0 && write.MergeMode == "" {
					var stored []storedPlanTask
					if err := json.Unmarshal(held[AttributeTasks], &stored); err != nil {
						return nil, err
					}
					if !preservesLegacyMergeGraph(restorePlanTasks(stored), write.Tasks) {
						return nil, refusal(ErrPlanInput, "a legacy write cannot change the converted merge graph")
					}
					if _, err := tx.Exec(ctx, `select set_config('dispatch.validated_legacy_merge_plan', $1, true)`, id); err != nil {
						return nil, err
					}
				}
				return append(slices.Clone(planFact), AttributeProductionCheckRole, attributePlanTextEditReceipt), nil
			}
			raw, holdsTasks := held[AttributeTasks]
			if version != heldVersion || !holdsTasks || !slices.ContainsFunc(write.Tasks, func(task PlanTask) bool {
				return task.BlockID != "" || task.Attesters != nil
			}) {
				return nil, nil
			}
			if same, err := sameDocument(id, held, stated); err != nil || !same {
				return nil, err
			}
			var heldStoredTasks []storedPlanTask
			if err := json.Unmarshal(raw, &heldStoredTasks); err != nil {
				return nil, fmt.Errorf("decode the tasks of plan %s: %w", id, err)
			}
			heldTasks := restorePlanTasks(heldStoredTasks)
			if !fillPlanTaskMetadata(heldTasks, write.Tasks) {
				return nil, nil
			}
			tasks, err := planTasksAttribute(id, heldTasks)
			if err != nil {
				return nil, err
			}
			stated[slices.IndexFunc(stated, func(a attribute) bool { return a.name == AttributeTasks })] = tasks
			// IssuesPlans pairs the tasks and version tuples from the same write.
			return []string{AttributeVersion, AttributeTasks}, nil
		},
		sets: func(held map[string]json.RawMessage, name string) bool {
			if name == attributeExplicitMergeVersion {
				return len(held[AttributeTasks]) != 0 && len(held[attributeMergeMode]) == 0
			}
			return name != AttributeProductionCheckRole || maySetProductionRole
		},
	})
	var other *nodeOfAnotherIssue
	state := store.ReadSQLState(err)
	switch {
	case errors.As(err, &other):
		return Plan{}, nil, &OtherIssueError{refusal: ErrPlanOtherIssue, record: "plan " + id, Issue: other.issue, named: write.Issue}
	case state.Is("23514") && state.PgError().ConstraintName == "workflow_nodes_preserve_selected_merge_tasks":
		return Plan{}, nil, refusal(ErrPlanInput, "this writer cannot replace the selected merge graph")
	case state.Is("23514") && state.PgError().ConstraintName == "workflow_nodes_named_merge_reader_activation":
		return Plan{}, nil, refusal(ErrPlanInput, "%s", state.PgError().Message)
	case err != nil:
		return Plan{}, nil, err
	}
	if len(set) > 0 {
		if _, err := tx.Exec(ctx, `select pg_notify($1, $2)`, PlansChannel, strconv.FormatInt(written.newest, 10)); err != nil {
			return Plan{}, nil, fmt.Errorf("signal the plans of %s: %w", write.Issue, err)
		}
	}
	plan, err := planFrom(id, written.attributes)
	if err != nil {
		return Plan{}, nil, err
	}
	return plan, set, nil
}

func preservesLegacyMergeGraph(held, incoming []PlanTask) bool {
	byKey := make(map[string]PlanTask, len(incoming))
	for _, task := range incoming {
		byKey[task.TaskKey()] = task
	}
	for _, prior := range held {
		next, remains := byKey[prior.TaskKey()]
		if !remains || prior.BlockID != "" && prior.BlockID != next.BlockID ||
			!slices.Equal(prior.QualifiedNeeds, next.QualifiedNeeds) ||
			!reflect.DeepEqual(taskExecutionDefinition(prior), taskExecutionDefinition(next)) {
			return false
		}
		delete(byKey, prior.TaskKey())
	}
	for _, task := range byKey {
		if !task.Checking() || task.ProducesWork() || task.ChildIssue != "" {
			return false
		}
	}
	return true
}

func checkExplicitPlanConversion(ctx context.Context, q store.Queryer, id string, write PlanWrite) error {
	held, err := NewestPlan(ctx, q, write.Issue)
	if err != nil {
		return err
	}
	if !held.TaskForm() || held.MergeMode != "" || *write.Generation != held.Generation {
		return nil
	}
	if id == held.ID && held.Document != nil && write.Document.Version <= held.Document.Version {
		return nil
	}
	if write.CancelAll && len(write.Tasks) == 0 && id == held.ID && held.Source == PlanSourceOwner &&
		held.Document != nil && write.Document.ArtifactID == held.Document.ArtifactID {
		return nil
	}
	next := Plan{ID: id, Issue: write.Issue, Generation: *write.Generation, MergeMode: ExplicitMerges, Tasks: write.Tasks}
	var checkCustody []string
	for _, task := range held.Tasks {
		key := held.deliverySlotKey(task)
		if key == "" {
			continue
		}
		source := next.TaskByKey(task.TaskKey())
		if source == nil || source.TaskKey() != task.TaskKey() || held.ID != id ||
			source.PullRequest != task.PullRequest || !strings.EqualFold(source.Repository, task.Repository) {
			return refusal(ErrPlanInput, "keep the selected delivery of task %s in plan %s at merge task %s", task.ID, held.ID, key)
		}
		merge := next.mergeOf(*source)
		if merge == nil || merge.TaskKey() != key {
			return refusal(ErrPlanInput, "name task %s's selected delivery in the plan and keep its merge slot %s", task.ID, key)
		}
		if len(taskNeeds(*merge)) != 0 {
			checkCustody = append(checkCustody, merge.TaskKey())
		}
	}
	sources := map[string]*Plan{held.Issue: held}
	for _, task := range held.Tasks {
		retained := next.TaskByKey(task.TaskKey())
		if retained == nil {
			continue
		}
		waits, err := legacyDeliveryWaits(ctx, q, sources, held, task)
		if err != nil {
			return err
		}
		for _, key := range slices.Sorted(maps.Keys(waits)) {
			issue, _, _ := strings.Cut(key, "/")
			merger := waits[key]
			local := issue == held.Issue && slices.ContainsFunc(taskNeeds(*retained), func(id string) bool {
				input := next.taskByID(id)
				return input != nil && input.TaskKey() == merger
			})
			qualified := slices.ContainsFunc(retained.QualifiedNeeds, func(need TaskNeed) bool {
				return need.Issue == issue && need.TaskKey == merger
			})
			if !local && !qualified {
				return refusal(ErrPlanInput, "task %s must keep its selected delivery prerequisite %s/%s", retained.ID, issue, merger)
			}
		}
	}
	if len(checkCustody) == 0 {
		return nil
	}
	var task string
	err = q.QueryRow(ctx, `select task_id from workflow_task_slots
		where issue_key = $1 and task_key = any($2::text[]) and not cancelled
		  and (attempt is not null or result_attempt is not null)
		order by task_id collate "C" limit 1`, write.Issue, checkCustody).Scan(&task)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return refusal(ErrPlanInput, "task %s has a retained attempt with legacy prerequisites; changing its recorded inputs requires a new attempt", task)
}

func (p *Plan) deliverySlotKey(task PlanTask) string {
	if p.MergeMode == ExplicitMerges {
		if merge := p.mergeOf(task); merge != nil {
			return merge.TaskKey()
		}
		return ""
	}
	if p.LegacyMergeSlots != nil {
		return p.LegacyMergeSlots[task.TaskKey()]
	}
	if !p.SeparatelyMerges(task) {
		return ""
	}
	return (generatedTask{role: generatedMerger, generation: p.Generation, serves: task.TaskKey()}).key()
}

func legacyDeliveryWaits(ctx context.Context, q store.Queryer, sources map[string]*Plan, plan *Plan, task PlanTask) (map[string]string, error) {
	if plan.LegacyMergeWaits != nil {
		return plan.LegacyMergeWaits[task.TaskKey()], nil
	}
	if task.Checking() || task.Joins() {
		return nil, nil
	}
	waits := make(map[string]string)
	add := func(source *Plan, input *PlanTask) {
		if input != nil {
			if key := source.deliverySlotKey(*input); key != "" {
				waits[source.Issue+"/"+input.TaskKey()] = key
			}
		}
	}
	for _, id := range taskNeeds(task) {
		add(plan, plan.taskByID(id))
	}
	for _, need := range task.QualifiedNeeds {
		if need.TaskKey == "" {
			continue
		}
		source, read := sources[need.Issue]
		if !read {
			var err error
			source, err = NewestPlan(ctx, q, need.Issue)
			if err != nil {
				return nil, err
			}
			sources[need.Issue] = source
		}
		if source.TaskForm() {
			add(source, source.TaskByKey(need.TaskKey))
		}
	}
	return waits, nil
}

// attributes checks every field the plan write states against its form and answers the write's
// id in its canonical spelling with the fields it states, in one order.
func (write PlanWrite) attributes() (string, []attribute, error) {
	parsed, err := uuid.Parse(write.ID)
	if err != nil {
		return "", nil, refusal(ErrPlanInput, "id %q is not a uuid: a plan's id is the uuid the daemon derives for the issue's run", write.ID)
	}
	id := parsed.String()
	if strings.TrimSpace(write.Issue) == "" {
		return "", nil, refusal(ErrPlanInput, "issue is required: the key of the issue plan %s is part of", id)
	}
	stated := []attribute{textAttribute(AttributeIssue, write.Issue)}
	if write.Project != nil && *write.Project != "" {
		stated = append(stated, textAttribute(AttributeProject, *write.Project))
	}

	if write.Generation == nil {
		return "", nil, refusal(ErrPlanInput, "generation is required: the run of the issue the plan is of")
	}
	if generation := *write.Generation; generation < 1 {
		return "", nil, refusal(ErrPlanInput, "generation %d is no run of an issue: an issue's generation counts from 1", generation)
	}
	stated = append(stated, numberAttribute(AttributeGeneration, *write.Generation))

	if write.Source == nil || *write.Source == "" {
		return "", nil, refusal(ErrPlanInput, "source is required: one of %s", strings.Join(planSources, ", "))
	}
	source := *write.Source
	if !slices.Contains(planSources, source) {
		return "", nil, refusal(ErrPlanInput, "source %q is not a source of a plan: one of %s", source, strings.Join(planSources, ", "))
	}
	stated = append(stated, textAttribute(AttributeSource, source))

	document := write.Document
	switch source {
	case PlanSourceDefault:
		if document.ArtifactID != "" {
			return "", nil, refusal(ErrPlanInput, "artifact_id names the document an owner gave, and a plan of source %s has none", source)
		}
		if document.Version != 0 {
			return "", nil, refusal(ErrPlanInput, "version names the version of the document an owner gave, and a plan of source %s has none", source)
		}
		stated = append(stated,
			textAttribute(AttributeArtifactID, ""),
			numberAttribute(AttributeVersion, 0))
	case PlanSourceOwner:
		if document.ArtifactID == "" {
			return "", nil, refusal(ErrPlanInput, "artifact_id is required of a plan of source %s: the document its owner gave", source)
		}
		artifact, err := uuid.Parse(document.ArtifactID)
		if err != nil {
			return "", nil, refusal(ErrPlanInput, "artifact_id %q is not a uuid: it is the id of the document the owner gave", document.ArtifactID)
		}
		if document.Version == 0 {
			return "", nil, refusal(ErrPlanInput, "version is required of a plan of source %s: the version of the document Legion took", source)
		}
		if document.Version < 1 {
			return "", nil, refusal(ErrPlanInput, "version %d is no version of a document: versions count from 1", document.Version)
		}
		canonical := artifact.String()
		stated = append(stated,
			textAttribute(AttributeArtifactID, canonical),
			numberAttribute(AttributeVersion, int64(document.Version)))
	}

	if write.Tasks == nil {
		return "", nil, refusal(ErrPlanInput, "tasks is required")
	}
	if len(write.Tasks) == 0 && !write.CancelAll {
		return "", nil, refusal(ErrPlanInput, "tasks is empty: a plan has at least one task")
	}
	if write.MergeMode != "" && !IsTaskPlan(write.Tasks) {
		return "", nil, refusal(ErrPlanInput, "merge_mode applies only to a task plan")
	}
	if IsTaskPlan(write.Tasks) {
		if write.MergeMode != "" && write.MergeMode != ExplicitMerges {
			return "", nil, refusal(ErrPlanInput, "unknown merge mode %q", write.MergeMode)
		}
		if err := validatePlanTasks(write.Tasks, write.MergeMode); err != nil {
			return "", nil, err
		}
		if write.MergeMode != "" {
			stated = append(stated,
				textAttribute(attributeMergeMode, write.MergeMode),
				numberAttribute(attributeExplicitMergeVersion, int64(document.Version)))
		}
		if write.Group != "" {
			switch write.Group {
			case "owner", "default", "owner-alone":
			default:
				return "", nil, refusal(ErrPlanInput, "invalid plan experiment group %q", write.Group)
			}
			if write.Group == "owner-alone" && !ownerOnlyPlan(write.Tasks) {
				return "", nil, refusal(ErrPlanInput, "the owner-alone plan requires implementation and acceptance by the architect, or for an issue opened from a pull request the architect's acceptance that merges it")
			}
			stated = append(stated, textAttribute(AttributePlanGroup, write.Group))
		}
		if write.ProductionCheckRole != nil {
			role := *write.ProductionCheckRole
			if role != "" && role != "tester" {
				return "", nil, refusal(ErrPlanInput, "production_check_role must be tester or empty")
			}
			stated = append(stated, textAttribute(AttributeProductionCheckRole, role))
		}
		if write.TextEditBaseVersion != nil {
			base := *write.TextEditBaseVersion
			if base < 1 || base >= document.Version {
				return "", nil, refusal(ErrPlanInput, "a plan text edit must advance its selected version")
			}
			receipt := planTextEditReceipt{Version: document.Version, BaseVersion: base}
			body, err := json.Marshal(receipt)
			if err != nil {
				return "", nil, err
			}
			stated = append(stated, encodedAttribute(attributePlanTextEditReceipt, body))
		}
		tasks, err := planTasksAttribute(id, write.Tasks)
		if err != nil {
			return "", nil, err
		}
		return id, append(stated, tasks), nil
	}
	named := map[string]bool{}
	for _, task := range write.Tasks {
		if !taskForm.MatchString(task.ID) {
			return "", nil, refusal(ErrPlanInput, "task %q is not a task id: %s", task.ID, taskRule)
		}
		if named[task.ID] {
			return "", nil, refusal(ErrPlanInput, "task %s is named twice: a task's id is unique in its plan", task.ID)
		}
		named[task.ID] = true
		if len(task.Steps) == 0 {
			return "", nil, refusal(ErrPlanInput, "steps of task %s are empty: a task has at least one step", task.ID)
		}
		for _, word := range task.Steps {
			for _, step := range JoinedSteps(word) {
				role, key, keyed := strings.Cut(step, ":")
				if !roleForm.MatchString(role) {
					return "", nil, refusal(ErrPlanInput, "steps of task %s hold %q, whose role %q is not a role: %s, as a step record's role", task.ID, word, role, roleRule)
				}
				if keyed && !stepKeyForm.MatchString(key) {
					return "", nil, refusal(ErrPlanInput, "steps of task %s hold %q, whose key %q is not a key: a lowercase letter, then lowercase letters, digits and hyphens", task.ID, word, key)
				}
			}
		}
	}
	for _, task := range write.Tasks {
		if task.Needs != nil {
			for _, need := range *task.Needs {
				if !named[need] {
					return "", nil, refusal(ErrPlanInput, "needs of task %s hold %q, which names no task of this plan: each need is the id of a task the plan holds", task.ID, need)
				}
			}
		}
		if task.Attesters == nil {
			continue
		}
		seen := map[PlanAttester]bool{}
		for _, attester := range *task.Attesters {
			switch {
			case !named[attester.Task]:
				return "", nil, refusal(ErrPlanInput, "attesters of task %s hold task %q, which names no task of this plan: each attester is a step of a task the plan holds", task.ID, attester.Task)
			case attester.Place < 1:
				return "", nil, refusal(ErrPlanInput, "attesters of task %s hold place %d of task %s, which is no place: a plan's steps count from 1", task.ID, attester.Place, attester.Task)
			case seen[attester]:
				return "", nil, refusal(ErrPlanInput, "attesters of task %s hold place %d of task %s twice", task.ID, attester.Place, attester.Task)
			}
			seen[attester] = true
		}
	}
	tasks, err := planTasksAttribute(id, write.Tasks)
	if err != nil {
		return "", nil, err
	}
	stated = append(stated, tasks)
	return id, stated, nil
}

func planTasksAttribute(id string, tasks []PlanTask) (attribute, error) {
	var stored []storedPlanTask
	if tasks != nil {
		stored = make([]storedPlanTask, len(tasks))
		for i, task := range tasks {
			stored[i] = storedPlanTask{PlanTask: task, SlotKey: task.SlotKey}
		}
	}
	text, err := json.Marshal(stored)
	if err != nil {
		return attribute{}, fmt.Errorf("encode the tasks of plan %s: %w", id, err)
	}
	return encodedAttribute(AttributeTasks, text), nil
}

type storedPlanTask struct {
	PlanTask
	SlotKey string `json:"slot_key,omitempty"`
}

func restorePlanTasks(stored []storedPlanTask) []PlanTask {
	if stored == nil {
		return nil
	}
	tasks := make([]PlanTask, len(stored))
	for i, task := range stored {
		tasks[i] = task.PlanTask
		tasks[i].SlotKey = task.SlotKey
	}
	return tasks
}

// sameDocument reports whether held records the source and document that stated names.
func sameDocument(id string, held map[string]json.RawMessage, stated []attribute) (bool, error) {
	for _, name := range []string{AttributeSource, AttributeArtifactID} {
		text, err := heldString(held, name)
		if err != nil {
			return false, fmt.Errorf("decode the %s of plan %s: %w", name, id, err)
		}
		if at := slices.IndexFunc(stated, func(a attribute) bool { return a.name == name }); text != stated[at].text {
			return false, nil
		}
	}
	return true, nil
}

// An empty attester list records that none are required, unlike a nil list.
func fillPlanTaskMetadata(held, incoming []PlanTask) bool {
	byID := make(map[string]*PlanTask, len(held))
	for i := range held {
		byID[held[i].ID] = &held[i]
	}
	changed := false
	for i := range incoming {
		incomingTask := &incoming[i]
		task := byID[incomingTask.ID]
		if task == nil {
			continue
		}
		sameBlock := task.BlockID != "" && task.BlockID == incomingTask.BlockID
		if task.BlockID == "" && incomingTask.BlockID != "" {
			task.BlockID = incomingTask.BlockID
			changed = true
		}
		if task.Attesters == nil && incomingTask.Attesters != nil &&
			!slices.ContainsFunc(*incomingTask.Attesters, func(attester PlanAttester) bool { return byID[attester.Task] == nil }) {
			task.Attesters = incomingTask.Attesters
			changed = true
		}
		if !sameBlock {
			continue
		}
		if task.Text == "" && incomingTask.Text != "" {
			task.Text = incomingTask.Text
			changed = true
		}
		if task.Guidance.Skills == "" && incomingTask.Guidance.Skills != "" {
			task.Guidance.Skills = incomingTask.Guidance.Skills
			changed = true
		}
		if task.Guidance.Docs == "" && incomingTask.Guidance.Docs != "" {
			task.Guidance.Docs = incomingTask.Guidance.Docs
			changed = true
		}
		if task.Role == incomingTask.Role && task.RolePrompt == nil && incomingTask.RolePrompt != nil {
			task.RolePrompt = incomingTask.RolePrompt
			changed = true
		}
	}
	return changed
}

type planTextEditReceipt struct {
	Version     int `json:"version"`
	BaseVersion int `json:"base_version"`
}

// planAttributes is the node row's attributes as a plan reads them.
type planAttributes struct {
	Issue                string                       `json:"issue"`
	Project              string                       `json:"project"`
	Generation           int64                        `json:"generation"`
	Source               string                       `json:"source"`
	Group                string                       `json:"plan_group"`
	MergeMode            string                       `json:"merge_mode"`
	ExplicitMergeVersion int                          `json:"explicit_merge_version"`
	LegacyMergeSlots     map[string]string            `json:"legacy_merge_slots"`
	LegacyMergeWaits     map[string]map[string]string `json:"legacy_merge_waits"`
	ProductionCheckRole  string                       `json:"production_check_role"`
	ArtifactID           string                       `json:"artifact_id"`
	Version              int                          `json:"version"`
	TextEditReceipt      *planTextEditReceipt         `json:"text_edit_receipt"`
	Tasks                []storedPlanTask             `json:"tasks"`
}

// planFrom reads one node row's attributes as the plan they hold. An artifact id of "" is a plan
// that holds no document, the source default's, since a write sets the document and its version
// together or neither.
func planFrom(id string, attributes []byte) (Plan, error) {
	var held planAttributes
	if err := json.Unmarshal(attributes, &held); err != nil {
		return Plan{}, fmt.Errorf("decode the attributes of plan %s: %w", id, err)
	}
	plan := Plan{
		ID: id, Issue: held.Issue, Project: held.Project, Source: held.Source, Group: held.Group,
		MergeMode:            held.MergeMode,
		explicitMergeVersion: held.ExplicitMergeVersion,
		LegacyMergeSlots:     held.LegacyMergeSlots,
		LegacyMergeWaits:     held.LegacyMergeWaits,
		Generation:           held.Generation, Tasks: restorePlanTasks(held.Tasks),
		ProductionCheckRole: held.ProductionCheckRole,
	}
	if held.ArtifactID != "" {
		plan.Document = &PlanDocument{ArtifactID: held.ArtifactID, Version: held.Version}
	}
	if held.TextEditReceipt != nil && held.TextEditReceipt.Version == held.Version {
		plan.TextEditBaseVersion = &held.TextEditReceipt.BaseVersion
	}
	return plan, nil
}

func ownerOnlyPlan(tasks []PlanTask) bool {
	owners := func(role string) func(PlanTask) bool {
		return func(task PlanTask) bool { return task.Role == role && task.Agent == "owner" }
	}
	if len(tasks) == 1 {
		return owners("acceptance")(tasks[0]) && tasks[0].Merges != nil && *tasks[0].Merges && tasks[0].PullRequest != 0
	}
	if !slices.ContainsFunc(tasks, owners("acceptance")) {
		return false
	}
	namedMerge := slices.ContainsFunc(tasks, func(task PlanTask) bool { return task.MergeOf != "" })
	if slices.ContainsFunc(tasks, owners("implementer")) {
		return len(tasks) == 2 || len(tasks) == 3 && namedMerge
	}
	return len(tasks) == 2 && namedMerge &&
		slices.ContainsFunc(tasks, func(task PlanTask) bool { return task.Role == "acceptance" && task.PullRequest > 0 })
}
