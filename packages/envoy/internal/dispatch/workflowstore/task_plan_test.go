package workflowstore

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestAReaddedTaskKeepsItsCancellationReason(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	const issue = "LEG-1"
	seedIssues(t, pool, "LEG", seededIssue{issue, "todo", nil})
	keep := PlanTask{ID: "keep", Role: "implementer"}
	returning := PlanTask{ID: "returning", Role: "implementer"}
	prior := &Plan{ID: uuid.NewString(), Issue: issue, Tasks: []PlanTask{keep, returning}}
	removed := &Plan{ID: uuid.NewString(), Issue: issue, Tasks: []PlanTask{keep}}
	sync := func(previous, selected *Plan, reasons map[string]string) {
		t.Helper()
		tx, err := pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(t.Context())
		if err := SyncTaskPlan(t.Context(), tx, issue, previous, selected, reasons); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	type slotRow struct {
		cancelled bool
		reason    *string
		version   string
	}
	read := func() slotRow {
		t.Helper()
		var slot slotRow
		if err := pool.QueryRow(t.Context(), `select cancelled, cancel_reason, xmin::text from workflow_task_slots
			where issue_key = $1 and task_key = 'default/returning'`, issue).Scan(&slot.cancelled, &slot.reason, &slot.version); err != nil {
			t.Fatal(err)
		}
		return slot
	}
	sync(nil, prior, nil)
	const firstReason = "The original work was settled elsewhere."
	sync(prior, removed, map[string]string{"returning": firstReason})
	cancelled := read()
	if !cancelled.cancelled || cancelled.reason == nil || *cancelled.reason != firstReason {
		t.Fatalf("original cancellation: %+v, want true and %q", cancelled, firstReason)
	}
	sync(removed, prior, nil)
	restored := read()
	if restored.cancelled || restored.reason == nil || *restored.reason != firstReason || restored.version == cancelled.version {
		t.Fatalf("re-added task: %+v, want a new row version with cancelled=false and reason %q", restored, firstReason)
	}
	sync(prior, prior, nil)
	if unchanged := read(); unchanged.version != restored.version {
		t.Fatalf("an unchanged plan rewrote the restored slot: row version %s became %s", restored.version, unchanged.version)
	}
	const nextReason = "The new work was superseded."
	sync(prior, removed, map[string]string{"returning": nextReason})
	if next := read(); !next.cancelled || next.reason == nil || *next.reason != nextReason {
		t.Errorf("second cancellation: %+v, want true and %q", next, nextReason)
	}
}

func TestAPullEditUpdatesOnlyAnUnstartedCheckAttempt(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := storetest.Open(t).Pool
	const issue = "LEG-1"
	const pull = 71
	seedIssues(t, pool, "LEG", seededIssue{issue, "todo", nil})
	prior, edited := &Plan{Issue: issue}, &Plan{Issue: issue}
	cases := []struct {
		id, storedType string
		session        bool
		placement      *report.Placement
		want           int
	}{
		{id: "waiting", storedType: "reviewing", want: pull},
		{id: "bound", storedType: "reviewing", session: true},
		{id: "confirmed", storedType: "reviewing", session: true, want: 70,
			placement: &report.Placement{Repository: "acme/widgets", Revision: "aaaa7ea4919b09d87d4eded8c9fd40ff2636f666", PullRequest: 70}},
		{id: "producer", storedType: "joining"},
	}
	for _, tc := range cases {
		check := PlanTask{ID: tc.id, Role: "audit", Type: "reviewing", Attests: []string{"work"}}
		if tc.placement != nil {
			check.Repository, check.PullRequest = tc.placement.Repository, tc.placement.PullRequest
		}
		prior.Tasks = append(prior.Tasks, check)
		check.Repository, check.PullRequest = "acme/widgets", pull
		edited.Tasks = append(edited.Tasks, check)
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if err := SyncTaskPlan(ctx, tx, issue, nil, prior, nil); err != nil {
		t.Fatal(err)
	}
	for i, tc := range cases {
		stored := prior.Tasks[i]
		stored.Type = tc.storedType
		var run string
		err := tx.QueryRow(ctx, `with attempt as (
			insert into workflow_task_attempts (issue_key, task_key, task_id, team_run, team_project, plan_id, plan_version, task)
			values ($1, $2, $3, gen_random_uuid(), 'LEG', 'native-plan', 1, $4::jsonb) returning id
		) update workflow_task_slots set attempt = (select id from attempt)
		where issue_key = $1 and task_key = $2 returning attempt::text`, issue, stored.TaskKey(), stored.ID, stored).Scan(&run)
		if err != nil {
			t.Fatal(err)
		}
		if tc.session {
			if _, err := tx.Exec(ctx, `insert into workflow_run_launches
				(issue_key, run_id, launch, task, kind, place, start_no, session, binding_id, placement)
				values ($1, $2::uuid, 1, $3, 'review', 1, 1, 'saved-session', gen_random_uuid(), $4::jsonb)`,
				issue, run, stored.ID, tc.placement); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := SyncTaskPlan(ctx, tx, issue, prior, edited, nil); err != nil {
		t.Fatal(err)
	}
	for i, tc := range cases {
		var got int
		var placement *report.Placement
		err := tx.QueryRow(ctx, `select coalesce((a.task->>'pull_request')::int, 0), l.placement
			from workflow_task_attempts a join workflow_task_slots s on s.issue_key = a.issue_key and s.attempt = a.id
			left join workflow_run_launches l on l.issue_key = a.issue_key and l.run_id = a.id and l.launch = 1
			where s.issue_key = $1 and s.task_key = $2`, issue, prior.Tasks[i].TaskKey()).Scan(&got, &placement)
		if err != nil {
			t.Fatal(err)
		}
		if got != tc.want {
			t.Errorf("%s attempt names pull %d, want %d", tc.id, got, tc.want)
		}
		if tc.placement != nil && (placement == nil || *placement != *tc.placement) {
			t.Errorf("%s attempt placement is %+v, want %+v", tc.id, placement, tc.placement)
		}
	}
}

// TestANeedByAMovedFixsBlockBelongsToTheNextChange checks the next change's membership when a fix
// was moved onto a document task's block: the fix keeps its earlier slot key, and a task needs it by
// the stored block key. That task belongs to the next change, so it does not hold the fix. The
// control row adds an unstarted current task, which holds the fix.
func TestANeedByAMovedFixsBlockBelongsToTheNextChange(t *testing.T) {
	t.Parallel()
	const issue = "LEG-1"
	fix := PlanTask{ID: "x-doc", BlockID: issue + "/plan#x-doc@1", SlotKey: "default/x", Role: "implementer"}
	after := PlanTask{ID: "x-after", Role: "implementer",
		QualifiedNeeds: []report.TaskNeed{{Reference: "dispatch://" + issue + "/plan#x-doc", Issue: issue, TaskKey: fix.BlockID}}}
	for _, tc := range []struct {
		name  string
		tasks []PlanTask
		held  bool
	}{
		{name: "the task that needs the fix by its block", tasks: []PlanTask{fix, after}},
		{name: "control: an unstarted current task beside them", tasks: []PlanTask{fix, after, {ID: "current", Role: "implementer"}}, held: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := TaskWorkflow{Plan: &Plan{Issue: issue, Tasks: tc.tasks}, bySlug: map[string]int{},
				byTaskKey: map[string]taskSlotState{fix.TaskKey(): {fixesDefect: "defect-receipt"}}}
			w.Issue = issue
			for i, task := range tc.tasks {
				w.Tasks = append(w.Tasks, TaskSlot{ID: task.ID, Key: task.TaskKey()})
				w.bySlug[task.ID] = i
			}
			if held, _ := w.currentChangeUnfinished(); held != tc.held {
				t.Fatalf("the next change is held %t, want %t: fix key %s, need key %s", held, tc.held, fix.TaskKey(), fix.BlockID)
			}
		})
	}
}

func TestArchitectPlanAttestsEachUnfinishedLocalProducer(t *testing.T) {
	t.Parallel()
	work := PlanTask{ID: "work", Role: "implementer", Merges: new(false)}
	join := PlanTask{ID: "work", Role: "joiner"}
	child := PlanTask{ID: "work", Role: "implementer", ChildIssue: "LEG-2"}
	for _, tc := range []struct {
		name        string
		group       string
		producer    PlanTask
		check       PlanTask
		wantRefusal bool
	}{
		{name: "lone implementer", producer: work, wantRefusal: true},
		{name: "only a self check", producer: PlanTask{ID: "work", Role: "implementer", Attests: []string{"work"}}, wantRefusal: true},
		{name: "lone joiner", producer: join, wantRefusal: true},
		{name: "testing attests", producer: work, check: PlanTask{ID: "check", Role: "tester", Attests: []string{"work"}}},
		{name: "review attests", producer: join, check: PlanTask{ID: "check", Role: "reviewer", Attests: []string{"work"}}},
		{name: "custom review", producer: work, check: PlanTask{ID: "check", Role: "audit", Type: "review", Attests: []string{"work"}}},
		{name: "repository checker", producer: work, check: PlanTask{ID: "check", Role: "audit", Attests: []string{"work"}}},
		{name: "repository role without a declared kind", producer: PlanTask{ID: "work", Role: "builder"}},
		{name: "declared implementation", producer: work, check: PlanTask{ID: "check", Role: "audit", Type: "implementation", Attests: []string{"work"}}},
		{name: "declared joining", producer: work, check: PlanTask{ID: "check", Role: "audit", Type: "joining", Attests: []string{"work"}}},
		{name: "implementer named as checker", producer: work, check: PlanTask{ID: "check", Role: "implementer", Attests: []string{"work"}}},
		{name: "joiner named as checker", producer: work, check: PlanTask{ID: "check", Role: "joiner", Attests: []string{"work"}}},
		{name: "only a need", producer: work, check: PlanTask{ID: "check", Role: "tester", Needs: new([]string{"work"})}, wantRefusal: true},
		{name: "acceptance", producer: work, check: PlanTask{ID: "check", Role: RoleAcceptance, Attests: []string{"work"}}},
		{name: "planning", producer: work, check: PlanTask{ID: "check", Role: "planner", Attests: []string{"work"}}},
		{name: "architect", producer: work, check: PlanTask{ID: "check", Role: "architect", Attests: []string{"work"}}},
		{name: "merger", producer: work, check: PlanTask{ID: "check", Role: "merger", Attests: []string{"work"}}},
		{name: "retro", producer: work, check: PlanTask{ID: "check", Role: "retro", Attests: []string{"work"}}},
		{name: "child checker", producer: work, check: PlanTask{ID: "check", Role: "tester", ChildIssue: "LEG-2", Attests: []string{"work"}}},
		{name: "another task", producer: work, check: PlanTask{ID: "check", Role: "reviewer", Attests: []string{"other"}}, wantRefusal: true},
		{name: "architect only", group: "owner-alone", producer: work},
		{name: "delegated", producer: child},
	} {
		t.Run(tc.name, func(t *testing.T) {
			selected := &Plan{Group: tc.group, Tasks: []PlanTask{tc.producer}}
			if tc.check.ID != "" {
				selected.Tasks = append(selected.Tasks, tc.check)
				if tc.check.ProducesWork() {
					selected.Tasks = append(selected.Tasks, PlanTask{ID: "check-the-checker", Role: "reviewer", Attests: []string{"check"}})
				}
			}
			err := ValidateArchitectPlanAttestations(nil, selected, nil, nil)
			if tc.name == "only a self check" {
				if !errors.Is(err, ErrPlanInput) || !strings.Contains(err.Error(), "task work cannot attest itself") {
					t.Fatalf("selection returned %v, want refusal of self-attestation", err)
				}
				return
			}
			if tc.wantRefusal {
				if !errors.Is(err, ErrPlanInput) || !strings.Contains(err.Error(), "no task checks work. Add a task whose attests names work.") {
					t.Fatalf("selection returned %v, want refusal naming work", err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestArchitectPlanCanOmitTheAttesterOfUnchangedFinishedWork(t *testing.T) {
	t.Parallel()
	work := PlanTask{ID: "work", BlockID: "LEG-1/plan-md#work@1", Role: "implementer", Merges: new(false)}
	check := PlanTask{ID: "check", Role: "tester", Attests: []string{"work"}}
	join := PlanTask{ID: "join", BlockID: "LEG-1/plan-md#join@1", Role: "joiner", Merges: new(true), Needs: new([]string{"work"})}
	joinCheck := PlanTask{ID: "check-join", Role: "reviewer", Attests: []string{"join"}}
	for _, tc := range []struct {
		name        string
		ready       *bool
		reported    bool
		delivered   bool
		included    bool
		joined      bool
		completed   bool
		changed     bool
		adopted     bool
		transferred bool
		cancelled   bool
		held        bool
		neededLater bool
		recorded    string
		merges      *bool
		wantRefusal bool
	}{
		{name: "no standing report", wantRefusal: true},
		{name: "completed without a commit", completed: true},
		{name: "finished without a merge", reported: true},
		{name: "delivered", reported: true, delivered: true},
		{name: "delivery proof missing", reported: true, delivered: true, ready: new(false), wantRefusal: true},
		{name: "delivery proof stands", reported: true, ready: new(true)},
		{name: "changed work after a delivery", reported: true, delivered: true, changed: true, wantRefusal: true},
		{name: "first authored block keeps finished generated work", reported: true, delivered: true, adopted: true},
		{name: "transfer of finished work", reported: true, delivered: true, transferred: true},
		{name: "transfer of unfinished work", transferred: true, wantRefusal: true},
		{name: "included in an unfinished merge", reported: true, included: true, wantRefusal: true},
		{name: "included in a finished merge", reported: true, included: true, joined: true},
		{name: "released work recorded as an implementation owes its own merge", reported: true, recorded: "implementation", wantRefusal: true},
		{name: "held work recorded as an implementation with proof of its own merge", reported: true, held: true, recorded: "implementation", merges: new(true), ready: new(true)},
		{name: "work recorded as an implementation that merges with nothing", reported: true, recorded: "implementation", merges: new(false)},
		{name: "work recorded as testing", reported: true, recorded: "testing"},
		{name: "held work recorded as an implementation that a new producer needs", reported: true, held: true, recorded: "implementation", neededLater: true, wantRefusal: true},
		{name: "cancelled work recorded as an implementation", reported: true, held: true, recorded: "implementation", cancelled: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			work := work
			if tc.recorded != "" {
				work.Role, work.Merges = "client-generator", tc.merges
			}
			previous := &Plan{ID: "plan", Issue: "LEG-1", Document: &PlanDocument{ArtifactID: "document", Version: 1},
				Tasks: []PlanTask{work, check}}
			selected := &Plan{ID: previous.ID, Issue: previous.Issue, Document: &PlanDocument{ArtifactID: "document", Version: 2},
				Tasks: []PlanTask{work}}
			if tc.adopted {
				previous.Tasks[0].BlockID = ""
				previous.Source, selected.Source = PlanSourceDefault, PlanSourceOwner
				previous.Generation, selected.Generation = 1, 1
				previous.Document = nil
				previous.CarryTaskSlotKeys(selected.ID, &selected.Source, &selected.Generation, selected.Tasks)
			}
			if tc.transferred {
				selected.Tasks[0].ID, selected.Tasks[0].BlockID = "moved", "LEG-1/plan-md#moved@1"
				if err := previous.TransferTaskSlotKeys(selected.Tasks, []report.PlanTaskTransfer{{Task: work.ID, Binding: "moved"}}); err != nil {
					t.Fatal(err)
				}
			}
			if tc.changed {
				selected.Tasks[0].Agent = "replacement"
			}
			if tc.included {
				previous.Tasks = append(previous.Tasks, join, joinCheck)
				selected.Tasks = append(selected.Tasks, join, joinCheck)
			}
			if tc.neededLater {
				selected.Tasks = append(selected.Tasks,
					PlanTask{ID: "bundle", BlockID: "LEG-1/plan-md#bundle@1", Role: "implementer", Merges: new(false), Needs: new([]string{"work"})},
					PlanTask{ID: "check-bundle", Role: "reviewer", Attests: []string{"bundle"}})
			}
			slot := TaskSlot{ID: work.ID, Key: previous.Tasks[0].TaskKey(), CompletedWithoutCommit: tc.completed, DeliveryReady: tc.ready,
				Cancelled: tc.cancelled}
			if tc.held {
				slot.Attempt = "written"
			}
			prior := &TaskWorkflow{Plan: previous, byTaskKey: map[string]taskSlotState{slot.Key: {index: 0}},
				byAttempt: make(map[string]taskAttemptState)}
			prior.Issue = previous.Issue
			if tc.reported {
				prior.Attempts = []TaskAttempt{{ID: "written", TaskKey: slot.Key, Definition: report.AttemptPlanTask(work),
					RoleType: tc.recorded, PassStands: true, Delivered: tc.delivered}}
				prior.byTaskKey[slot.Key] = taskSlotState{index: 0, resultAttempt: "written"}
				prior.byAttempt["written"] = taskAttemptState{index: 0}
			}
			if tc.joined {
				prior.Attempts = append(prior.Attempts, TaskAttempt{ID: "joined", TaskKey: join.TaskKey(),
					Definition: report.AttemptPlanTask(join), PassStands: true, Delivered: true, Inputs: []AttemptInput{{Attempt: "written"}}})
				prior.byAttempt["joined"] = taskAttemptState{index: 1}
			}
			prior.Tasks = []TaskSlot{slot}
			err := ValidateArchitectPlanAttestations(previous, selected, prior, nil)
			if tc.wantRefusal && !errors.Is(err, ErrPlanInput) || !tc.wantRefusal && err != nil {
				t.Fatalf("selection returned %v, want refusal=%t", err, tc.wantRefusal)
			}
		})
	}
}

// The release before this one restores and cancels a slot with the statements below, copied from
// its SyncTaskPlan: neither names the cancellation columns. Its restore must still clear the slot's
// cancellation, and its next cancellation must not inherit the one a restore removed.
const (
	releaseBeforeRestore = `
		insert into workflow_task_slots as slot (issue_key, task_key, task_id, fixes_defect, merges)
		select $1, t.key, t.slug, nullif(t.defect, '')::uuid, t.merges
		from unnest($2::text[], $3::text[], $4::text[], $5::boolean[]) t(key, slug, defect, merges)
		on conflict (issue_key, task_key) do update
		set task_id = excluded.task_id, fixes_defect = excluded.fixes_defect, merges = excluded.merges,
		    cancelled = false,
		    attempt = case when slot.cancelled then null else slot.attempt end,
		    result_attempt = case when slot.cancelled then null else slot.result_attempt end,
		    closed_at = case when slot.cancelled then null else slot.closed_at end,
		    release_id = case when slot.cancelled then null else slot.release_id end
		where slot.cancelled or slot.task_id <> excluded.task_id
			or slot.fixes_defect is distinct from excluded.fixes_defect or slot.merges is distinct from excluded.merges`
	releaseBeforeCancel = `
			update workflow_task_slots set cancelled = true, readiness_revision = readiness_revision + 1,
				cancel_reason = $3::jsonb->>task_id
			where issue_key = $1 and not cancelled and task_key = any($2::text[])`
)

func TestTheReleaseBeforeRestoresASlotWithoutItsCancellation(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	const issue = "LEG-1"
	seedIssues(t, pool, "LEG", seededIssue{issue, "todo", nil})
	prior := &Plan{ID: uuid.NewString(), Issue: issue, Tasks: []PlanTask{{ID: "keep", Role: "implementer"}, {ID: "drop", Role: "implementer"}}}
	removal := &Plan{ID: uuid.NewString(), Issue: issue, Tasks: []PlanTask{{ID: "keep", Role: "implementer"}}}
	tx, err := pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	if err := SyncTaskPlan(t.Context(), tx, issue, nil, prior, nil); err != nil {
		t.Fatal(err)
	}
	if err := SyncTaskPlan(t.Context(), tx, issue, prior, removal, map[string]string{"drop": "Out of scope."}); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	if cancelled, plan, version := slotCancellation(t, pool, issue); !cancelled || plan == nil || *plan != removal.ID || version == nil || *version != 0 {
		t.Fatalf("the removal left cancelled=%t plan %v version %v, want plan %s version 0", cancelled, heldOrNone(plan), heldOrNone(version), removal.ID)
	}
	if _, err := pool.Exec(t.Context(), releaseBeforeRestore, issue, []string{"default/keep", "default/drop"},
		[]string{"keep", "drop"}, []string{"", ""}, []bool{false, false}); err != nil {
		t.Fatalf("restore as the release before does: %v", err)
	}
	if cancelled, plan, version := slotCancellation(t, pool, issue); cancelled || plan != nil || version != nil {
		t.Errorf("the release before's restore left cancelled=%t plan %v version %v, want an active slot with no cancellation", cancelled, heldOrNone(plan), heldOrNone(version))
	}
	if _, err := pool.Exec(t.Context(), releaseBeforeCancel, issue, []string{"default/drop"}, `{"drop":"Out of scope."}`); err != nil {
		t.Fatalf("cancel as the release before does: %v", err)
	}
	if cancelled, plan, version := slotCancellation(t, pool, issue); !cancelled || plan != nil || version != nil {
		t.Errorf("the release before's cancellation left cancelled=%t plan %v version %v, want a cancelled slot with no cancellation", cancelled, heldOrNone(plan), heldOrNone(version))
	}
}

func slotCancellation(t *testing.T, pool *store.Pool, issue string) (bool, *string, *int64) {
	t.Helper()
	var cancelled bool
	var plan *string
	var version *int64
	if err := pool.QueryRow(t.Context(), `select cancelled, cancellation_plan_id::text, cancellation_plan_version
		from workflow_task_slots where issue_key = $1 and task_key = 'default/drop'`, issue).Scan(&cancelled, &plan, &version); err != nil {
		t.Fatal(err)
	}
	return cancelled, plan, version
}

// heldOrNone prints a nullable cancellation column, naming an absent one.
func heldOrNone[T any](value *T) any {
	if value == nil {
		return "(none)"
	}
	return *value
}

// TestAPlanVersionThatChangesARoleOrModelOpensANewAttemptWhereNoAgentWorked checks the attempts that
// a selected plan version replaces. A change of a task's role, type or model gives its current
// attempt, where no launch bound a session, a new attempt under the new definition after it, and
// the replaced attempt keeps its launch, whose later confirmation Dispatch refuses, so the daemon
// that confirms it right before its process starts starts none. A change of the text alone, an
// attempt whose launch bound a session, a replay of the version and a first selection keep the attempt.
func TestAPlanVersionThatChangesARoleOrModelOpensANewAttemptWhereNoAgentWorked(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := storetest.Open(t).Pool
	const issue = "LEG-1"
	const listed = "test-provider/listed"
	seedIssues(t, pool, "LEG", seededIssue{issue, "todo", nil})
	cases := []struct {
		id              string
		launched, bound bool
		edit            func(*PlanTask)
		renewed         bool
	}{
		{id: "role", launched: true, edit: func(task *PlanTask) { task.Role = "auditor" }, renewed: true},
		{id: "model", launched: true, edit: func(task *PlanTask) { task.Model = listed }, renewed: true},
		{id: "type", edit: func(task *PlanTask) { task.Type = "reviewing" }, renewed: true},
		{id: "text", launched: true, edit: func(task *PlanTask) { task.Text = "Check the change again." }},
		{id: "bound", launched: true, bound: true, edit: func(task *PlanTask) { task.Model = listed }},
	}
	document := uuid.NewString()
	plan := uuid.NewString()
	var first, second []PlanTask
	for _, tc := range cases {
		task := PlanTask{ID: tc.id, Role: "checker", Type: "testing", Text: "Check the change."}
		first = append(first, task)
		tc.edit(&task)
		second = append(second, task)
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	selectVersion := func(previous *Plan, version int, tasks []PlanTask) *Plan {
		t.Helper()
		written, _, err := PutPlan(ctx, tx, PlanWrite{ID: plan, Issue: issue, Project: new("LEG"), Generation: new(int64(1)),
			Source: new(PlanSourceOwner), Document: PlanDocument{ArtifactID: document, Version: version}, Tasks: tasks}, daemon, minute(version))
		if err != nil {
			t.Fatalf("write plan version %d: %v", version, err)
		}
		if err := SyncTaskPlan(ctx, tx, issue, previous, &written, nil); err != nil {
			t.Fatalf("select plan version %d: %v", version, err)
		}
		return &written
	}
	v1 := selectVersion(nil, 1, first)
	refused := make(map[string]string, len(cases))
	bindings := make(map[string]string, len(cases))
	for i, tc := range cases {
		var run string
		if err := tx.QueryRow(ctx, `with attempt as (
			insert into workflow_task_attempts (issue_key, task_key, task_id, team_run, team_project, plan_id, plan_version, task)
			values ($1, $2, $3, gen_random_uuid(), 'LEG', $4, 1, $5::jsonb) returning id
		) update workflow_task_slots set attempt = (select id from attempt)
		where issue_key = $1 and task_key = $2 returning attempt::text`,
			issue, first[i].TaskKey(), tc.id, v1.ID, first[i]).Scan(&run); err != nil {
			t.Fatal(err)
		}
		refused[tc.id] = run
		bindings[tc.id] = uuid.NewString()
		if !tc.launched {
			continue
		}
		session := ""
		if tc.bound {
			session = "running-session"
		}
		if _, err := tx.Exec(ctx, `insert into workflow_run_launches
			(issue_key, run_id, launch, task, kind, place, start_no, session, binding_id)
			values ($1, $2::uuid, 1, $2::uuid::text, 'task', 0, 1, $3, $4::uuid)`, issue, run, session, bindings[tc.id]); err != nil {
			t.Fatal(err)
		}
	}
	type held struct {
		attempt, previous, role, model, kind string
		launches                             int
	}
	read := func(i int) held {
		t.Helper()
		var h held
		if err := tx.QueryRow(ctx, `select s.attempt::text, coalesce(a.previous_attempt::text, ''), a.task->>'role',
				coalesce(a.task->>'model', ''), coalesce(a.task->>'type', ''),
				(select count(*) from workflow_run_launches l where l.issue_key = s.issue_key and l.run_id = $3::uuid)
			from workflow_task_slots s join workflow_task_attempts a on a.issue_key = s.issue_key and a.id = s.attempt
			where s.issue_key = $1 and s.task_key = $2`, issue, first[i].TaskKey(), refused[cases[i].id]).Scan(
			&h.attempt, &h.previous, &h.role, &h.model, &h.kind, &h.launches); err != nil {
			t.Fatal(err)
		}
		return h
	}
	v2 := selectVersion(v1, 2, second)
	renewed := make([]held, len(cases))
	w, err := ReadTaskWorkflow(ctx, tx, issue)
	if err != nil {
		t.Fatal(err)
	}
	for i, tc := range cases {
		got := read(i)
		renewed[i] = got
		wantLaunches := 0
		if tc.launched {
			wantLaunches = 1
		}
		if got.launches != wantLaunches {
			t.Errorf("%s: the first attempt holds %d launches, want %d", tc.id, got.launches, wantLaunches)
		}
		if !tc.renewed {
			if got.attempt != refused[tc.id] {
				t.Errorf("%s: version 2 replaced attempt %s with %s, want it kept", tc.id, refused[tc.id], got.attempt)
			}
			continue
		}
		if got.attempt == refused[tc.id] || got.previous != refused[tc.id] || got.role != second[i].Role ||
			got.model != second[i].Model || got.kind != second[i].Type {
			t.Errorf("%s: version 2 left %+v, want a new attempt after %s with role %q, model %q and type %q",
				tc.id, got, refused[tc.id], second[i].Role, second[i].Model, second[i].Type)
			continue
		}
		old, next := w.Attempt(refused[tc.id]), w.Attempt(got.attempt)
		if old == nil || old.Current || next == nil || !next.Current ||
			next.Previous != old.ID || len(next.Launches) != 0 || next.PlanVersion != 2 {
			t.Errorf("%s: the workflow shows the first attempt %+v and the new attempt %+v, want the new one current with no launch under version 2",
				tc.id, old, next)
			continue
		}
		if tc.launched {
			late := RunLaunch{Run: old.ID, Number: 1, Session: "late-session", BindingID: bindings[tc.id]}
			if _, err := w.ConfirmTaskLaunch(ctx, tx, old, late, LaunchTurn{Number: 1, First: true}, nil, false); !errors.Is(err, ErrTaskStale) {
				t.Errorf("%s: the confirmation of the replaced attempt's unbound launch answered %v, want %v", tc.id, err, ErrTaskStale)
			}
		}
	}
	selectVersion(v2, 2, second)
	for i, tc := range cases {
		if got := read(i); got.attempt != renewed[i].attempt {
			t.Errorf("%s: a replay of version 2 replaced attempt %s with %s", tc.id, renewed[i].attempt, got.attempt)
		}
	}
	third := slices.Clone(second)
	for i := range third {
		third[i].Role = "tester"
	}
	selectVersion(nil, 3, third)
	for i, tc := range cases {
		if got := read(i); got.attempt != renewed[i].attempt {
			t.Errorf("%s: a selection with no previous version replaced attempt %s with %s", tc.id, renewed[i].attempt, got.attempt)
		}
	}
}
