package workflowstore

import (
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestExplicitMergeConversionKeepsUnstampedLegacyDelivery(t *testing.T) {
	testExplicitMergeConversion(t, true)
}

func TestExplicitMergeConversionKeepsPendingLegacyDelivery(t *testing.T) {
	testExplicitMergeConversion(t, false)
}

func testExplicitMergeConversion(t *testing.T, unstamped bool) {
	t.Helper()
	ctx := t.Context()
	db := storetest.OpenBeforeExplicitMergeUpgrade(t)
	const issue, waiterIssue = "LEG-1", "LEG-2"
	seedIssues(t, db.Pool, "LEG", seededIssue{issue, "todo", nil}, seededIssue{waiterIssue, "todo", nil})
	actor := model.Actor{Kind: "system", ID: "merge-conversion-test"}
	planID := uuid.NewString()
	legacy := PlanWrite{ID: planID, Issue: issue, Source: new(PlanSourceDefault), Generation: new(int64(1)), Tasks: []PlanTask{
		{ID: "work", Role: "implementer"},
		{ID: "waiter", Role: "documenter", Needs: new([]string{"work"})},
		{ID: "standalone", Role: "implementer", Merges: new(false)},
	}}
	if err := pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
		plan, _, err := PutPlan(ctx, tx, legacy, actor, time.Now())
		if err != nil {
			return err
		}
		if err := SyncTaskPlan(ctx, tx, issue, nil, &plan, nil); err != nil {
			return err
		}
		if unstamped {
			tag, err := tx.Exec(ctx, `update workflow_task_slots set merges = null where issue_key = $1 and task_key = 'default/work'`, issue)
			if err != nil || tag.RowsAffected() != 1 {
				t.Fatalf("write the one old unstamped source slot: %v (%v)", tag, err)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	read := func() *Plan {
		t.Helper()
		plan, err := NewestPlan(ctx, db.Pool, issue)
		if err != nil || plan == nil || plan.ID != planID {
			t.Fatalf("selected plan = %+v (%v), want %s", plan, err, planID)
		}
		return plan
	}
	requireWait := func(plan *Plan) {
		t.Helper()
		w := TaskWorkflow{Issue: issue, Plan: plan}
		if !plan.SeparatelyMerges(plan.Tasks[0]) || !w.needsTaskDelivery(plan.Tasks[1], plan.Tasks[0]) || plan.SeparatelyMerges(plan.Tasks[2]) {
			t.Fatalf("expected only work to merge and waiter to wait for delivery, got %+v", plan)
		}
	}
	requireWait(read())
	if err := db.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	storetest.ActivateNamedMergeFixture(t, db)
	held := read()
	requireWait(held)
	const merger = "generated/merger/1/default/work"
	if held.LegacyMergeSlots["default/work"] != merger || held.LegacyMergeWaits["default/waiter"][issue+"/default/work"] != merger {
		t.Fatalf("converted merge slots = %+v and waits = %+v, want both to name %s", held.LegacyMergeSlots, held.LegacyMergeWaits, merger)
	}
	if unstamped {
		return
	}
	standalone := PlanTask{ID: "standalone", Role: "implementer"}
	t.Run("attaches the first plan document without changing legacy delivery", func(t *testing.T) {
		write := legacy
		write.Source = new(PlanSourceOwner)
		write.Document = PlanDocument{ArtifactID: uuid.NewString(), Version: 1}
		write.Tasks = append([]PlanTask{}, legacy.Tasks...)
		for i := range write.Tasks {
			task := &write.Tasks[i]
			task.SlotKey = task.TaskKey()
			task.BlockID = issue + "/plan-md#" + task.ID + "@1"
		}
		write.Tasks[0].Text = "Clarify the retained work."
		tx, err := db.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		selected, _, err := PutPlan(ctx, tx, write, actor, time.Now())
		if err != nil || selected.MergeMode != "" || selected.Tasks[0].TaskKey() != "default/work" ||
			selected.Tasks[0].Text != write.Tasks[0].Text {
			t.Fatalf("legacy text edit = %+v (%v), want retained work and no mode change", selected, err)
		}
		requireWait(&selected)
	})

	t.Run("readmission selects a new generation without taking the old delivery", func(t *testing.T) {
		write := PlanWrite{ID: uuid.NewString(), Issue: issue, Source: new(PlanSourceDefault), Generation: new(int64(2)),
			MergeMode: ExplicitMerges, Tasks: []PlanTask{{ID: "new-work", Role: "implementer"}}}
		tx, err := db.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		selected, _, err := PutPlan(ctx, tx, write, actor, time.Now())
		if err != nil || selected.ID != write.ID || selected.Generation != 2 || selected.MergeMode != ExplicitMerges {
			t.Fatalf("select the next generation's plan without inheriting the prior delivery: %+v (%v)", selected, err)
		}
		current, err := NewestPlan(ctx, tx, issue)
		if err != nil || current == nil || current.ID != write.ID || len(current.Tasks) != 1 || current.Tasks[0].ID != "new-work" {
			t.Fatalf("the prior generation displaced the newly selected plan: %+v (%v)", current, err)
		}
	})

	t.Run("the architect adds a reviewer while legacy work keeps its custody", func(t *testing.T) {
		tx, err := db.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		before, err := ReadTaskWorkflow(ctx, tx, issue)
		if err != nil {
			t.Fatal(err)
		}
		slot, _ := before.MatchTask("default/standalone")
		if slot == nil || !slot.Ready {
			t.Fatalf("the independent work is not ready before the architect edits the plan: %+v", slot)
		}
		team := uuid.NewString()
		grant, _, err := before.Take(ctx, tx, slot.Key, "LEG", report.TaskTake{
			TeamRun: team, RequestID: uuid.NewString(), ReadinessRevision: slot.ReadinessRevision, DependencyInputs: slot.DependencyInputs,
		}, TaskAuthority{}, false, nil, func() error { return nil })
		if err != nil || grant.Attempt == "" {
			t.Fatalf("take the selected work before its review is added: %+v (%v)", grant, err)
		}

		write := legacy
		write.Source, write.Document = new(PlanSourceOwner), PlanDocument{ArtifactID: uuid.NewString(), Version: 1}
		write.Tasks = append([]PlanTask{}, legacy.Tasks...)
		write.Tasks = append(write.Tasks, PlanTask{ID: "extra-review", Role: "reviewer", Attests: []string{"standalone"}})
		selected, _, err := PutPlan(ctx, tx, write, actor, time.Now())
		if err != nil {
			t.Fatalf("add an independent reviewer without changing any retained merge or prerequisite: %v", err)
		}
		if err := SyncTaskPlan(ctx, tx, issue, held, &selected, nil); err != nil {
			t.Fatal(err)
		}
		after, err := ReadTaskWorkflow(ctx, tx, issue)
		if err != nil {
			t.Fatal(err)
		}
		kept, _ := after.MatchTask(slot.Key)
		check, _ := after.MatchTask("extra-review")
		if kept == nil || kept.Attempt != grant.Attempt || after.Attempt(grant.Attempt).TeamRun != team ||
			check == nil || check.Attempt != "" || check.Ready {
			t.Fatalf("adding review changed the current producer or started a checker early: producer %+v, review %+v", kept, check)
		}
		requireWait(&selected)
	})

	for _, test := range []struct {
		name   string
		tasks  []PlanTask
		refuse bool
	}{
		{name: "omits legacy merger", tasks: []PlanTask{{ID: "work", Role: "implementer"}, {ID: "waiter", Role: "documenter", Needs: new([]string{"work"})}, standalone}, refuse: true},
		{name: "weakens retained wait", tasks: []PlanTask{{ID: "work", Role: "implementer"}, {ID: "waiter", Role: "documenter", Needs: new([]string{"work"})}, {ID: "deliver", Role: "merger", MergeOf: "work"}, standalone}, refuse: true},
		{name: "keeps occurrence and delivery wait", tasks: []PlanTask{{ID: "work", Role: "implementer"}, {ID: "waiter", Role: "documenter", Needs: new([]string{"deliver"})}, {ID: "deliver", Role: "merger", MergeOf: "work"}, standalone}},
	} {
		t.Run(test.name, func(t *testing.T) {
			write := PlanWrite{ID: planID, Issue: issue, Source: new(PlanSourceOwner), Generation: new(int64(1)),
				MergeMode: ExplicitMerges, Document: PlanDocument{ArtifactID: uuid.NewString(), Version: 1}, Tasks: test.tasks}
			var selected Plan
			err := pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
				for i := range write.Tasks {
					write.Tasks[i].SlotKey = "default/" + write.Tasks[i].ID
					if write.Tasks[i].MergeOf == "work" {
						write.Tasks[i].SlotKey = merger
					}
				}
				var err error
				selected, _, err = PutPlan(ctx, tx, write, actor, time.Now())
				if err == nil && test.refuse {
					return errors.New("roll back the unexpectedly accepted explicit edit")
				}
				return err
			})
			if test.refuse {
				if !errors.Is(err, ErrPlanInput) || !strings.Contains(err.Error(), "deliver") {
					t.Fatalf("explicit conversion returned %v, want a refusal naming the delivery", err)
				}
				if after := read(); !reflect.DeepEqual(held, after) {
					t.Fatalf("refused write moved the selection: before %+v, after %+v", held, after)
				}
				return
			}
			if err != nil || selected.MergeMode != ExplicitMerges || selected.Tasks[2].TaskKey() != merger {
				t.Fatalf("explicit conversion = %+v (%v), want continued merger %s", selected, err, merger)
			}
		})
	}
	t.Run("keeps a legacy qualified wait after the producer authors its merger", func(t *testing.T) {
		reference := "dispatch://" + issue + "/tasks/default/work"
		write := PlanWrite{ID: uuid.NewString(), Issue: waiterIssue, Source: new(PlanSourceDefault), Generation: new(int64(1)),
			Tasks: []PlanTask{{ID: "consumer", Role: "documenter", Needs: new([]string{reference}),
				QualifiedNeeds: []TaskNeed{{Reference: reference, Issue: issue, TaskKey: "default/work"}}}}}
		if err := pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
			_, _, err := PutPlan(ctx, tx, write, actor, time.Now())
			return err
		}); err != nil {
			t.Fatal(err)
		}
		write.Source = new(PlanSourceOwner)
		write.Document = PlanDocument{ArtifactID: uuid.NewString(), Version: 1}
		write.MergeMode = ExplicitMerges
		tx, err := db.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		if _, _, err := PutPlan(ctx, tx, write, actor, time.Now()); !errors.Is(err, ErrPlanInput) ||
			!strings.Contains(err.Error(), "delivery prerequisite") {
			t.Fatalf("converting the retained qualified wait returned %v, want a refusal naming its delivery prerequisite", err)
		}
	})
}
