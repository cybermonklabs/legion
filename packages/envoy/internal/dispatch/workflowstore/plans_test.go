package workflowstore

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// The plan of an issue's run, a node of kind plan part of its issue, and the read of a project's
// finished issues: each with its plan, the rating of each retro with its reason, its time and its
// count of failed steps.

// defaultSteps is the line of steps of an issue whose owner gave no plan.
var defaultSteps = []string{"planner", "implementer", "tester", "reviewer", "acceptance:owner"}

// defaultPlan is the plan the daemon writes when the work of issue's generation starts and its
// owner gave none: the source default and one task default holding the default steps.
func defaultPlan(id, issue string, generation int64) PlanWrite {
	return PlanWrite{
		ID: id, Issue: issue, Generation: new(generation), Source: new(PlanSourceDefault),
		Tasks: []PlanTask{{ID: "default", Steps: slices.Clone(defaultSteps)}},
	}
}

// defaultPlanRead is the plan defaultPlan writes, as the store answers it: the source default, no
// document, one task default holding the default steps. It is written out, not read from the store,
// so a test compares the store's answer with a plan the store did not make.
func defaultPlanRead(id, issue string, generation int64) Plan {
	return Plan{ID: id, Issue: issue, Source: PlanSourceDefault, Generation: generation,
		Tasks: []PlanTask{{ID: "default", Steps: defaultSteps}}}
}

// putPlan writes one plan in a transaction of its own and commits it, as the route does.
func putPlan(t *testing.T, pool *store.Pool, write PlanWrite, at time.Time) Plan {
	t.Helper()
	written, err := tryPutPlan(pool, write, at)
	if err != nil {
		t.Fatalf("write plan %s: %v", write.ID, err)
	}
	return written
}

// tryPutPlan runs one plan write in a transaction of its own (committed).
func tryPutPlan(pool *store.Pool, write PlanWrite, at time.Time) (Plan, error) {
	return committed(pool, func(ctx context.Context, tx pgx.Tx) (Plan, error) {
		plan, _, err := PutPlan(ctx, tx, write, daemon, at)
		return plan, err
	})
}

// planText is a plan as one line, every field of it, so two plans compare whole and a difference
// prints whole.
func planText(plan Plan) string {
	document := "none"
	if plan.Document != nil {
		document = fmt.Sprintf("%q version %d", plan.Document.ArtifactID, plan.Document.Version)
	}
	return fmt.Sprintf("%s %s project %q gen %d %s document %s tasks %v", plan.ID, plan.Issue, plan.Project,
		plan.Generation, plan.Source, document, plan.Tasks)
}

// heldPlan reads plan id back from its node row, the row the read of a project takes it from.
func heldPlan(t *testing.T, pool *store.Pool, id string) Plan {
	t.Helper()
	var attributes []byte
	if err := pool.QueryRow(context.Background(),
		`select attributes from workflow_nodes where kind = $1 and id = $2`, KindPlan, id).Scan(&attributes); err != nil {
		t.Fatalf("read the node of plan %s: %v", id, err)
	}
	plan, err := planFrom(id, attributes)
	if err != nil {
		t.Fatal(err)
	}
	return plan
}

func TestClaimPlanStoreKeepsRevisionsOutOfTheRunPlan(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	seedOpenIssues(t, pool, 1, 1)
	const issue = "LEG-1"
	planID := uuid.NewString()
	write := func(id string, previous, version int, tasks []PlanTask) error {
		t.Helper()
		_, err := committed(pool, func(ctx context.Context, tx pgx.Tx) (ClaimPlan, error) {
			return PutClaimPlan(ctx, tx, issue, previous, ClaimPlan{ID: id, Version: version, Tasks: tasks}, daemon, minute(version))
		})
		return err
	}
	tasks := []PlanTask{
		{ID: "build", Steps: []string{"implementer", "reviewer"}},
		{ID: "join", Steps: []string{"tester"}, Needs: &[]string{"build"}},
	}
	if err := write(planID, 0, 1, tasks); err != nil {
		t.Fatal(err)
	}
	if err := write(uuid.NewString(), 1, 2, tasks); !errors.Is(err, ErrTaskStale) {
		t.Fatalf("another id could replace the claim plan: %v", err)
	}
	if err := write(planID, 0, 1, tasks); !errors.Is(err, ErrTaskStale) {
		t.Fatalf("a stale version was not refused: %v", err)
	}
	tasks[0].Needs = &[]string{"join"}
	if err := write(planID, 1, 2, tasks); !errors.Is(err, ErrPlanInput) {
		t.Fatalf("a cycle was not refused: %v", err)
	}
	tasks[0].Needs = &[]string{}
	tasks[0].Steps = []string{"reviewer", "implementer"}
	if err := write(planID, 1, 2, tasks); err != nil {
		t.Fatal(err)
	}
	claim, err := committed(pool, func(ctx context.Context, tx pgx.Tx) (*ClaimPlan, error) {
		return lockClaimPlan(ctx, tx, issue)
	})
	if err != nil || claim == nil || claim.ID != planID || claim.Version != 2 ||
		!slices.Equal(claim.Tasks[0].Steps, []string{"reviewer", "implementer"}) ||
		!slices.Equal(*claim.Tasks[1].Needs, []string{"build"}) {
		t.Fatalf("read the revised plan: %+v (%v)", claim, err)
	}
	if selected, err := NewestPlan(t.Context(), pool, issue); err != nil || selected != nil {
		t.Fatalf("a claim plan appeared in the execution plan selector: %+v (%v)", selected, err)
	}
	legion := putPlan(t, pool, defaultPlan(uuid.NewString(), issue, 1), minute(3))
	if selected, err := NewestPlan(t.Context(), pool, issue); err != nil || selected == nil || selected.ID != legion.ID {
		t.Fatalf("the ordinary plan interfered with the run plan: %+v (%v)", selected, err)
	}
}

// A plan is one node of kind plan, part of its issue by one relation tuple, holding its source, its
// run and its tasks, each attribute stated by one value tuple.
func TestAPlanIsANodePartOfItsIssue(t *testing.T) {
	pool := storetest.Open(t).Pool
	id := uuid.NewString()

	written := putPlan(t, pool, defaultPlan(id, "LEG-1", 1), minute(0))
	want := defaultPlanRead(id, "LEG-1", 1)
	if planText(written) != planText(want) {
		t.Fatalf("the write answers\n%s\nwant\n%s", planText(written), planText(want))
	}

	var kind, supertag string
	if err := pool.QueryRow(context.Background(), `select kind, supertag from workflow_nodes where id = $1`, id).Scan(&kind, &supertag); err != nil {
		t.Fatalf("read the plan's node: %v", err)
	}
	if kind != KindPlan || supertag != KindPlan {
		t.Fatalf("the plan's node is kind %q supertag %q, want %q for both", kind, supertag, KindPlan)
	}
	var partOf, tasks int
	for _, tuple := range wholeLog(t, pool) {
		if tuple.fromKind != KindPlan || tuple.fromID != id {
			t.Fatalf("the log holds a tuple from %s %s, want only the plan's", tuple.fromKind, tuple.fromID)
		}
		switch {
		case tuple.kind == RelationPartOf && tuple.toKind == KindIssue && tuple.toID == "LEG-1":
			partOf++
		case tuple.kind == AttributeTasks && tuple.toKind == KindValue:
			tasks++
			want := `[{"id":"default","steps":["planner","implementer","tester","reviewer","acceptance:owner"],` +
				`"guidance":{"skills":"","docs":""},"role_prompt":null}]`
			if tuple.toID != want {
				t.Fatalf("the tasks' tuple holds %s, want the JSON text %s", tuple.toID, want)
			}
		}
	}
	if partOf != 1 || tasks != 1 {
		t.Fatalf("the log holds %d part_of tuples and %d tasks tuples, want one of each", partOf, tasks)
	}
}

// PlanOfIssue reads the plan an issue holds under an id as the write answered it, and no plan for
// an id no plan has, nor for the id of another issue's plan.
func TestPlanOfIssueReadsThePlanItsIssueHolds(t *testing.T) {
	pool := storetest.Open(t).Pool
	id := uuid.NewString()
	written := putPlan(t, pool, defaultPlan(id, "LEG-1", 1), minute(0))

	held, found, err := PlanOfIssue(context.Background(), pool, "LEG-1", id)
	if err != nil || !found || planText(held) != planText(written) {
		t.Fatalf("the read of %s of LEG-1 answers %s (found %t, error %v), want %s", id, planText(held), found, err, planText(written))
	}
	for name, read := range map[string]struct{ issue, id string }{
		"the plan of another issue": {"LEG-2", id},
		"an id no plan has":         {"LEG-1", uuid.NewString()},
	} {
		if held, found, err := PlanOfIssue(context.Background(), pool, read.issue, read.id); err != nil || found {
			t.Errorf("the read of %s answers %s (found %t, error %v), want no plan", name, planText(held), found, err)
		}
	}
}

// The source, the document, the version and the tasks of a plan are one fact. A write of a version
// above the one the node holds replaces all four in one write, appending a value tuple for each,
// and a write at or below it changes nothing, appends nothing and answers the node as it stands,
// whatever generation, source and tasks it names. A default plan, which has no version, counts as
// version 0. The issue, the project and the generation are each set once, whatever the version.
// Each write is read back from the node.
func TestAPlanWriteOfAHigherVersionReplacesItsFact(t *testing.T) {
	pool := storetest.Open(t).Pool
	document := uuid.NewString()
	first := []PlanTask{{ID: "api", Steps: []string{"implementer", "reviewer"}}}
	second := []PlanTask{{ID: "api", Steps: []string{"implementer", "reviewer:fresh"}}, {ID: "docs", Steps: []string{"implementer"}}}
	other := []PlanTask{{ID: "docs", Steps: []string{"implementer", "tester"}}}

	owner := func(id string, version int, tasks []PlanTask) PlanWrite {
		return PlanWrite{
			ID: id, Issue: "LEG-1", Project: new("LEG"), Generation: new(int64(1)), Source: new(PlanSourceOwner),
			Document: PlanDocument{ArtifactID: document, Version: version}, Tasks: tasks,
		}
	}
	ownerHeld := func(id string, version int, tasks []PlanTask) Plan {
		return Plan{ID: id, Issue: "LEG-1", Project: "LEG", Generation: 1, Source: PlanSourceOwner,
			Document: &PlanDocument{ArtifactID: document, Version: version}, Tasks: tasks}
	}
	byDefault := func(id string) PlanWrite {
		write := defaultPlan(id, "LEG-1", 1)
		write.Project = new("LEG")
		return write
	}
	defaultHeld := func(id string) Plan {
		return Plan{ID: id, Issue: "LEG-1", Project: "LEG", Generation: 1, Source: PlanSourceDefault,
			Tasks: []PlanTask{{ID: "default", Steps: defaultSteps}}}
	}
	// planStep is one write of a case and the plan its node holds after it. replaced is whether the
	// write replaced the fact, appending the four value tuples of the plan it wants; a write after
	// the first that did not replace it appends nothing.
	type planStep struct {
		write    PlanWrite
		want     Plan
		replaced bool
	}

	for name, steps := range map[string]func(id string) []planStep{
		"version 2 after version 1 replaces the four fields": func(id string) []planStep {
			return []planStep{
				{write: owner(id, 1, first), want: ownerHeld(id, 1, first)},
				{write: owner(id, 2, second), want: ownerHeld(id, 2, second), replaced: true},
			}
		},
		"version 1 after version 2 changes nothing": func(id string) []planStep {
			return []planStep{
				{write: owner(id, 1, first), want: ownerHeld(id, 1, first)},
				{write: owner(id, 2, second), want: ownerHeld(id, 2, second), replaced: true},
				{write: owner(id, 1, other), want: ownerHeld(id, 2, second)},
			}
		},
		"the same version again changes nothing, also with other tasks": func(id string) []planStep {
			return []planStep{
				{write: owner(id, 1, first), want: ownerHeld(id, 1, first)},
				{write: owner(id, 2, second), want: ownerHeld(id, 2, second), replaced: true},
				{write: owner(id, 2, second), want: ownerHeld(id, 2, second)},
				{write: owner(id, 2, other), want: ownerHeld(id, 2, second)},
			}
		},
		"a default plan and then an owner's version 1": func(id string) []planStep {
			return []planStep{
				{write: byDefault(id), want: defaultHeld(id)},
				{write: owner(id, 1, first), want: ownerHeld(id, 1, first), replaced: true},
			}
		},
		"an owner's plan and then a default write of another generation changes nothing": func(id string) []planStep {
			elsewhere := byDefault(id)
			elsewhere.Generation = new(int64(10))
			return []planStep{
				{write: byDefault(id), want: defaultHeld(id)},
				{write: owner(id, 1, first), want: ownerHeld(id, 1, first), replaced: true},
				{write: elsewhere, want: ownerHeld(id, 1, first)},
			}
		},
		"a later version leaves the generation and the project the first write set": func(id string) []planStep {
			later := owner(id, 2, second)
			later.Generation, later.Project = new(int64(3)), new("OTHER")
			return []planStep{
				{write: owner(id, 1, first), want: ownerHeld(id, 1, first)},
				{write: later, want: ownerHeld(id, 2, second), replaced: true},
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			id := uuid.NewString()
			for index, step := range steps(id) {
				before := len(planLog(t, pool, id))
				at := minute(index)
				if answer := putPlan(t, pool, step.write, at); planText(answer) != planText(step.want) {
					t.Fatalf("write %d answers\n%s\nwant\n%s", index+1, planText(answer), planText(step.want))
				}
				if held := heldPlan(t, pool, id); planText(held) != planText(step.want) {
					t.Fatalf("after write %d the node holds\n%s\nwant\n%s", index+1, planText(held), planText(step.want))
				}
				if index == 0 {
					continue
				}
				var appended []string
				for _, tuple := range planLog(t, pool, id)[before:] {
					appended = append(appended, fmt.Sprintf("%s %s/%s at %s", tuple.kind, tuple.toKind, tuple.toID, tuple.at.UTC().Format(time.RFC3339)))
				}
				var want []string
				if step.replaced {
					tasks, err := json.Marshal(step.want.Tasks)
					if err != nil {
						t.Fatal(err)
					}
					var held PlanDocument
					if step.want.Document != nil {
						held = *step.want.Document
					}
					for _, value := range [][2]string{
						{AttributeSource, step.want.Source}, {AttributeArtifactID, held.ArtifactID},
						{AttributeVersion, strconv.Itoa(held.Version)}, {AttributeTasks, string(tasks)},
					} {
						want = append(want, fmt.Sprintf("%s %s/%s at %s", value[0], KindValue, value[1], at.Format(time.RFC3339)))
					}
				}
				if !slices.Equal(appended, want) {
					t.Fatalf("write %d appended %q, want %q", index+1, appended, want)
				}
			}
		})
	}
}

func TestAPlanWriteAtTheSameVersionFillsMissingTaskMetadata(t *testing.T) {
	pool := storetest.Open(t).Pool
	legacy := PlanWrite{
		ID: uuid.NewString(), Issue: "LEG-1", Generation: new(int64(1)), Source: new(PlanSourceOwner),
		Document: PlanDocument{ArtifactID: uuid.NewString(), Version: 2},
		Tasks: []PlanTask{
			{ID: "a", Steps: []string{"implementer"}, Attesters: &[]PlanAttester{{Task: "c", Place: 1}}},
			{ID: "c", Steps: []string{"tester"}, Needs: &[]string{"a"}},
		},
	}
	want := putPlan(t, pool, legacy, minute(0))
	otherDocument := legacy
	otherDocument.Document.ArtifactID = uuid.NewString()
	otherDocument.Tasks = []PlanTask{
		{ID: "a", BlockID: uuid.NewString(), Steps: []string{"implementer"}},
		{ID: "c", BlockID: uuid.NewString(), Steps: []string{"tester"}, Attesters: &[]PlanAttester{}},
	}
	unchanged := len(planLog(t, pool, legacy.ID))
	putPlan(t, pool, otherDocument, minute(1))
	if got := heldPlan(t, pool, legacy.ID); !reflect.DeepEqual(got, want) {
		t.Fatalf("the same version of another document left %+v, want %+v", got, want)
	}
	if after := len(planLog(t, pool, legacy.ID)); after != unchanged {
		t.Fatalf("the same version of another document appended %d tuples, want none", after-unchanged)
	}
	aBlock, cBlock := uuid.NewString(), uuid.NewString()
	identified := legacy
	identified.Tasks = []PlanTask{
		{ID: "c", BlockID: cBlock, Steps: []string{"reviewer"}},
		{ID: "a", BlockID: aBlock, Steps: []string{"implementer"}},
	}
	want.Tasks[0].BlockID, want.Tasks[1].BlockID = aBlock, cBlock
	if got := putPlan(t, pool, identified, minute(1)); !reflect.DeepEqual(got, want) {
		t.Fatalf("same-version enrichment answered %+v, want %+v", got, want)
	}

	attesters := legacy
	attesters.Tasks = []PlanTask{
		{ID: "a", Steps: []string{"implementer"}},
		{ID: "c", Steps: []string{"tester"}, Attesters: &[]PlanAttester{}},
	}
	want.Tasks[1].Attesters = &[]PlanAttester{}
	if got := putPlan(t, pool, attesters, minute(2)); !reflect.DeepEqual(got, want) {
		t.Fatalf("same-version attesters without block IDs answered %+v, want %+v", got, want)
	}

	before := len(planLog(t, pool, legacy.ID))
	putPlan(t, pool, legacy, minute(3))
	identified.Tasks[0].BlockID = uuid.NewString()
	putPlan(t, pool, identified, minute(4))
	identified.Document.Version--
	putPlan(t, pool, identified, minute(5))
	if got := heldPlan(t, pool, legacy.ID); !reflect.DeepEqual(got, want) {
		t.Fatalf("reordered writes left %+v, want %+v", got, want)
	}
	if after := len(planLog(t, pool, legacy.ID)); after != before {
		t.Fatalf("reordered writes appended %d tuples, want none", after-before)
	}
}

// A plan made with the source default holds its document and version empty, and holds no
// document, so a later owner's write of the same id leaves no part of the default beside its own
// fact: the owner's version, above the default's 0, replaces the source, the document, the version
// and the tasks whole (TestAPlanWriteOfAHigherVersionReplacesItsFact), and the write, a later write
// of the same default plan and the read of the project all answer the owner's plan as it was
// written, with no default task and no default source left in it.
func TestADefaultPlanTakesALaterOwnersPlanWhole(t *testing.T) {
	pool := storetest.Open(t).Pool
	closed := t0.Add(time.Hour)
	seedIssues(t, pool, "LEG", seededIssue{"LEG-1", "done", &closed})
	id := uuid.NewString()
	first := putPlan(t, pool, defaultPlan(id, "LEG-1", 1), minute(0))
	if want := defaultPlanRead(id, "LEG-1", 1); planText(first) != planText(want) {
		t.Fatalf("the default plan answers\n%s\nwant\n%s", planText(first), planText(want))
	}

	ownersPlan := PlanWrite{
		ID: id, Issue: "LEG-1", Generation: new(int64(1)), Source: new(PlanSourceOwner),
		Document: PlanDocument{ArtifactID: uuid.NewString(), Version: 3},
		Tasks:    []PlanTask{{ID: "ui", Steps: []string{"implementer"}}, {ID: "api", Steps: []string{"implementer", "reviewer"}}},
	}
	want := Plan{ID: id, Issue: "LEG-1", Source: PlanSourceOwner, Generation: 1, Document: &ownersPlan.Document, Tasks: ownersPlan.Tasks}
	if owner := putPlan(t, pool, ownersPlan, minute(1)); planText(owner) != planText(want) {
		t.Fatalf("a later owner's write answers\n%s\nwant the owner's plan whole\n%s", planText(owner), planText(want))
	}
	// A default write after the owner's plan is at a lower version: it changes nothing and
	// appends no tuple.
	before := wholeLog(t, pool)
	if again := putPlan(t, pool, defaultPlan(id, "LEG-1", 1), minute(2)); planText(again) != planText(want) {
		t.Fatalf("the default plan written again answers\n%s\nwant the owner's\n%s", planText(again), planText(want))
	}
	if after := wholeLog(t, pool); len(after) != len(before) {
		t.Fatalf("the default write after the owner's plan appended %d tuples, want none", len(after)-len(before))
	}

	read, err := ProjectPlans(context.Background(), pool, "LEG", Window{}, PlansFilter{})
	if err != nil {
		t.Fatalf("read the plans of LEG: %v", err)
	}
	if len(read.Issues) != 1 || read.Issues[0].Plan == nil || planText(*read.Issues[0].Plan) != planText(want) {
		t.Fatalf("the read lists %+v, want LEG-1 with the owner's plan\n%s", read.Issues, planText(want))
	}
}

func TestIssuePlansDatesADefaultPlanWhenItPassedOverTheOwnersPlan(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	const issue = "LEG-1"
	seedIssues(t, pool, "LEG", seededIssue{issue, "todo", nil})
	id := uuid.NewString()
	putPlan(t, pool, defaultPlan(id, issue, 1), minute(0))
	putPlan(t, pool, PlanWrite{
		ID: id, Issue: issue, Generation: new(int64(1)), Source: new(PlanSourceOwner),
		Document: PlanDocument{ArtifactID: uuid.NewString(), Version: 3},
		Tasks:    []PlanTask{{ID: "ui", Steps: []string{"implementer"}}},
	}, minute(1))
	selectedAt := minute(2)
	fallback := defaultPlan(id, issue, 1)
	fallback.PassesOverOwner = true
	putPlan(t, pool, fallback, selectedAt)
	enriched := defaultPlan(id, issue, 1)
	enriched.Tasks[0].Attesters = &[]PlanAttester{}
	putPlan(t, pool, enriched, minute(3))

	plans, err := IssuesPlans(t.Context(), pool, []string{issue})
	if err != nil {
		t.Fatal(err)
	}
	selected := plans[issue].SelectedPlan()
	if selected == nil || selected.Plan.Source != PlanSourceDefault || !selected.Made.Equal(selectedAt) {
		t.Fatalf("want the default plan's selection at %v, got %+v", selectedAt, selected)
	}
}

// planLog is every tuple of the log stated about plan id, in the order it was appended.
func planLog(t *testing.T, pool *store.Pool, id string) []loggedTuple {
	t.Helper()
	var stated []loggedTuple
	for _, tuple := range wholeLog(t, pool) {
		if tuple.fromKind == KindPlan && tuple.fromID == id {
			stated = append(stated, tuple)
		}
	}
	return stated
}

// A value outside its form is refused ErrPlanInput, naming the field, and writes nothing.
func TestAPlanWriteRefusesAValueOutsideItsForm(t *testing.T) {
	pool := storetest.Open(t).Pool
	for name, change := range map[string]func(*PlanWrite){
		"source mine":               func(write *PlanWrite) { write.Source = new("mine") },
		"source left out":           func(write *PlanWrite) { write.Source = nil },
		"generation 0":              func(write *PlanWrite) { write.Generation = new(int64(0)) },
		"generation left out":       func(write *PlanWrite) { write.Generation = nil },
		"tasks left out":            func(write *PlanWrite) { write.Tasks = nil },
		"tasks empty":               func(write *PlanWrite) { write.Tasks = []PlanTask{} },
		"task Default":              func(write *PlanWrite) { write.Tasks[0].ID = "Default" },
		"task twice":                func(write *PlanWrite) { write.Tasks = append(write.Tasks, write.Tasks[0]) },
		"steps empty":               func(write *PlanWrite) { write.Tasks[0].Steps = nil },
		"steps Planner":             func(write *PlanWrite) { write.Tasks[0].Steps[0] = "Planner" },
		"steps with a blank key":    func(write *PlanWrite) { write.Tasks[0].Steps[4] = "acceptance:" },
		"artifact_id of default":    func(write *PlanWrite) { write.Document = PlanDocument{ArtifactID: uuid.NewString()} },
		"version of default":        func(write *PlanWrite) { write.Document = PlanDocument{Version: 1} },
		"artifact_id of owner none": func(write *PlanWrite) { write.Source, write.Document = new(PlanSourceOwner), PlanDocument{Version: 1} },
		"artifact_id not a uuid": func(write *PlanWrite) {
			write.Source, write.Document = new(PlanSourceOwner), PlanDocument{ArtifactID: "plan-md", Version: 1}
		},
		"version of owner none": func(write *PlanWrite) {
			write.Source, write.Document = new(PlanSourceOwner), PlanDocument{ArtifactID: uuid.NewString()}
		},
		"id":    func(write *PlanWrite) { write.ID = "not-a-uuid" },
		"issue": func(write *PlanWrite) { write.Issue = "" },
	} {
		t.Run(name, func(t *testing.T) {
			write := defaultPlan(uuid.NewString(), "LEG-1", 1)
			change(&write)
			_, err := tryPutPlan(pool, write, minute(0))
			if !errors.Is(err, ErrPlanInput) {
				t.Fatalf("the write answered %v, want %v", err, ErrPlanInput)
			}
			if field := strings.Fields(name)[0]; !strings.Contains(err.Error(), field) {
				t.Errorf("the refusal %q does not name %s", err, field)
			}
		})
	}
	if log := wholeLog(t, pool); len(log) != 0 {
		t.Fatalf("the refused writes left %d tuples, want none", len(log))
	}
}

// A step of a plan names the role of the step records its runs make, the part before its `:key`,
// so a plan takes a step where a record takes its role and refuses it where a record refuses that
// role: a role of 32 characters is taken by both, one of 33 or one outside the record's grammar
// is refused by both, the plan's refusal ErrPlanInput naming the step and its role.
func TestAPlanStepTakesTheRolesAStepRecordTakes(t *testing.T) {
	pool := storetest.Open(t).Pool
	longest, over := strings.Repeat("r", 32), strings.Repeat("r", 33)
	for _, row := range []struct{ step, role string }{
		{longest, longest},
		{longest + ":owner", longest},
		{over, over},
		{over + ":owner", over},
		{"9planner", "9planner"},
		{"Planner:owner", "Planner"},
	} {
		t.Run(row.step, func(t *testing.T) {
			plan := defaultPlan(uuid.NewString(), "LEG-1", 1)
			plan.Tasks[0].Steps = []string{row.step}
			_, planRefusal := tryPutPlan(pool, plan, minute(0))
			record := implementer(uuid.NewString())
			record.Role = new(row.role)
			_, recordRefusal := tryPut(pool, record, minute(0))
			if recordRefusal != nil && !errors.Is(recordRefusal, ErrStepInput) {
				t.Fatalf("a record of role %q answered %v, want nil or %v", row.role, recordRefusal, ErrStepInput)
			}
			if (planRefusal == nil) != (recordRefusal == nil) {
				t.Fatalf("a plan of step %q answered %v and a record of its role %q %v: want both taken or both refused",
					row.step, planRefusal, row.role, recordRefusal)
			}
			if planRefusal == nil {
				return
			}
			if message := planRefusal.Error(); !errors.Is(planRefusal, ErrPlanInput) ||
				!strings.Contains(message, strconv.Quote(row.step)) || !strings.Contains(message, strconv.Quote(row.role)) {
				t.Fatalf("a plan of step %q answered %v, want %v naming the step and its role %q", row.step, planRefusal, ErrPlanInput, row.role)
			}
		})
	}
}

// An id the plan of one issue holds is refused ErrPlanOtherIssue to a write naming another issue.
func TestAPlanIDOfAnotherIssueIsRefused(t *testing.T) {
	pool := storetest.Open(t).Pool
	id := uuid.NewString()
	putPlan(t, pool, defaultPlan(id, "LEG-1", 1), minute(0))
	before := wholeLog(t, pool)

	_, err := tryPutPlan(pool, defaultPlan(id, "LEG-2", 1), minute(1))
	if !errors.Is(err, ErrPlanOtherIssue) || !strings.Contains(err.Error(), "LEG-1") || !strings.Contains(err.Error(), "LEG-2") {
		t.Fatalf("the write answered %v, want %v naming LEG-1 and LEG-2", err, ErrPlanOtherIssue)
	}
	if after := wholeLog(t, pool); len(after) != len(before) {
		t.Fatalf("the refused write appended %d tuples, want none", len(after)-len(before))
	}
}

// A plan is part of its issue as each step record is, and the read of the issue's steps lists the
// records alone: the plan of each of its two runs is no step.
func TestTheStepsOfAnIssueListNoPlan(t *testing.T) {
	pool := storetest.Open(t).Pool
	putPlan(t, pool, defaultPlan(uuid.NewString(), "LEG-1", 1), minute(0))
	planner := stepRun(t, pool, "LEG-1", StepKindStep, "planner", 1, 1, new(minute(0)), new(minute(5)), ResultPassed)
	putPlan(t, pool, defaultPlan(uuid.NewString(), "LEG-1", 2), minute(10))
	reviewer := stepRun(t, pool, "LEG-1", StepKindStep, "reviewer", 4, 2, new(minute(10)), nil, "")

	steps := issueSteps(t, pool, "LEG-1")
	listed := make([]string, len(steps))
	for index, step := range steps {
		listed[index] = step.Kind + " " + step.Role + " " + step.ID
	}
	if want := []string{"step planner " + planner, "step reviewer " + reviewer}; !slices.Equal(listed, want) {
		t.Fatalf("the steps of LEG-1 are %v, want the two step records alone, %v", listed, want)
	}
}

// seedIssues writes project and its issues straight into the tables, each with its status and, for
// one that is closed, the moment it closed.
func seedIssues(t *testing.T, pool *store.Pool, project string, issues ...seededIssue) {
	t.Helper()
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `insert into projects (key, name, default_assignee) values ($1, $1, 'alice') on conflict do nothing`, project); err != nil {
		t.Fatalf("seed project %s: %v", project, err)
	}
	for _, issue := range issues {
		_, number, _ := strings.Cut(issue.key, "-")
		if _, err := pool.Exec(ctx, `
			insert into issues (key, project_key, number, title, status, closed_at, created_by, rank)
			values ($1, $2, $3::int, $4, $5, $6, '{"kind":"user","id":"alice"}', 'U' || $3)
		`, issue.key, project, number, "Title of "+issue.key, issue.status, issue.closed); err != nil {
			t.Fatalf("seed issue %s: %v", issue.key, err)
		}
	}
}

type seededIssue struct {
	key, status string
	closed      *time.Time
}

// stepRun writes one run of one step of issue: its identity, and the start and end that are not nil.
func stepRun(t *testing.T, pool *store.Pool, issue, kind, role string, place int, generation int64,
	started, ended *time.Time, result string) string {
	t.Helper()
	id := uuid.NewString()
	write := StepWrite{
		ID: id, Issue: issue, Task: new("default"), Place: new(place), Kind: new(kind), Role: new(role),
		Generation: new(generation), StartedAt: started, EndedAt: ended,
	}
	if result != "" {
		write.Result = new(result)
	}
	if result == ResultFailed {
		write.ReturnedTo = new(2)
	}
	put(t, pool, write, minute(0))
	return id
}

// ratedRetro writes the retro of issue's generation, from start to end, rated with its reason.
func ratedRetro(t *testing.T, pool *store.Pool, issue string, generation int64, started, ended time.Time, rating int, reason string) string {
	t.Helper()
	id := stepRun(t, pool, issue, StepKindRetro, "implementer", 0, generation, &started, &ended, ResultPassed)
	write := rated(retroOf(id), rating, reason)
	write.Issue, write.Generation = issue, new(generation)
	put(t, pool, write, ended)
	return id
}

// issuePlanText is one issue of the read as one line, every field of it, its plan whole and its
// times in UTC, so two issues compare whole and a difference prints whole.
func issuePlanText(issue IssuePlan) string {
	moment := func(at *time.Time) string {
		if at == nil {
			return "-"
		}
		return at.UTC().Format(time.RFC3339Nano)
	}
	plan := "none"
	if issue.Plan != nil {
		plan = planText(*issue.Plan)
	}
	ratings := make([]string, len(issue.Ratings))
	for index, rating := range issue.Ratings {
		ratings[index] = fmt.Sprintf("%d %q %s %s", rating.Rating, rating.Reason, rating.StepID, moment(rating.EndedAt))
	}
	return fmt.Sprintf("%s %q closed %s plan %s ratings %v from %s to %s failed %d variant %s", issue.Issue, issue.Title,
		issue.ClosedAt.UTC().Format(time.RFC3339Nano), plan, ratings, moment(issue.StartedAt), moment(issue.EndedAt), issue.FailedSteps,
		variantText(issue.Experiment))
}

// variantText is an experiment and its variant as experiment/variant, or none.
func variantText(drawn *StepExperiment) string {
	if drawn == nil {
		return "none"
	}
	return drawn.Experiment + "/" + drawn.Variant
}

// The read of a project lists each issue of it that is done and closed, newest close first, with
// its plan, the rating of its retro, the first start and the last end of its records, its count of
// failed steps of kind step, and the experiment and the variant the records of its newest run name,
// all in one statement: a failed retro and a failed merge are no failed step, and no record here
// names an experiment, so each issue reads none. An issue still open, an issue done with no close,
// an issue closed that is not done, an issue of another project, LEGX's among them though its key
// starts with LEG, and a record of another issue are not read into it; a finished issue Legion
// never ran is listed with no plan, no rating, no time and no failed step. A read by key answers the
// issues it names, of any project and any status, each finished one as the read of its project does.
func TestProjectPlansListsEachFinishedIssueInOneStatement(t *testing.T) {
	pool := storetest.Open(t).Pool
	closedFirst, closedSecond, closedThird := t0.Add(time.Hour), t0.Add(2*time.Hour), t0.Add(3*time.Hour)
	seedIssues(t, pool, "LEG",
		seededIssue{"LEG-1", "done", &closedSecond},
		seededIssue{"LEG-2", "done", &closedThird},
		seededIssue{"LEG-3", "in_progress", nil},
		seededIssue{"LEG-4", "done", &closedFirst},
		seededIssue{"LEG-5", "done", nil},
		seededIssue{"LEG-6", "in_progress", &closedThird},
	)
	seedIssues(t, pool, "OTH", seededIssue{"OTH-1", "done", &closedThird})
	seedIssues(t, pool, "LEGX", seededIssue{"LEGX-1", "done", &closedSecond})

	planOne, planTwo := uuid.NewString(), uuid.NewString()
	putPlan(t, pool, defaultPlan(planOne, "LEG-1", 1), minute(0))
	stepRun(t, pool, "LEG-1", StepKindStep, "planner", 1, 1, new(minute(0)), new(minute(5)), ResultPassed)
	stepRun(t, pool, "LEG-1", StepKindStep, "tester", 3, 1, new(minute(6)), new(minute(9)), ResultFailed)
	stepRun(t, pool, "LEG-1", StepKindStep, "reviewer", 4, 1, new(minute(10)), new(minute(15)), ResultFailed)
	stepRun(t, pool, "LEG-1", StepKindRetro, "implementer", 0, 1, new(minute(16)), new(minute(18)), ResultFailed)
	retroOne := ratedRetro(t, pool, "LEG-1", 1, minute(20), minute(22), 4, "The tester found the bug.")
	stepRun(t, pool, "LEG-1", StepKindMerge, "merger", 0, 1, nil, new(minute(25)), ResultFailed)
	stepRun(t, pool, "LEG-1", StepKindMerge, "merger", 0, 1, nil, new(minute(30)), ResultPassed)

	putPlan(t, pool, defaultPlan(planTwo, "LEG-2", 1), minute(60))
	stepRun(t, pool, "LEG-2", StepKindStep, "planner", 1, 1, new(minute(60)), new(minute(70)), ResultPassed)
	retroTwo := ratedRetro(t, pool, "LEG-2", 1, minute(71), minute(72), 5, "The plan fit the work.")
	stepRun(t, pool, "LEG-2", StepKindMerge, "merger", 0, 1, nil, new(minute(75)), ResultPassed)

	planOpen, planOther := uuid.NewString(), uuid.NewString()
	putPlan(t, pool, defaultPlan(planOpen, "LEG-3", 1), minute(80))
	stepRun(t, pool, "LEG-3", StepKindStep, "planner", 1, 1, new(minute(80)), new(minute(85)), ResultFailed)
	putPlan(t, pool, defaultPlan(planOther, "OTH-1", 1), minute(80))
	stepRun(t, pool, "OTH-1", StepKindStep, "reviewer", 4, 1, new(minute(80)), new(minute(85)), ResultFailed)
	putPlan(t, pool, defaultPlan(uuid.NewString(), "LEGX-1", 1), minute(90))
	stepRun(t, pool, "LEGX-1", StepKindStep, "reviewer", 4, 1, new(minute(90)), new(minute(95)), ResultFailed)

	counter := &storetest.StatementCounter{}
	read, err := ProjectPlans(context.Background(), storetest.Traced(t, pool, counter, nil), "LEG", Window{}, PlansFilter{})
	if err != nil {
		t.Fatalf("read the plans of LEG: %v", err)
	}
	if sent := counter.Count(); sent != 1 {
		t.Fatalf("the read sent %d statements, want one for the whole project", sent)
	}
	want := []IssuePlan{
		{Issue: "LEG-2", Title: "Title of LEG-2", ClosedAt: closedThird,
			Plan:      new(defaultPlanRead(planTwo, "LEG-2", 1)),
			Ratings:   []Rating{{Rating: 5, Reason: "The plan fit the work.", StepID: retroTwo, EndedAt: new(minute(72))}},
			StartedAt: new(minute(60)), EndedAt: new(minute(75)), FailedSteps: 0},
		{Issue: "LEG-1", Title: "Title of LEG-1", ClosedAt: closedSecond,
			Plan:      new(defaultPlanRead(planOne, "LEG-1", 1)),
			Ratings:   []Rating{{Rating: 4, Reason: "The tester found the bug.", StepID: retroOne, EndedAt: new(minute(22))}},
			StartedAt: new(minute(0)), EndedAt: new(minute(30)), FailedSteps: 2},
		{Issue: "LEG-4", Title: "Title of LEG-4", ClosedAt: closedFirst},
	}
	got := make([]string, len(read.Issues))
	for index, issue := range read.Issues {
		got[index] = issuePlanText(issue)
	}
	wanted := make([]string, len(want))
	for index, issue := range want {
		wanted[index] = issuePlanText(issue)
	}
	if !slices.Equal(got, wanted) {
		t.Fatalf("the read lists\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(wanted, "\n"))
	}

	other, err := ProjectPlans(context.Background(), pool, "LEGX", Window{}, PlansFilter{})
	if err != nil {
		t.Fatalf("read the plans of LEGX: %v", err)
	}
	if len(other.Issues) != 1 || other.Issues[0].Issue != "LEGX-1" || other.Issues[0].FailedSteps != 1 {
		t.Fatalf("the read of LEGX lists %+v, want LEGX-1 alone with its failed step", other.Issues)
	}

	byKey, err := PlansOfIssues(context.Background(), storetest.Traced(t, pool, counter, nil), []string{"LEG-3", "LEG-4", "OTH-1", "LEG-1", "LEG-2"}, nil)
	if err != nil {
		t.Fatalf("read the plans of five issues by key: %v", err)
	}
	if sent := counter.Count(); sent != 2 {
		t.Fatalf("the read by key sent %d statements, want one for every issue", sent-1)
	}
	got = got[:0]
	for _, issue := range byKey {
		got = append(got, issuePlanText(issue))
		if at := slices.IndexFunc(read.Issues, func(listed IssuePlan) bool { return listed.Issue == issue.Issue }); at >= 0 && !reflect.DeepEqual(issue, read.Issues[at]) {
			t.Errorf("the read by key answers %s as %+v, and the read of its project as %+v", issue.Issue, issue, read.Issues[at])
		}
	}
	slices.Sort(got)
	wanted = append(wanted,
		issuePlanText(IssuePlan{Issue: "LEG-3", Title: "Title of LEG-3", Plan: new(defaultPlanRead(planOpen, "LEG-3", 1)),
			StartedAt: new(minute(80)), EndedAt: new(minute(85)), FailedSteps: 1}),
		issuePlanText(IssuePlan{Issue: "OTH-1", Title: "Title of OTH-1", ClosedAt: closedThird, Plan: new(defaultPlanRead(planOther, "OTH-1", 1)),
			StartedAt: new(minute(80)), EndedAt: new(minute(85)), FailedSteps: 1}))
	slices.Sort(wanted)
	if !slices.Equal(got, wanted) {
		t.Fatalf("the read by key answers\n%s\nwant each issue once, whatever its project and its status\n%s", strings.Join(got, "\n"), strings.Join(wanted, "\n"))
	}
}

// Two issues of one project that closed at one moment are each listed once and whole: each with
// its own plan, its own rating, its own time and its own count of failed steps, however the rows of
// the two come out of the statement. The read is compared by issue, since the contract orders only
// by the close. The owner's plan of LEG-2 names its document at version 1, the first version, and
// three tasks in neither order of their ids, which the write answers and the read lists as they were
// written; each expected plan is written out here, not taken from what the store answered.
func TestProjectPlansListsTwoIssuesClosedAtOneMomentWhole(t *testing.T) {
	pool := storetest.Open(t).Pool
	closed := t0.Add(5 * time.Hour)
	seedIssues(t, pool, "LEG", seededIssue{"LEG-1", "done", &closed}, seededIssue{"LEG-2", "done", &closed})

	planOne, planTwo, document := uuid.NewString(), uuid.NewString(), uuid.NewString()
	putPlan(t, pool, defaultPlan(planOne, "LEG-1", 1), minute(0))
	stepRun(t, pool, "LEG-1", StepKindStep, "planner", 1, 1, new(minute(0)), new(minute(5)), ResultPassed)
	stepRun(t, pool, "LEG-1", StepKindStep, "reviewer", 4, 1, new(minute(6)), new(minute(9)), ResultFailed)
	retroOne := ratedRetro(t, pool, "LEG-1", 1, minute(10), minute(12), 3, "The review came late.")
	stepRun(t, pool, "LEG-1", StepKindMerge, "merger", 0, 1, nil, new(minute(15)), ResultPassed)

	ownersPlan := Plan{ID: planTwo, Issue: "LEG-2", Source: PlanSourceOwner, Generation: 2, Document: &PlanDocument{ArtifactID: document, Version: 1},
		Tasks: []PlanTask{{ID: "ui", Steps: []string{"implementer", "tester"}}, {ID: "api", Steps: []string{"implementer"}}, {ID: "docs", Steps: []string{"writer", "implementer"}}}}
	written := putPlan(t, pool, PlanWrite{
		ID: planTwo, Issue: "LEG-2", Generation: new(int64(2)), Source: new(PlanSourceOwner), Document: PlanDocument{ArtifactID: document, Version: 1},
		Tasks: []PlanTask{{ID: "ui", Steps: []string{"implementer", "tester"}}, {ID: "api", Steps: []string{"implementer"}}, {ID: "docs", Steps: []string{"writer", "implementer"}}},
	}, minute(20))
	if planText(written) != planText(ownersPlan) {
		t.Errorf("the owner's plan write answers\n%s\nwant\n%s", planText(written), planText(ownersPlan))
	}
	stepRun(t, pool, "LEG-2", StepKindStep, "implementer", 1, 2, new(minute(20)), new(minute(25)), ResultPassed)
	stepRun(t, pool, "LEG-2", StepKindStep, "tester", 2, 2, new(minute(26)), new(minute(28)), ResultFailed)
	stepRun(t, pool, "LEG-2", StepKindStep, "tester", 2, 2, new(minute(29)), new(minute(31)), ResultFailed)
	retroTwo := ratedRetro(t, pool, "LEG-2", 2, minute(32), minute(33), 5, "Two tasks fit the work.")
	stepRun(t, pool, "LEG-2", StepKindMerge, "merger", 0, 2, nil, new(minute(40)), ResultPassed)

	read, err := ProjectPlans(context.Background(), pool, "LEG", Window{}, PlansFilter{})
	if err != nil {
		t.Fatalf("read the plans of LEG: %v", err)
	}
	got := make([]string, len(read.Issues))
	for index, issue := range read.Issues {
		got[index] = issuePlanText(issue)
	}
	slices.Sort(got)
	want := []string{
		issuePlanText(IssuePlan{Issue: "LEG-1", Title: "Title of LEG-1", ClosedAt: closed,
			Plan:      new(defaultPlanRead(planOne, "LEG-1", 1)),
			Ratings:   []Rating{{Rating: 3, Reason: "The review came late.", StepID: retroOne, EndedAt: new(minute(12))}},
			StartedAt: new(minute(0)), EndedAt: new(minute(15)), FailedSteps: 1}),
		issuePlanText(IssuePlan{Issue: "LEG-2", Title: "Title of LEG-2", ClosedAt: closed, Plan: &ownersPlan,
			Ratings:   []Rating{{Rating: 5, Reason: "Two tasks fit the work.", StepID: retroTwo, EndedAt: new(minute(33))}},
			StartedAt: new(minute(20)), EndedAt: new(minute(40)), FailedSteps: 2}),
	}
	if !slices.Equal(got, want) {
		t.Fatalf("the read lists\n%s\nwant each issue once\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// The plan is the newest node of the issue, the one of the highest generation, whatever its source,
// whatever order the plans were made and written in and however their generations sort as text and
// their ids sort, and every retro's rating is listed, in the order the retros ran: three, whose
// scores and reasons are each in neither ascending nor descending order that way, so no sort of
// the ratings by either is the run order.
func TestProjectPlansTakesTheNewestPlanAndEveryRating(t *testing.T) {
	pool := storetest.Open(t).Pool
	closed := t0.Add(5 * time.Hour)
	seedIssues(t, pool, "LEG", seededIssue{"LEG-1", "done", &closed})
	// Four plans, written in the order of generations 10, 40, 2 and 9. As written, their
	// generations, their generations as text ("10", "40", "2", "9"), the minutes they were made
	// (75, 50, 100, 0) and their ids are each in neither ascending nor descending order, and the
	// newest, generation 40, is the first or the last of none of these orders but its generation's,
	// so a read that took the plan made first or last, the least or the greatest id, or the first
	// or the last generation as text lists another plan. The newest is the issue's one default
	// plan, of a run whose owner gave none, and the three older plans are its owner's, each with
	// tasks of its own, so a read that took an owner's plan over a default one lists another too.
	newestID := "50000000-0000-4000-8000-000000000000"
	putPlan(t, pool, PlanWrite{
		ID: "30000000-0000-4000-8000-000000000000", Issue: "LEG-1", Generation: new(int64(10)), Source: new(PlanSourceOwner),
		Document: PlanDocument{ArtifactID: uuid.NewString(), Version: 3}, Tasks: []PlanTask{{ID: "docs", Steps: []string{"writer"}}},
	}, minute(75))
	putPlan(t, pool, defaultPlan(newestID, "LEG-1", 40), minute(50))
	putPlan(t, pool, PlanWrite{
		ID: "90000000-0000-4000-8000-000000000000", Issue: "LEG-1", Generation: new(int64(2)), Source: new(PlanSourceOwner),
		Document: PlanDocument{ArtifactID: uuid.NewString(), Version: 1}, Tasks: []PlanTask{{ID: "api", Steps: []string{"implementer"}}},
	}, minute(100))
	putPlan(t, pool, PlanWrite{
		ID: "10000000-0000-4000-8000-000000000000", Issue: "LEG-1", Generation: new(int64(9)), Source: new(PlanSourceOwner),
		Document: PlanDocument{ArtifactID: uuid.NewString(), Version: 2},
		Tasks:    []PlanTask{{ID: "ui", Steps: []string{"implementer", "reviewer"}}, {ID: "api", Steps: []string{"implementer"}}},
	}, minute(0))
	third := ratedRetro(t, pool, "LEG-1", 9, minute(200), minute(201), 4, "Two tasks were one.")
	second := ratedRetro(t, pool, "LEG-1", 2, minute(120), minute(121), 1, "The plan was late.")
	first := ratedRetro(t, pool, "LEG-1", 1, minute(20), minute(22), 3, "The review came late.")

	read, err := ProjectPlans(context.Background(), pool, "LEG", Window{}, PlansFilter{})
	if err != nil {
		t.Fatalf("read the plans of LEG: %v", err)
	}
	if len(read.Issues) != 1 || read.Issues[0].Plan == nil {
		t.Fatalf("the read lists %d issues, want LEG-1 with a plan", len(read.Issues))
	}
	newest := defaultPlanRead(newestID, "LEG-1", 40)
	if plan := read.Issues[0].Plan; planText(*plan) != planText(newest) {
		t.Fatalf("the plan of LEG-1 is\n%s\nwant the default plan of generation 40\n%s", planText(*plan), planText(newest))
	}
	want := IssuePlan{Issue: "LEG-1", Title: "Title of LEG-1", ClosedAt: closed, Plan: &newest,
		Ratings: []Rating{
			{Rating: 3, Reason: "The review came late.", StepID: first, EndedAt: new(minute(22))},
			{Rating: 1, Reason: "The plan was late.", StepID: second, EndedAt: new(minute(121))},
			{Rating: 4, Reason: "Two tasks were one.", StepID: third, EndedAt: new(minute(201))},
		},
		StartedAt: new(minute(20)), EndedAt: new(minute(201))}
	if got := issuePlanText(read.Issues[0]); got != issuePlanText(want) {
		t.Fatalf("the read lists\n%s\nwant each retro's own rating, reason and end, in the order they ran\n%s", got, issuePlanText(want))
	}
}

// Of plans of one generation the read takes the one made last, and of those made at one moment
// the one of the greatest id. The daemon writes one plan of a generation, under the id it derives
// from the issue and the generation (the workflow's PlanID), so it never writes two; the route
// takes any uuid, so the read holds to one plan of a generation whatever the store holds, and these
// plans, each with the default plan's body (defaultPlan) under an id no derivation gives, are the
// store's case and not the daemon's. LEG-1's four plans were made at minutes in neither ascending
// nor descending order as written, and its plan made last has neither the least nor the greatest
// id, so a read that took the plan made first, or the least or the greatest id where the moments
// differ, lists another plan; LEG-2's four, made at one moment, have ids in neither order as
// written, so a read that took the least id lists another. The order the statement answers the
// rows in is the database's, so this test cannot set which plan is the first or the last row;
// TestAPlanIsNewerByGenerationThenMadeThenID holds the comparison for every pair of plans.
func TestProjectPlansTakesThePlanMadeLastThenTheGreatestID(t *testing.T) {
	pool := storetest.Open(t).Pool
	seedIssues(t, pool, "LEG",
		seededIssue{"LEG-1", "done", new(t0.Add(5 * time.Hour))},
		seededIssue{"LEG-2", "done", new(t0.Add(6 * time.Hour))},
	)
	madeLast := "3a000000-0000-4000-8000-000000000000"
	putPlan(t, pool, defaultPlan("5a000000-0000-4000-8000-000000000000", "LEG-1", 2), minute(40))
	putPlan(t, pool, defaultPlan(madeLast, "LEG-1", 2), minute(60))
	putPlan(t, pool, defaultPlan("9a000000-0000-4000-8000-000000000000", "LEG-1", 2), minute(30))
	putPlan(t, pool, defaultPlan("1a000000-0000-4000-8000-000000000000", "LEG-1", 2), minute(50))
	greatestID := "9b000000-0000-4000-8000-000000000000"
	putPlan(t, pool, defaultPlan("3b000000-0000-4000-8000-000000000000", "LEG-2", 3), minute(70))
	putPlan(t, pool, defaultPlan(greatestID, "LEG-2", 3), minute(70))
	putPlan(t, pool, defaultPlan("1b000000-0000-4000-8000-000000000000", "LEG-2", 3), minute(70))
	putPlan(t, pool, defaultPlan("5b000000-0000-4000-8000-000000000000", "LEG-2", 3), minute(70))

	read, err := ProjectPlans(context.Background(), pool, "LEG", Window{}, PlansFilter{})
	if err != nil {
		t.Fatalf("read the plans of LEG: %v", err)
	}
	got := make([]string, len(read.Issues))
	for index, issue := range read.Issues {
		got[index] = issuePlanText(issue)
	}
	want := []string{
		issuePlanText(IssuePlan{Issue: "LEG-2", Title: "Title of LEG-2", ClosedAt: t0.Add(6 * time.Hour), Plan: new(defaultPlanRead(greatestID, "LEG-2", 3))}),
		issuePlanText(IssuePlan{Issue: "LEG-1", Title: "Title of LEG-1", ClosedAt: t0.Add(5 * time.Hour), Plan: new(defaultPlanRead(madeLast, "LEG-1", 2))}),
	}
	if !slices.Equal(got, want) {
		t.Fatalf("the read lists\n%s\nwant LEG-2's plan of the greatest id and LEG-1's plan made last\n%s",
			strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// A plan is newer than one of a lower generation, then, of one generation, than one made earlier,
// then, made at one moment, than one of a lesser id, whatever the keys after the first that differs
// say and whatever the plans' sources. Of these plans, listed oldest first, each is newer than
// every plan before it, than none after it and not than itself, and newer than nil, the read's plan
// before its first row; so the read takes one plan of an issue whatever order its rows come in. The
// oldest plan and the one of generation 2 made at minute 30 with the lesser id are owners' plans,
// the rest default plans, so a rule that took an owner's plan over a default one, before the
// generation or as a tie of it, finds an owner's plan newer than a plan after it.
func TestAPlanIsNewerByGenerationThenMadeThenID(t *testing.T) {
	plans := []MadePlan{
		{Plan: Plan{ID: "9c000000-0000-4000-8000-000000000000", Generation: 1, Source: PlanSourceOwner}, Made: minute(50)},
		{Plan: Plan{ID: "5c000000-0000-4000-8000-000000000000", Generation: 2, Source: PlanSourceDefault}, Made: minute(10)},
		{Plan: Plan{ID: "1c000000-0000-4000-8000-000000000000", Generation: 2, Source: PlanSourceOwner}, Made: minute(30)},
		{Plan: Plan{ID: "3c000000-0000-4000-8000-000000000000", Generation: 2, Source: PlanSourceDefault}, Made: minute(30)},
		{Plan: Plan{ID: "2c000000-0000-4000-8000-000000000000", Generation: 3, Source: PlanSourceDefault}, Made: minute(0)},
	}
	text := func(plan MadePlan) string {
		return fmt.Sprintf("generation %d made %s id %s source %s", plan.Plan.Generation, plan.Made.Format(time.RFC3339), plan.Plan.ID, plan.Plan.Source)
	}
	for older := range plans {
		if !plans[older].newerThan(nil) {
			t.Errorf("the plan of %s is not newer than nil", text(plans[older]))
		}
		for newer := range plans {
			if got, want := plans[newer].newerThan(&plans[older]), newer > older; got != want {
				t.Errorf("the plan of %s newer than the plan of %s: %t, want %t", text(plans[newer]), text(plans[older]), got, want)
			}
		}
	}
}

// A finished issue names the experiment and the variant the records of its newest run name, its
// highest generation, and none where those records name none. LEG-1's first run names planning/a
// and its second planning/b, the second's record written first, so a read that took the variant of
// an older run, or of the first record it met, answers planning/a. LEG-2's records name none, and
// LEG-3's first run names one while its newest names none yet, as a run whose variant still waits
// for Dispatch's route does: it names none, never the older run's.
func TestAFinishedIssueNamesItsVariant(t *testing.T) {
	pool := storetest.Open(t).Pool
	seedIssues(t, pool, "LEG", seededIssue{"LEG-1", "done", new(t0.Add(5 * time.Hour))},
		seededIssue{"LEG-2", "done", new(t0.Add(4 * time.Hour))}, seededIssue{"LEG-3", "done", new(t0.Add(3 * time.Hour))})
	// run writes the start of the implementer's step of issue's generation, with the variant drawn
	// where it names one.
	run := func(issue string, generation int64, drawn *StepExperiment) {
		t.Helper()
		id := stepRun(t, pool, issue, StepKindStep, "implementer", 2, generation, new(minute(int(generation)*10)), nil, "")
		if drawn != nil {
			put(t, pool, StepWrite{ID: id, Issue: issue, Experiment: drawn}, minute(int(generation)*10))
		}
	}
	run("LEG-1", 2, &StepExperiment{Experiment: "planning", Variant: "b"})
	run("LEG-1", 1, &StepExperiment{Experiment: "planning", Variant: "a"})
	run("LEG-2", 1, nil)
	run("LEG-3", 1, &StepExperiment{Experiment: "planning", Variant: "a"})
	run("LEG-3", 2, nil)

	read, err := ProjectPlans(context.Background(), pool, "LEG", Window{}, PlansFilter{})
	if err != nil {
		t.Fatalf("read the plans of LEG: %v", err)
	}
	got := make([]string, len(read.Issues))
	for index, issue := range read.Issues {
		got[index] = issue.Issue + " " + variantText(issue.Experiment)
	}
	if want := []string{"LEG-1 planning/b", "LEG-2 none", "LEG-3 none"}; !slices.Equal(got, want) {
		t.Fatalf("the read names the variants %v, want %v", got, want)
	}
}

// The read of some issues' plans answers each issue's plans with the moment each node was made,
// oldest first, and nothing for an issue Legion never ran or one it was not asked about.
func TestIssuesPlansAnswersEachIssuesPlansOldestFirst(t *testing.T) {
	pool := storetest.Open(t).Pool
	second := putPlan(t, pool, defaultPlan(uuid.NewString(), "LEG-1", 2), minute(10))
	first := putPlan(t, pool, defaultPlan(uuid.NewString(), "LEG-1", 1), minute(20))
	putPlan(t, pool, defaultPlan(uuid.NewString(), "LEG-2", 1), minute(5))
	got, err := IssuesPlans(context.Background(), pool, []string{"LEG-1", "LEG-3"})
	if err != nil {
		t.Fatal(err)
	}
	plans := got["LEG-1"].Versions
	if len(got) != 1 || len(plans) != 2 {
		t.Fatalf("the read answered %v, want two plans of LEG-1 and nothing else", got)
	}
	if older, newer := plans[0], plans[1]; older.Plan.ID != first.ID || newer.Plan.ID != second.ID ||
		!older.Made.Equal(minute(20)) || !newer.Made.Equal(minute(10)) {
		t.Fatalf("the plans of LEG-1 are %s made %s, then %s made %s, want generation 1's, then generation 2's",
			planText(older.Plan), older.Made, planText(newer.Plan), newer.Made)
	}
}

// One run keeps one plan node, whose made_at is its first write's, and a later version replaces the
// node's tasks whole, with a value tuple of the new tasks at the moment of its write. So the read
// answers each version of the run's plan at the moment its own write made it, oldest first.
func TestIssuesPlansAnswersEachVersionOfARunsPlanAtItsOwnTime(t *testing.T) {
	pool := storetest.Open(t).Pool
	id, document := uuid.NewString(), uuid.NewString()
	version := func(n int, steps ...string) PlanWrite {
		return PlanWrite{ID: id, Issue: "LEG-1", Generation: new(int64(1)), Source: new(PlanSourceOwner),
			Document: PlanDocument{ArtifactID: document, Version: n}, Tasks: []PlanTask{{ID: "a", Steps: steps}}}
	}
	putPlan(t, pool, version(1, "implementer", "tester", "reviewer"), minute(10))
	putPlan(t, pool, version(2, "implementer", "reviewer", "tester"), minute(30))
	got, err := IssuesPlans(context.Background(), pool, []string{"LEG-1"})
	if err != nil {
		t.Fatal(err)
	}
	plans := got["LEG-1"].Versions
	if len(plans) != 2 {
		t.Fatalf("the read answered %d plans of LEG-1 (%v), want both versions of its one run", len(plans), plans)
	}
	for i, want := range []struct {
		made    time.Time
		version int
		steps   []string
	}{
		{minute(10), 1, []string{"implementer", "tester", "reviewer"}},
		{minute(30), 2, []string{"implementer", "reviewer", "tester"}},
	} {
		plan := plans[i]
		if plan.Plan.ID != id || !plan.Made.Equal(want.made) || plan.Plan.Document == nil || plan.Plan.Document.Version != want.version ||
			len(plan.Plan.Tasks) != 1 || !slices.Equal(plan.Plan.Tasks[0].Steps, want.steps) {
			t.Fatalf("plan %d of LEG-1 is %s made %s, want version %d with steps %v made %s", i, planText(plan.Plan), plan.Made, want.version, want.steps, want.made)
		}
	}
}

// A run's plan starts as the default plan, which names no document, and then takes its owner's
// document at version 1. The read answers the default version with no document: the owner's
// document at version 0 would name no version of it, since versions count from 1, and a read of
// that document version is refused. The owner's version names the document at version 1.
func TestIssuesPlansAnswersTheDefaultVersionBeforeAnOwnersDocumentWithNone(t *testing.T) {
	pool := storetest.Open(t).Pool
	id, document := uuid.NewString(), uuid.NewString()
	putPlan(t, pool, defaultPlan(id, "LEG-1", 1), minute(10))
	putPlan(t, pool, PlanWrite{ID: id, Issue: "LEG-1", Generation: new(int64(1)), Source: new(PlanSourceOwner),
		Document: PlanDocument{ArtifactID: document, Version: 1},
		Tasks:    []PlanTask{{ID: "own", Steps: []string{"implementer", "tester"}}}}, minute(30))
	got, err := IssuesPlans(context.Background(), pool, []string{"LEG-1"})
	if err != nil {
		t.Fatal(err)
	}
	plans := got["LEG-1"].Versions
	if len(plans) != 2 {
		t.Fatalf("the read answered %d plans of LEG-1 (%v), want the default version and the owner's", len(plans), plans)
	}
	if def := plans[0]; !def.Made.Equal(minute(10)) || len(def.Plan.Tasks) != 1 || def.Plan.Tasks[0].ID != "default" || def.Plan.Document != nil {
		t.Errorf("the first version of LEG-1's plan is %s made %s, want the default task made %s with no document",
			planText(def.Plan), def.Made, minute(10))
	}
	if owner := plans[1]; !owner.Made.Equal(minute(30)) || owner.Plan.Document == nil ||
		*owner.Plan.Document != (PlanDocument{ArtifactID: document, Version: 1}) {
		t.Errorf("the second version of LEG-1's plan is %s made %s, want the owner's plan made %s with document %s at version 1",
			planText(owner.Plan), owner.Made, minute(30), document)
	}
}

// since and until bound the close: an issue closed at since is listed and one closed at until is
// not.
func TestProjectPlansFiltersOnClosedAt(t *testing.T) {
	pool := storetest.Open(t).Pool
	early, middle, late := t0.Add(time.Hour), t0.Add(2*time.Hour), t0.Add(3*time.Hour)
	seedIssues(t, pool, "LEG",
		seededIssue{"LEG-1", "done", &early},
		seededIssue{"LEG-2", "done", &middle},
		seededIssue{"LEG-3", "done", &late},
	)
	for name, bounded := range map[string]struct {
		window Window
		want   []string
	}{
		"no bound":    {Window{}, []string{"LEG-3", "LEG-2", "LEG-1"}},
		"since":       {Window{Since: &middle}, []string{"LEG-3", "LEG-2"}},
		"until":       {Window{Until: &middle}, []string{"LEG-1"}},
		"both bounds": {Window{Since: &early, Until: &late}, []string{"LEG-2", "LEG-1"}},
	} {
		t.Run(name, func(t *testing.T) {
			read, err := ProjectPlans(context.Background(), pool, "LEG", bounded.window, PlansFilter{})
			if err != nil {
				t.Fatalf("read the plans of LEG: %v", err)
			}
			var keys []string
			for _, issue := range read.Issues {
				keys = append(keys, issue.Issue)
			}
			if !slices.Equal(keys, bounded.want) {
				t.Fatalf("the read lists %v, want %v", keys, bounded.want)
			}
		})
	}
}

// A bound finer than the microsecond PostgreSQL holds a close to keeps its meaning for every caller
// of the read, not the route alone: an issue closed at …00.123456 is before …00.123456001, so a
// since at that bound leaves it out and an until at it keeps it. pgx encodes a timestamptz by
// truncating it to the microsecond, which would move each comparison onto the close itself.
func TestProjectPlansKeepsASubMicrosecondBoundsMeaning(t *testing.T) {
	pool := storetest.Open(t).Pool
	closed := time.Date(2026, time.November, 3, 0, 0, 0, 123456000, time.UTC)
	seedIssues(t, pool, "LEG", seededIssue{"LEG-1", "done", &closed})
	before, after, later := closed.Add(-time.Nanosecond), closed.Add(time.Nanosecond), closed.Add(999*time.Nanosecond)
	for _, bounded := range []struct {
		name   string
		window Window
		want   []string
	}{
		{"since at the close", Window{Since: &closed}, []string{"LEG-1"}},
		{"since a nanosecond after the close", Window{Since: &after}, []string{}},
		{"until at the close", Window{Until: &closed}, []string{}},
		{"until a nanosecond after the close", Window{Until: &after}, []string{"LEG-1"}},
		{"a nanosecond either side of the close", Window{Since: &before, Until: &after}, []string{"LEG-1"}},
		{"both after the close in its microsecond", Window{Since: &after, Until: &later}, []string{}},
	} {
		read, err := ProjectPlans(context.Background(), pool, "LEG", bounded.window, PlansFilter{})
		if err != nil {
			t.Fatalf("%s: read the plans of LEG: %v", bounded.name, err)
		}
		keys := []string{}
		for _, issue := range read.Issues {
			keys = append(keys, issue.Issue)
		}
		if !slices.Equal(keys, bounded.want) {
			t.Errorf("%s lists %v, want %v", bounded.name, keys, bounded.want)
		}
	}
}

// rowCounter counts the rows its statements answer, so a test sees what the
// database sent back and not only what the read kept of it.
type rowCounter struct {
	store.Queryer
	rows int
}

func (c *rowCounter) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	rows, err := c.Queryer.Query(ctx, sql, args...)
	if err != nil {
		return rows, err
	}
	return &countedRows{Rows: rows, count: &c.rows}, nil
}

// countedRows adds one to count for each row it answers.
type countedRows struct {
	pgx.Rows
	count *int
}

func (r *countedRows) Next() bool {
	next := r.Rows.Next()
	if next {
		*r.count++
	}
	return next
}

// seedLearnedFrom writes LEG's twelve finished issues, LEG-n closed n hours after t0, of which four
// have a plan or a rating: LEG-2 a plan alone, LEG-5 a rated retro alone, LEG-7 a plan, a step and
// a rated retro, and LEG-11 a plan and a rated retro. LEG-4 ran a failed step and LEG-9 a retro
// that gave no rating, so each has runs and neither a plan nor a rating; LEG-12, the newest, Legion
// never ran. LEG-13, still in progress, has a plan, and OTH-1, of another project and closed after
// all of them, has a plan and a rated retro. It answers the four with a plan or a rating as the
// read lists each, newest close first.
func seedLearnedFrom(t *testing.T, pool *store.Pool) []IssuePlan {
	t.Helper()
	closed := func(hours int) time.Time { return t0.Add(time.Duration(hours) * time.Hour) }
	issues := make([]seededIssue, 0, 13)
	for n := 1; n <= 12; n++ {
		issues = append(issues, seededIssue{"LEG-" + strconv.Itoa(n), "done", new(closed(n))})
	}
	seedIssues(t, pool, "LEG", append(issues, seededIssue{"LEG-13", "in_progress", nil})...)
	seedIssues(t, pool, "OTH", seededIssue{"OTH-1", "done", new(closed(20))})

	planTwo, planSeven, planEleven := uuid.NewString(), uuid.NewString(), uuid.NewString()
	putPlan(t, pool, defaultPlan(planTwo, "LEG-2", 1), minute(0))
	stepRun(t, pool, "LEG-4", StepKindStep, "tester", 3, 1, new(minute(10)), new(minute(12)), ResultFailed)
	retroFive := ratedRetro(t, pool, "LEG-5", 1, minute(20), minute(21), 2, "The plan left the tests out.")
	putPlan(t, pool, defaultPlan(planSeven, "LEG-7", 1), minute(30))
	stepRun(t, pool, "LEG-7", StepKindStep, "planner", 1, 1, new(minute(30)), new(minute(35)), ResultPassed)
	retroSeven := ratedRetro(t, pool, "LEG-7", 1, minute(36), minute(37), 5, "The plan fit the work.")
	stepRun(t, pool, "LEG-9", StepKindRetro, "implementer", 0, 1, new(minute(40)), new(minute(41)), ResultPassed)
	putPlan(t, pool, defaultPlan(planEleven, "LEG-11", 1), minute(50))
	retroEleven := ratedRetro(t, pool, "LEG-11", 1, minute(51), minute(52), 4, "The review came late.")
	putPlan(t, pool, defaultPlan(uuid.NewString(), "LEG-13", 1), minute(60))
	putPlan(t, pool, defaultPlan(uuid.NewString(), "OTH-1", 1), minute(70))
	ratedRetro(t, pool, "OTH-1", 1, minute(71), minute(72), 3, "Enough.")

	return []IssuePlan{
		{Issue: "LEG-11", Title: "Title of LEG-11", ClosedAt: closed(11), Plan: new(defaultPlanRead(planEleven, "LEG-11", 1)),
			Ratings:   []Rating{{Rating: 4, Reason: "The review came late.", StepID: retroEleven, EndedAt: new(minute(52))}},
			StartedAt: new(minute(51)), EndedAt: new(minute(52))},
		{Issue: "LEG-7", Title: "Title of LEG-7", ClosedAt: closed(7), Plan: new(defaultPlanRead(planSeven, "LEG-7", 1)),
			Ratings:   []Rating{{Rating: 5, Reason: "The plan fit the work.", StepID: retroSeven, EndedAt: new(minute(37))}},
			StartedAt: new(minute(30)), EndedAt: new(minute(37))},
		{Issue: "LEG-5", Title: "Title of LEG-5", ClosedAt: closed(5),
			Ratings:   []Rating{{Rating: 2, Reason: "The plan left the tests out.", StepID: retroFive, EndedAt: new(minute(21))}},
			StartedAt: new(minute(20)), EndedAt: new(minute(21))},
		{Issue: "LEG-2", Title: "Title of LEG-2", ClosedAt: closed(2), Plan: new(defaultPlanRead(planTwo, "LEG-2", 1))},
	}
}

// With PlannedOrRated and a Limit the read lists the newest Limit of a project's finished issues
// that have a plan or a rating, each whole, and the statement keeps them itself: one statement
// whose rows are those of the listed issues alone, the two nodes of LEG-11, the three of LEG-7 and
// the one of LEG-5, beside Total, the four issues of the window with a plan or a rating, and
// FinishedTotal, its twelve finished issues. The newest finished issue has neither a plan nor a
// rating, and so do most of the others, so a read that cut the issues to the limit before it kept
// those with a plan or a rating lists others, and one that read every issue and kept them after
// answers more rows.
func TestProjectPlansKeepsTheNewestPlannedOrRatedUpToTheLimitInTheStatement(t *testing.T) {
	pool := storetest.Open(t).Pool
	kept := seedLearnedFrom(t, pool)

	counter := &storetest.StatementCounter{}
	rows := &rowCounter{Queryer: storetest.Traced(t, pool, counter, nil)}
	read, err := ProjectPlans(context.Background(), rows, "LEG", Window{}, PlansFilter{PlannedOrRated: true, Limit: 3})
	if err != nil {
		t.Fatalf("read the plans of LEG: %v", err)
	}
	got := make([]string, len(read.Issues))
	for index, issue := range read.Issues {
		got[index] = issuePlanText(issue)
	}
	wanted := make([]string, 3)
	for index, issue := range kept[:3] {
		wanted[index] = issuePlanText(issue)
	}
	if !slices.Equal(got, wanted) {
		t.Fatalf("the read lists\n%s\nwant the three newest with a plan or a rating\n%s", strings.Join(got, "\n"), strings.Join(wanted, "\n"))
	}
	if read.Total != 4 || read.FinishedTotal != 12 {
		t.Errorf("the read counts %d with a plan or a rating of %d finished, want 4 of 12", read.Total, read.FinishedTotal)
	}
	if sent := counter.Count(); sent != 1 {
		t.Errorf("the read sent %d statements, want one", sent)
	}
	if rows.rows != 6 {
		t.Errorf("the statement answered %d rows, want 6: the nodes of LEG-11, LEG-7 and LEG-5 and no row of another issue", rows.rows)
	}
}

// PlannedOrRated and Limit each narrow the read alone, and the window narrows the two counts as it
// narrows the issues: Total counts the issues of the window the filter keeps, which with no filter
// is every finished one, and FinishedTotal every finished issue of the window. A window that holds
// no issue with a plan or a rating lists none and still counts its finished issues. The zero
// filter lists every finished issue, as the read did before it had one.
func TestProjectPlansFilterAndLimitEachNarrowTheRead(t *testing.T) {
	pool := storetest.Open(t).Pool
	seedLearnedFrom(t, pool)
	hours := func(n int) *time.Time { return new(t0.Add(time.Duration(n) * time.Hour)) }
	everyKey := []string{"LEG-12", "LEG-11", "LEG-10", "LEG-9", "LEG-8", "LEG-7", "LEG-6", "LEG-5", "LEG-4", "LEG-3", "LEG-2", "LEG-1"}
	plannedOrRated := []string{"LEG-11", "LEG-7", "LEG-5", "LEG-2"}
	for _, bounded := range []struct {
		name            string
		window          Window
		filter          PlansFilter
		want            []string
		total, finished int
	}{
		{"no filter", Window{}, PlansFilter{}, everyKey, 12, 12},
		{"a plan or a rating alone", Window{}, PlansFilter{PlannedOrRated: true}, plannedOrRated, 4, 12},
		{"a limit alone", Window{}, PlansFilter{Limit: 2}, []string{"LEG-12", "LEG-11"}, 12, 12},
		{"a limit above what is kept", Window{}, PlansFilter{PlannedOrRated: true, Limit: 10}, plannedOrRated, 4, 12},
		{"both within a window", Window{Until: hours(7)}, PlansFilter{PlannedOrRated: true, Limit: 1}, []string{"LEG-5"}, 2, 6},
		{"a window with none kept", Window{Until: hours(2)}, PlansFilter{PlannedOrRated: true, Limit: 3}, []string{}, 0, 1},
	} {
		read, err := ProjectPlans(context.Background(), pool, "LEG", bounded.window, bounded.filter)
		if err != nil {
			t.Fatalf("%s: read the plans of LEG: %v", bounded.name, err)
		}
		keys := []string{}
		for _, issue := range read.Issues {
			keys = append(keys, issue.Issue)
		}
		if !slices.Equal(keys, bounded.want) || read.Total != bounded.total || read.FinishedTotal != bounded.finished {
			t.Errorf("%s lists %v and counts %d of %d finished, want %v and %d of %d", bounded.name, keys, read.Total,
				read.FinishedTotal, bounded.want, bounded.total, bounded.finished)
		}
	}
}

// nativeRun is one attempt of the task path, seeded straight into its tables: its task key, its
// start, the end of its one launch, and, where decision is not "", its standing report with that
// decision, a rating where reason is not "", and the moment an event accepted the report (nil for
// none).
type nativeRun struct {
	id, task             string
	started, launchEnded time.Time
	agent                string
	decision             report.TaskDecision
	rating               int
	reason               string
	accepted             *time.Time
}

// seedNativeRun writes run as an attempt of issue that names plan, with its launch, its report
// and the event that accepted it, and answers the attempt's id.
func seedNativeRun(t *testing.T, pool *store.Pool, issue, plan string, run nativeRun) string {
	t.Helper()
	ctx := context.Background()
	id := cmp.Or(run.id, uuid.NewString())
	exec := func(what, query string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, query, args...); err != nil {
			t.Fatalf("seed %s of %s on %s: %v", what, run.task, issue, err)
		}
	}
	exec("the slot", `insert into workflow_task_slots (issue_key, task_key, task_id) values ($1, $2, $2) on conflict do nothing`,
		issue, run.task)
	exec("the attempt", `insert into workflow_task_attempts
		(issue_key, id, task_key, task_id, team_run, team_project, plan_id, plan_version, task, started_at)
		values ($1, $2::uuid, $3, $3, gen_random_uuid(), split_part($1, '-', 1), $4, 1, '{}'::jsonb, $5)`,
		issue, id, run.task, plan, run.started)
	exec("the launch", `insert into workflow_run_launches (issue_key, run_id, launch, task, kind, place, start_no, session, binding_id, ended_at, agent_key)
		values ($1, $2::uuid, 1, $2, 'task', 0, 1, 'session-' || $2, gen_random_uuid(), $3, $4)`, issue, id, run.launchEnded, run.agent)
	if run.decision == "" {
		return id
	}
	receipt := uuid.NewString()
	var rating *int
	var reason *string
	if run.reason != "" {
		rating, reason = &run.rating, &run.reason
	}
	exec("the report", `insert into workflow_run_reports
		(id, issue_key, run_id, launch, summary, verdict, commit_id, failed_tasks, task_decision, rating, rating_reason)
		values ($1::uuid, $2, $3::uuid, 1, 'The work.', $4, '', '{}', $4, $5, $6)`,
		receipt, issue, id, string(run.decision), rating, reason)
	if run.accepted != nil {
		exec("the report's acceptance", `insert into events (issue_key, seq, type, actor, payload, notify, created_at)
			values ($1, (select coalesce(max(seq), 0) + 1 from events where issue_key = $1), $2, '{"kind":"user","id":"alice"}',
				jsonb_build_object('receipt', $3::text, 'run', $4::text), false, $5)`,
			issue, report.Event, receipt, id, *run.accepted)
	}
	return id
}

// An issue whose runs are all attempts of the task path is listed with each of them: LEG-1's
// implementer attempt that Dispatch decided as fail, its tester attempt that passed, its merge that
// failed, which is no step and so no failure, and its retro rated 4. The read counts four attempts
// and one failure, starts at the first attempt's start and ends at the latest end: each ends where
// an event accepted its report, else where its report's launch ended. The retro's rating is listed
// with the retro's id and end. LEG-2 holds one rated retro attempt and no plan node, and LEG-3 one
// attempt with no report, so a read of PlannedOrRated keeps LEG-2 and LEG-1, and not LEG-3.
func TestProjectPlansCountsTheAttemptsOfTheTaskPath(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	seedIssues(t, pool, "LEG", seededIssue{"LEG-1", "done", new(t0.Add(5 * time.Hour))},
		seededIssue{"LEG-2", "done", new(t0.Add(6 * time.Hour))}, seededIssue{"LEG-3", "done", new(t0.Add(7 * time.Hour))})
	plan := uuid.NewString()
	putPlan(t, pool, defaultPlan(plan, "LEG-1", 1), minute(0))
	seedNativeRun(t, pool, "LEG-1", plan, nativeRun{task: "default/work", started: minute(1), launchEnded: minute(5),
		agent: "legion-leg-1-implementer", decision: report.TaskFail, accepted: new(minute(6))})
	seedNativeRun(t, pool, "LEG-1", plan, nativeRun{task: "default/check", started: minute(10), launchEnded: minute(15),
		agent: "legion-leg-1-tester", decision: report.TaskPass})
	seedNativeRun(t, pool, "LEG-1", plan, nativeRun{task: "generated/merger/1/default/work", started: minute(16),
		launchEnded: minute(18), decision: report.TaskFail, accepted: new(minute(19))})
	retro := seedNativeRun(t, pool, "LEG-1", plan, nativeRun{task: "generated/retro/1/default/work", started: minute(20),
		launchEnded: minute(25), decision: report.TaskPass, rating: 4, reason: "The plan held.", accepted: new(minute(26))})
	otherRetro := seedNativeRun(t, pool, "LEG-2", "no-node", nativeRun{task: "generated/retro/2/default/work", started: minute(30),
		launchEnded: minute(31), decision: report.TaskPass, rating: 2, reason: "The plan was thin."})
	seedNativeRun(t, pool, "LEG-3", "no-node", nativeRun{task: "default/work", started: minute(40), launchEnded: minute(41)})
	seedNativeRun(t, pool, "LEG-3", "", nativeRun{task: PlanningTaskKey, started: minute(35), launchEnded: minute(36)})
	silent := seedNativeRun(t, pool, "LEG-3", "no-node", nativeRun{task: "default/silent", started: minute(30), launchEnded: minute(50)})
	silentRetro := seedNativeRun(t, pool, "LEG-3", "no-node", nativeRun{task: "generated/retro/3/default/work", started: minute(51),
		launchEnded: minute(52), decision: report.TaskPass, rating: 1, reason: "Nobody ran it."})
	if _, err := pool.Exec(t.Context(), `update workflow_run_launches set session = '' where run_id = any($1::uuid[])`, []string{silent, silentRetro}); err != nil {
		t.Fatal(err)
	}

	read, err := ProjectPlans(context.Background(), pool, "LEG", Window{}, PlansFilter{})
	if err != nil {
		t.Fatalf("read the plans of LEG: %v", err)
	}
	if len(read.Issues) != 3 || read.Issues[2].Issue != "LEG-1" {
		t.Fatalf("the read lists %+v, want LEG-3, LEG-2 and LEG-1", read.Issues)
	}
	first := read.Issues[2]
	want := IssuePlan{Issue: "LEG-1", Title: "Title of LEG-1", ClosedAt: t0.Add(5 * time.Hour),
		Plan:      new(defaultPlanRead(plan, "LEG-1", 1)),
		Ratings:   []Rating{{Rating: 4, Reason: "The plan held.", StepID: retro, EndedAt: new(minute(26))}},
		StartedAt: new(minute(1)), EndedAt: new(minute(26))}
	if got := issuePlanText(first); got != issuePlanText(want) {
		t.Errorf("the read lists\n%s\nwant\n%s", got, issuePlanText(want))
	}
	if first.Attempts != 4 || first.Failures != 1 || first.FailedSteps != 0 || first.Fixes != 0 {
		t.Errorf("LEG-1 counts %d attempts, %d failures, %d failed steps and %d fixes; want 4, 1, 0 and 0",
			first.Attempts, first.Failures, first.FailedSteps, first.Fixes)
	}
	if first.SetModelSteps != (SetModelSteps{Unknown: 2}) {
		t.Errorf("LEG-1 counts %+v of the runs that name an agent, want its two as unknown", first.SetModelSteps)
	}
	second := read.Issues[1]
	if second.Attempts != 1 || second.Failures != 0 || len(second.Ratings) != 1 || second.Ratings[0].StepID != otherRetro ||
		second.Ratings[0].EndedAt == nil || !second.Ratings[0].EndedAt.Equal(minute(31)) {
		t.Errorf("LEG-2 is %s with %d attempts and %d failures, want its one retro rated 2, ended at its launch's end",
			issuePlanText(second), second.Attempts, second.Failures)
	}
	if third := read.Issues[0]; third.Attempts != 2 || third.StartedAt == nil || !third.StartedAt.Equal(minute(35)) ||
		third.EndedAt == nil || !third.EndedAt.Equal(minute(41)) || len(third.Ratings) != 0 {
		t.Errorf("LEG-3 is %s with %d attempts, want two from minute 35 to 41, and nothing of the two that no session started",
			issuePlanText(third), third.Attempts)
	}

	kept, err := ProjectPlans(context.Background(), pool, "LEG", Window{}, PlansFilter{PlannedOrRated: true})
	if err != nil {
		t.Fatalf("read the plans of LEG with a plan or a rating: %v", err)
	}
	keys := []string{}
	for _, issue := range kept.Issues {
		keys = append(keys, issue.Issue)
	}
	if !slices.Equal(keys, []string{"LEG-2", "LEG-1"}) || kept.Total != 2 {
		t.Errorf("the read with a plan or a rating lists %v of %d, want LEG-2 and LEG-1 of 2", keys, kept.Total)
	}
}

func TestPlansOfIssuesReadsTheStartsOfARunOnce(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	first, second := new(minute(5)), new(minute(9))
	rows := []struct {
		name     string
		launches []seededLaunch
		report   *seededReport
		runs     int
		end      *time.Time
	}{
		{"the newest start has no session and goes on", []seededLaunch{{session: "one", ended: first}, {}}, nil, 1, first},
		{"the newest start has no session and ended", []seededLaunch{{session: "one", ended: first}, {ended: second}}, nil, 1, first},
		{"the newest start with a session goes on", []seededLaunch{{session: "one", ended: first}, {session: "two"}}, nil, 1, nil},
		{"a start before the newest one reported", []seededLaunch{{session: "one", ended: first}, {ended: second}},
			&seededReport{launch: 1, decision: report.TaskPass}, 1, first},
		{"no start has a session", []seededLaunch{{ended: first}, {ended: second}}, nil, 0, nil},
	}
	issues, keys := make([]seededIssue, len(rows)), make([]string, len(rows))
	for i := range rows {
		keys[i] = fmt.Sprintf("LEG-%d", i+1)
		issues[i] = seededIssue{key: keys[i], status: "todo"}
	}
	seedIssues(t, pool, "LEG", issues...)
	for i, row := range rows {
		seedAttempt(t, pool, keys[i], seededAttempt{role: "tester", team: "LEG", started: minute(1), launches: row.launches, report: row.report})
	}

	tx, err := pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.WithoutCancel(t.Context()))
	recorded := &explaintest.RecordedTx{Tx: tx}
	read, err := PlansOfIssues(t.Context(), recorded, keys, nil)
	if err != nil {
		t.Fatal(err)
	}
	runs, err := IssuesRuns(t.Context(), pool, keys, nil)
	if err != nil {
		t.Fatal(err)
	}
	at := func(moment *time.Time) string {
		if moment == nil {
			return "no end"
		}
		return moment.UTC().Format(time.TimeOnly)
	}
	plans := map[string]IssuePlan{}
	for _, issue := range read {
		plans[issue.Issue] = issue
	}
	for i, row := range rows {
		got := plans[keys[i]]
		if got.Attempts != row.runs || got.SetModelSteps.Unknown != row.runs || at(got.EndedAt) != at(row.end) {
			t.Errorf("%s: the plans read counts %d runs, %d of them with an agent, and %s; want %d of each and %s",
				row.name, got.Attempts, got.SetModelSteps.Unknown, at(got.EndedAt), row.runs, at(row.end))
		}
		if held := runs[keys[i]]; len(held) != row.runs || (len(held) == 1 && at(held[0].EndedAt) != at(row.end)) {
			t.Errorf("%s: IssuesRuns answers %+v, want %d runs and %s", row.name, held, row.runs, at(row.end))
		}
	}

	plan := explaintest.ExplainBuffered(t, t.Context(), pool, recorded.Sent[0], "force_custom_plan", "json")
	looks := 0
	for _, scan := range explaintest.Scans(t, plan) {
		if scan.Relation == "workflow_run_launches" {
			looks++
		}
	}
	if looks != 1 {
		t.Errorf("the statement looks for the starts of a run %d times, want once:\n%s", looks, explaintest.Outline(t, plan))
	}
}

func TestProjectPlansTakesAnImportedRunFromItsNode(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	rows := []struct {
		name, kind, role, result string
		agent                    string
		task                     string
		want                     IssuePlan
	}{
		{"a step that passed", StepKindStep, "tester", ResultPassed, "node-agent", "default/check", IssuePlan{SetModelSteps: SetModelSteps{Unknown: 1}}},
		{"a step that stopped", StepKindStep, "tester", ResultStopped, "node-agent", "default/check", IssuePlan{SetModelSteps: SetModelSteps{Unknown: 1}}},
		{"a step that failed", StepKindStep, "tester", ResultFailed, "node-agent", "default/check",
			IssuePlan{Failures: 1, FailedSteps: 1, SetModelSteps: SetModelSteps{Unknown: 1}}},
		{"a step with no end", StepKindStep, "tester", "", "node-agent", "default/check", IssuePlan{Failures: 1, SetModelSteps: SetModelSteps{Unknown: 1}}},
		{"a step with no end and no agent", StepKindStep, "tester", "", "", "default/check", IssuePlan{Failures: 1, SetModelSteps: SetModelSteps{Unknown: 1}}},
		{"a merge that failed", StepKindMerge, "merger", ResultFailed, "node-agent", "default/converted-merge", IssuePlan{SetModelSteps: SetModelSteps{Unknown: 1}}},
		{"a retro that failed", StepKindRetro, "architect", ResultFailed, "node-agent", "default/converted-retro", IssuePlan{SetModelSteps: SetModelSteps{Unknown: 1}}},
	}
	issues := make([]seededIssue, len(rows))
	for i := range rows {
		issues[i] = seededIssue{fmt.Sprintf("LEG-%d", i+1), "done", new(t0.Add(time.Duration(i+1) * time.Hour))}
	}
	seedIssues(t, pool, "LEG", issues...)
	for i, row := range rows {
		id, place := uuid.NewString(), 1
		if row.kind != StepKindStep {
			place = 0
		}
		write := StepWrite{ID: id, Issue: issues[i].key, Project: new("LEG"), Task: new("default"), Kind: &rows[i].kind, Role: &rows[i].role,
			Place: &place, Generation: new(int64(1)), StartedAt: new(minute(1))}
		if row.agent != "" {
			write.Agent = &rows[i].agent
		}
		if row.result != "" {
			write.Result, write.EndedAt = &rows[i].result, new(minute(3))
		}
		put(t, pool, write, minute(1))
		seedNativeRun(t, pool, issues[i].key, "no-node", nativeRun{id: id, task: row.task, started: minute(1), launchEnded: minute(4),
			agent: "attempt-agent", decision: report.TaskFail, accepted: new(minute(5))})
	}

	read, err := ProjectPlans(t.Context(), pool, "LEG", Window{}, PlansFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if len(read.Issues) != len(rows) {
		t.Fatalf("the read lists %d issues, want %d", len(read.Issues), len(rows))
	}
	for i, row := range rows {
		got := read.Issues[len(rows)-1-i]
		end := minute(3)
		if row.result == "" {
			end = minute(5)
		}
		if got.Issue != issues[i].key || got.Attempts != 1 || got.Failures != row.want.Failures || got.FailedSteps != row.want.FailedSteps ||
			got.SetModelSteps != row.want.SetModelSteps || got.EndedAt == nil || !got.EndedAt.Equal(end) {
			t.Errorf("%s: %s has %d attempts, %d failures, %d failed steps, %+v of its models and the end %v; want 1, %d, %d, %+v and %v", row.name,
				got.Issue, got.Attempts, got.Failures, got.FailedSteps, got.SetModelSteps, got.EndedAt, row.want.Failures, row.want.FailedSteps, row.want.SetModelSteps, end)
		}
		runs, err := IssuesRuns(t.Context(), pool, []string{got.Issue}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if held := runs[got.Issue]; len(held) != 1 || (held[0].Kind == StepKindStep && held[0].Result == ResultFailed) != (got.Failures == 1) {
			t.Errorf("%s: IssuesRuns answers %+v, and the list counts %d failures", row.name, held, got.Failures)
		}
	}
}

// selectionText is one recorded selection as one line: its node, its version and the fields a
// later version replaces.
func selectionText(plan Plan) string {
	version, base := 0, "none"
	if plan.Document != nil {
		version = plan.Document.Version
	}
	if plan.TextEditBaseVersion != nil {
		base = strconv.Itoa(*plan.TextEditBaseVersion)
	}
	tasks := make([]string, len(plan.Tasks))
	for index, task := range plan.Tasks {
		tasks[index] = task.ID
	}
	return fmt.Sprintf("%s gen %d version %d %s group %q edit of %s tasks %v", plan.ID, plan.Generation, version,
		plan.Source, plan.Group, base, tasks)
}

// taskPlanVersion is a task plan's write of version of document under id, of generation, with
// one task of each id.
func taskPlanVersion(id, document string, generation int64, version int, ids ...string) PlanWrite {
	write := PlanWrite{ID: id, Issue: "LEG-1", Generation: new(generation), Source: new(PlanSourceOwner),
		Document: PlanDocument{ArtifactID: document, Version: version}}
	for _, task := range ids {
		write.Tasks = append(write.Tasks, PlanTask{ID: task, Role: "implementer"})
	}
	return write
}

// readSelections reads the selections of LEG-1, the one issue of the project.
func readSelections(t *testing.T, pool *store.Pool) []string {
	t.Helper()
	read, err := ProjectPlans(context.Background(), pool, "LEG", Window{}, PlansFilter{})
	if err != nil {
		t.Fatalf("read the plans of LEG: %v", err)
	}
	if len(read.Issues) != 1 {
		t.Fatalf("the read lists %d issues, want LEG-1 alone", len(read.Issues))
	}
	got := make([]string, len(read.Issues[0].Plans))
	for index, plan := range read.Issues[0].Plans {
		got[index] = selectionText(plan)
	}
	return got
}

// The edit receipt belongs to version 2. Earlier and later versions have no edit base.
func TestProjectPlansListsEachVersionWithItsOwnFields(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	seedIssues(t, pool, "LEG", seededIssue{"LEG-1", "done", new(t0.Add(5 * time.Hour))})
	id, document := uuid.NewString(), uuid.NewString()
	first := taskPlanVersion(id, document, 1, 1, "work")
	first.Group = "owner"
	putPlan(t, pool, first, minute(0))
	edit := taskPlanVersion(id, document, 1, 2, "work", "docs")
	edit.TextEditBaseVersion = new(1)
	putPlan(t, pool, edit, minute(1))
	putPlan(t, pool, taskPlanVersion(id, document, 1, 3, "work", "docs", "tests"), minute(2))

	want := []string{
		id + ` gen 1 version 3 owner group "owner" edit of none tasks [work docs tests]`,
		id + ` gen 1 version 2 owner group "owner" edit of 1 tasks [work docs]`,
		id + ` gen 1 version 1 owner group "owner" edit of none tasks [work]`,
	}
	if got := readSelections(t, pool); !slices.Equal(got, want) {
		t.Fatalf("the selections of LEG-1 are\n%s\nwant each version with its own fields\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// A group set by a second write of one version belongs to that version's selection.
func TestProjectPlansKeepsWhatASecondWriteOfOneVersionSets(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	seedIssues(t, pool, "LEG", seededIssue{"LEG-1", "done", new(t0.Add(5 * time.Hour))})
	id, document := uuid.NewString(), uuid.NewString()
	putPlan(t, pool, taskPlanVersion(id, document, 1, 1, "work"), minute(0))
	again := taskPlanVersion(id, document, 1, 1, "work")
	again.Group = "owner"
	putPlan(t, pool, again, minute(1))
	second := taskPlanVersion(id, document, 1, 2, "work", "docs")
	putPlan(t, pool, second, minute(2))

	want := []string{
		id + ` gen 1 version 2 owner group "owner" edit of none tasks [work docs]`,
		id + ` gen 1 version 1 owner group "owner" edit of none tasks [work]`,
	}
	if got := readSelections(t, pool); !slices.Equal(got, want) {
		t.Fatalf("the selections of LEG-1 are\n%s\nwant version 1 once, with what its second write set\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// The selections of two runs' plans are listed newest run first, each run's newest version first.
func TestProjectPlansListsTheSelectionsOfTwoGenerations(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	seedIssues(t, pool, "LEG", seededIssue{"LEG-1", "done", new(t0.Add(5 * time.Hour))})
	older, newer, document := uuid.NewString(), uuid.NewString(), uuid.NewString()
	first := taskPlanVersion(older, document, 1, 1, "work")
	putPlan(t, pool, first, minute(0))
	second := taskPlanVersion(older, document, 1, 2, "work", "docs")
	putPlan(t, pool, second, minute(1))
	rerun := taskPlanVersion(newer, document, 2, 2, "rework")
	rerun.Group = "default"
	putPlan(t, pool, rerun, minute(2))

	want := []string{
		newer + ` gen 2 version 2 owner group "default" edit of none tasks [rework]`,
		older + ` gen 1 version 2 owner group "" edit of none tasks [work docs]`,
		older + ` gen 1 version 1 owner group "" edit of none tasks [work]`,
	}
	if got := readSelections(t, pool); !slices.Equal(got, want) {
		t.Fatalf("the selections of LEG-1 are\n%s\nwant generation 2's, then generation 1's newest first\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}
