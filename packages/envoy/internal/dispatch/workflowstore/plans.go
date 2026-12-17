package workflowstore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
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
var planFact = []string{AttributeSource, AttributeArtifactID, AttributeVersion, AttributeTasks}

// PlansChannel is the Postgres notification channel a write of a plan signals its issue on, with
// the issue's key as its payload. A plan is an input of the issue's stored Legion facts, since the
// metrics' fallback timeline orders the issue's phases by it, and its write appends no event
// (NoEvent), so the Legion facts consumer listens on this channel to compute the issue's row again
// (legionfacts.WorkflowSignals). PutPlan sends it as PutStep sends RunsChannel: inside the write's
// own transaction, so Postgres delivers it at the commit, to every Dispatch process that listens,
// and never for a write rolled back; and only where the write appended a tuple, so a write that
// arrives late, twice or out of order, which changes nothing, sends nothing.
const PlansChannel = "dispatch_workflow_plans"

// PutPlan writes the plan of one run of an issue inside the caller's transaction and answers its
// node as it stands after the write. The Legion daemon writes it under one id for the run, when
// the run's work starts, again at each later version of the owner's plan that Legion takes, and
// again as each task takes its branch. The plan's source, its document, its version and its tasks
// are one fact (planFact): a write of a version above the one the node holds replaces all four in
// one write, and a write below it leaves all four, so a write that arrives late, twice or out of
// order changes nothing. A write at the version the node holds changes no source, document, step
// or need either: it fills only the merge and the branch of each task it names, where it carries
// them (filledTasks), and appends the tasks it filled and the version beside them, so the read of
// each version pairs the two (IssuesPlans). A plan of the source default has no version and counts
// as version 0, so an owner's version 1 replaces it and it replaces nothing. The issue, the project
// and the generation are each set once, by the first write that states them, and the node's first
// writer stays its maker.
//
// Every write names the plan's generation, its source and its tasks, and an owner's plan its
// document and version, or it is refused ErrPlanInput and writes nothing; so a write that replaces
// the fact states all four of it. A default plan holds its document and version empty, so a write
// at or below its version 0 gives it neither, and an owner's write, whose version is 1 or more,
// replaces the default's fact whole. The write that makes the node states its `part_of` relation
// to the issue; an id whose node is part of another issue is refused ErrPlanOtherIssue.
//
// A write that appends a tuple signals its issue on PlansChannel inside tx, so the signal goes at
// the commit and a write rolled back sends none; a write that sets nothing sends nothing.
func PutPlan(ctx context.Context, tx pgx.Tx, write PlanWrite, actor model.Actor, at time.Time) (Plan, error) {
	id, stated, err := write.attributes()
	if err != nil {
		return Plan{}, err
	}
	// A default plan states no document, so its version reads 0 (PlanWrite.Document).
	version := write.Document.Version
	written, appended, err := putNode(ctx, tx, nodeWrite{
		kind: KindPlan, id: id, issue: write.Issue, stated: stated, makes: true, actor: actor, at: at,
		replaces: func(held map[string]json.RawMessage) ([]attribute, error) {
			heldVersion := 0
			if raw, holds := held[AttributeVersion]; holds {
				if err := json.Unmarshal(raw, &heldVersion); err != nil {
					return nil, fmt.Errorf("decode the version of plan %s: %w", id, err)
				}
			}
			heldTasks, holdsTasks := held[AttributeTasks]
			switch {
			case version > heldVersion:
				var fact []attribute
				for _, attribute := range stated {
					if slices.Contains(planFact, attribute.name) {
						fact = append(fact, attribute)
					}
				}
				return fact, nil
			case version < heldVersion || !holdsTasks:
				return nil, nil
			}
			tasks, filled, err := filledTasks(heldTasks, write.Tasks)
			if err != nil || !filled {
				return nil, err
			}
			text, err := json.Marshal(tasks)
			if err != nil {
				return nil, fmt.Errorf("encode the tasks of plan %s: %w", id, err)
			}
			return []attribute{
				statedAttribute(stated, AttributeVersion),
				{AttributeTasks, json.RawMessage(text), string(text)},
			}, nil
		},
	})
	var other *nodeOfAnotherIssue
	switch {
	case errors.As(err, &other):
		return Plan{}, fmt.Errorf("%w: plan %s is part of %s, and this write names %s", ErrPlanOtherIssue, id, other.issue, write.Issue)
	case err != nil:
		return Plan{}, err
	}
	if appended {
		if _, err := tx.Exec(ctx, `select pg_notify($1, $2)`, PlansChannel, write.Issue); err != nil {
			return Plan{}, fmt.Errorf("signal the plans of %s: %w", write.Issue, err)
		}
	}
	return planFrom(id, written)
}

// filledTasks is the tasks a plan's node holds (held, their JSON) with the merge and the branch of
// each filled from the task of the same id among written, a write's at the version the node holds,
// where that task carries them, and whether that changed any. A branch "" fills only a task that
// holds no branch: a task's branch is "" until the task takes it, and the daemon gives it once, so
// a write that names "" where the node holds a branch was made before the write that gave it and
// arrived after it, and the branch stays. Nothing else of a held task changes, and a written task
// the node does not hold adds none.
func filledTasks(held json.RawMessage, written []PlanTask) ([]PlanTask, bool, error) {
	var tasks []PlanTask
	if err := json.Unmarshal(held, &tasks); err != nil {
		return nil, false, fmt.Errorf("decode the tasks a plan holds: %w", err)
	}
	carried := make(map[string]PlanTask, len(written))
	for _, task := range written {
		carried[task.ID] = task
	}
	filled := false
	for index := range tasks {
		task := &tasks[index]
		from, named := carried[task.ID]
		if !named {
			continue
		}
		if from.Merges != nil && (task.Merges == nil || *task.Merges != *from.Merges) {
			task.Merges, filled = from.Merges, true
		}
		if from.Branch != nil && (task.Branch == nil || (*from.Branch != "" && *task.Branch != *from.Branch)) {
			task.Branch, filled = from.Branch, true
		}
	}
	return tasks, filled, nil
}

// statedAttribute is the attribute called name among stated, which holds one of each a write
// states, and the zero attribute where it holds none.
func statedAttribute(stated []attribute, name string) attribute {
	for _, attribute := range stated {
		if attribute.name == name {
			return attribute
		}
	}
	return attribute{}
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
	stated := []attribute{{AttributeIssue, write.Issue, write.Issue}}
	if write.Project != nil && *write.Project != "" {
		stated = append(stated, attribute{AttributeProject, *write.Project, *write.Project})
	}

	if write.Generation == nil {
		return "", nil, refusal(ErrPlanInput, "generation is required: the run of the issue the plan is of")
	}
	if generation := *write.Generation; generation < 1 {
		return "", nil, refusal(ErrPlanInput, "generation %d is no run of an issue: an issue's generation counts from 1", generation)
	}
	stated = append(stated, attribute{AttributeGeneration, *write.Generation, strconv.FormatInt(*write.Generation, 10)})

	if write.Source == nil || *write.Source == "" {
		return "", nil, refusal(ErrPlanInput, "source is required: one of %s", strings.Join(planSources, ", "))
	}
	source := *write.Source
	if !slices.Contains(planSources, source) {
		return "", nil, refusal(ErrPlanInput, "source %q is not a source of a plan: one of %s", source, strings.Join(planSources, ", "))
	}
	stated = append(stated, attribute{AttributeSource, source, source})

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
			attribute{AttributeArtifactID, "", ""},
			attribute{AttributeVersion, int64(0), "0"})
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
			attribute{AttributeArtifactID, canonical, canonical},
			attribute{AttributeVersion, int64(document.Version), strconv.Itoa(document.Version)})
	}

	if write.Tasks == nil {
		return "", nil, refusal(ErrPlanInput, "tasks is required: a list of tasks, each {id, steps}")
	}
	if len(write.Tasks) == 0 {
		return "", nil, refusal(ErrPlanInput, "tasks is empty: a plan has at least one task")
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
		if task.Needs == nil {
			continue
		}
		for _, need := range *task.Needs {
			if !named[need] {
				return "", nil, refusal(ErrPlanInput, "needs of task %s hold %q, which names no task of this plan: each need is the id of a task the plan holds", task.ID, need)
			}
		}
	}
	text, err := json.Marshal(write.Tasks)
	if err != nil {
		return "", nil, fmt.Errorf("encode the tasks of plan %s: %w", id, err)
	}
	stated = append(stated, attribute{AttributeTasks, json.RawMessage(text), string(text)})
	return id, stated, nil
}

// planAttributes is the node row's attributes as a plan reads them.
type planAttributes struct {
	Issue      string     `json:"issue"`
	Project    string     `json:"project"`
	Generation int64      `json:"generation"`
	Source     string     `json:"source"`
	ArtifactID string     `json:"artifact_id"`
	Version    int        `json:"version"`
	Tasks      []PlanTask `json:"tasks"`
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
		ID: id, Issue: held.Issue, Project: held.Project, Source: held.Source,
		Generation: held.Generation, Tasks: held.Tasks,
	}
	if held.ArtifactID != "" {
		plan.Document = &PlanDocument{ArtifactID: held.ArtifactID, Version: held.Version}
	}
	return plan, nil
}
