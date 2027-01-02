//go:build testhooks

package routes_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func TestIssueTimelineIncludesUnmarkedCutoverTask(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	const instructions = "Use the pinned input.\n\nInclude the exact revision."
	document := rig.IssueDocument(t, rig.Issue.Key, "plan.md", instructions+"\n")
	session := importTimelineDefault(t, rig, document.ID, 1, instructions, true)
	checkDefault := func(stage string, answer timelineTestAnswer) {
		t.Helper()
		task := timelineTaskByKey(t, answer, "default")
		if !task.InPlan || task.Label != "Use the pinned input." || len(task.Runs) != 1 || task.Runs[0].Session != session {
			t.Errorf("%s: want the generated task in the plan with its first instruction line and retained run, got %+v", stage, task)
		}
	}
	before := timelineAnswer(t, rig.RouteTour, rig.Issue.Key, "alice")
	checkDefault("no blocks", before)
	if len(before.Tasks) != 1 {
		t.Errorf("want only the generated task before the document has blocks, got %+v", before.Tasks)
	}

	if latest := testserver.UploadIssueDocument(t, rig.Handler, rig.Issue.Key, "plan.md", instructions+"\n\n:::plan_task{#proof}\nWrite the proof.\n:::\n"); latest.ID != document.ID {
		t.Fatalf("adding a plan block made document %s, want a new version of %s", latest.ID, document.ID)
	}
	after := timelineAnswer(t, rig.RouteTour, rig.Issue.Key, "alice")
	checkDefault("one document block beside it", after)
	if len(after.Tasks) != 2 || after.Tasks[0].Key != "proof" || !after.Tasks[0].InPlan || after.Tasks[1].Key != "default" {
		t.Errorf("want the current document block followed by the generated task, got %+v", after.Tasks)
	}
}

func importTimelineDefault(t *testing.T, rig testserver.TaskWorkflowRig, document string, version int, instructions string, withRun bool) string {
	t.Helper()
	importID, planID := uuid.NewString(), uuid.NewString()
	var attemptID, session string
	attempts := []map[string]any{}
	if withRun {
		attemptID = uuid.NewString()
		session = rig.Worker(t, "session-retained-timeline-implementer").Token
		attempts = append(attempts, map[string]any{"id": attemptID, "task": "default", "team_run": uuid.NewString(), "current": true,
			"launches": []map[string]any{{"number": 1, "session": session, "binding_id": uuid.NewString(),
				"placement": map[string]any{"workspace": "issue", "place_key": "default/default"}}}})
	}
	input := map[string]any{
		"import_id": importID,
		"plan": map[string]any{"id": planID, "source": "owner", "plan_group": "owner", "generation": 1,
			"artifact_id": document, "version": version, "tasks": []map[string]any{
				{"id": "default", "role": "implementer", "text": instructions},
			}},
		"attempts": attempts,
	}
	apitest.CheckImportReceipt(t, rig.Call(t, http.MethodPut, "/workflow/import", rig.Daemon, input), importID, planID, 1)
	workflow := apitest.DecodeBody[report.TaskWorkflow](t, apitest.WantStatus(t, "read the imported workflow",
		rig.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK))
	if len(workflow.Tasks) != 1 || workflow.Tasks[0].Key != "default/default" || workflow.Tasks[0].Attempt != attemptID {
		t.Fatalf("Legion must select the imported task with the specified attempt, got %+v", workflow.Tasks)
	}
	return session
}

func TestIssueTimelineKeepsGeneratedTaskWhenItsKeyWasRemovedBeforeSelection(t *testing.T) {
	t.Parallel()
	for _, fixture := range []struct {
		name  string
		owner bool
		run   bool
	}{{"default with a run", false, true}, {"default without a run", false, false},
		{"owner import with a run", true, true}, {"owner import without a run", true, false}} {
		t.Run(fixture.name, func(t *testing.T) {
			rig := testserver.NewTaskWorkflowRig(t)
			doc := rig.IssueDocument(t, rig.Issue.Key, "plan.md", ":::plan_task{#default}\nEarlier authored task\n:::\n")
			if latest := testserver.UploadIssueDocument(t, rig.Handler, rig.Issue.Key, "plan.md", "# Unmarked plan\n"); latest.ID != doc.ID {
				t.Fatalf("removing the block made document %s, want a new version of %s", latest.ID, doc.ID)
			}
			var session string
			if fixture.owner {
				session = importTimelineDefault(t, rig, doc.ID, 2, "", fixture.run)
			} else {
				rig.WritePlan(t, rig.Issue, uuid.NewString(), map[string]any{"source": "default", "generation": 1,
					"tasks": []map[string]any{{"id": "default", "steps": []string{"implementer"}}}})
				if fixture.run {
					session = "default-worker"
					timelineRun(t, rig.RouteTour, rig.Issue, "default", session, apitest.DatabaseClock(t, rig.Database), nil)
				}
			}
			answer := timelineAnswer(t, rig.RouteTour, rig.Issue.Key, "alice")
			task := timelineTaskByKey(t, answer, "default")
			if len(answer.Tasks) != 1 || !task.InPlan || task.Label != "A toured issue" {
				t.Errorf("want only the generated task in the plan with the issue title, got %+v", answer.Tasks)
			}
			if fixture.run && (len(task.Runs) != 1 || task.Runs[0].Session != session) || !fixture.run && len(task.Runs) != 0 {
				t.Errorf("want runs from session %q, got %+v", session, task.Runs)
			}
		})
	}
}

func TestIssueTimelineUsesIssueTitleForGeneratedTaskWithoutInstructions(t *testing.T) {
	t.Parallel()
	for _, fixture := range []struct {
		name     string
		document bool
	}{{"unmarked document", true}, {"no document", false}} {
		t.Run(fixture.name, func(t *testing.T) {
			tour := testserver.NewRouteTour(t)
			issue := tour.Issue(t)
			if fixture.document {
				tour.IssueDocument(t, issue.Key, "plan.md", "# Unmarked plan\n")
			}
			tasks := []map[string]any{{"id": "default", "steps": []string{"implementer"}}}
			old := tour.WritePlan(t, issue, uuid.NewString(), map[string]any{"source": "default", "generation": 1, "tasks": tasks})
			seedTimelinePlanLabel(t, tour, old.ID, "default")
			tour.WritePlan(t, issue, uuid.NewString(), map[string]any{"source": "default", "generation": 2, "tasks": tasks})
			timelineRun(t, tour, issue, "default", "default-worker", apitest.DatabaseClock(t, tour.Database).Add(-time.Hour), nil)
			task := timelineTaskByKey(t, timelineAnswer(t, tour, issue.Key, "alice"), "default")
			if !task.InPlan || task.Label != "A toured issue" || len(task.Runs) != 1 {
				t.Fatalf("want the generated task labelled from the issue, got %+v", task)
			}
		})
	}
}

func TestIssueTimelineLabelsMultipleGeneratedTasksFromHistoryAndKeys(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	issue := tour.Issue(t)
	tour.IssueDocument(t, issue.Key, "plan.md", "# Unmarked plan\n")
	tasks := []map[string]any{
		{"id": "review", "steps": []string{"reviewer"}},
		{"id": "build", "steps": []string{"implementer"}},
	}
	old := tour.WritePlan(t, issue, uuid.NewString(), map[string]any{"source": "default", "generation": 1, "tasks": tasks})
	seedTimelinePlanLabel(t, tour, old.ID, "Review the widget")
	tour.WritePlan(t, issue, uuid.NewString(), map[string]any{"source": "default", "generation": 2, "tasks": tasks})

	answer := timelineAnswer(t, tour, issue.Key, "alice")
	review, build := timelineTaskByKey(t, answer, "review"), timelineTaskByKey(t, answer, "build")
	if len(answer.Tasks) != 2 || !review.InPlan || !build.InPlan || review.Label != "Review the widget" || build.Label != "build" {
		t.Fatalf("want the recorded label and the unlabelled task's key, got %+v", answer.Tasks)
	}
}

func seedTimelinePlanLabel(t *testing.T, tour *testserver.RouteTour, id, label string) {
	t.Helper()
	apitest.SeedExec(t, tour.Database, "keep instructions on the earlier plan only", `
		update workflow_tuples
		set to_id = jsonb_set(to_id::jsonb, '{0,text}', to_jsonb($2::text), true)::text
		where from_kind = 'plan' and from_id = $1 and kind = $3 and asserted`, id, label, workflowstore.AttributeTasks)
}

// Not parallel: captures the process logger.
func TestIssueTimelineOpensWithUnreadableOlderPlanVersion(t *testing.T) {
	tour := testserver.NewRouteTour(t)
	issue := tour.Issue(t)
	tour.WritePlan(t, issue, uuid.NewString(), map[string]any{"source": "default", "generation": 1,
		"tasks": []map[string]any{{"id": "default", "steps": []string{"implementer"}}}})
	doc := tour.IssueDocument(t, issue.Key, "plan.md", "# Earlier plan\n")
	testserver.UploadIssueDocument(t, tour.Handler, issue.Key, "plan.md", ":::plan_task{#notes}\nWrite the notes\n:::\n")
	corruptTimelineFirstPlanVersion(t, tour, doc.ID)
	timelineRun(t, tour, issue, "default", "default-worker", apitest.DatabaseClock(t, tour.Database).Add(-time.Hour), nil)
	logged := apitest.CaptureLog(t)
	answer := timelineAnswer(t, tour, issue.Key, "alice")
	notes, work := timelineTaskByKey(t, answer, "notes"), timelineTaskByKey(t, answer, "default")
	if len(answer.Tasks) != 2 || !notes.InPlan || work.InPlan || len(work.Runs) != 1 {
		t.Fatalf("want the current block with the unverified task in history, got %+v", answer.Tasks)
	}
	if log := logged.String(); !strings.Contains(log, `unreadable earlier plan version in timeline" artifact=`+doc.ID+" version=1 ") {
		t.Fatalf("want a warning with an explicit version field, got %s", log)
	}
}

func corruptTimelineFirstPlanVersion(t *testing.T, tour *testserver.RouteTour, artifact string) {
	t.Helper()
	apitest.SeedExec(t, tour.Database, "keep a corrupt delta for version one", `
		with form as (
			insert into artifact_version_forms as f (version_id, text_form, delta_base, delta, text_sha256, text_length)
			select v.id, 2, 2, '{}'::jsonb, decode(repeat('00', 32), 'hex'), 1
			from artifact_versions v where v.artifact_id = $1 and v.number = 1
			on conflict (version_id) do update set text_form = excluded.text_form, delta_base = excluded.delta_base,
				delta = excluded.delta, text_sha256 = excluded.text_sha256, text_length = excluded.text_length
			returning version_id
		)
		update artifact_versions v set markdown = null, content = null from form where v.id = form.version_id`, artifact)
	if _, err := versions.Text(t.Context(), tour.Database.Pool, artifact, 1); !errors.Is(err, versions.ErrCorruptVersion) {
		t.Fatalf("reading the version seeded with a corrupt delta returned %v", err)
	}
}

// TestIssueTimelineReadsNoHistoryBeforePlanSelection gives the timeline's optional reads a budget
// of its own, so that a slow first read does not leave them out, and compares only the statements
// that read the plan document's versions, which those optional reads never send, with the rows each
// of them returns: a read of every version returns a row for each.
func TestIssueTimelineReadsNoHistoryBeforePlanSelection(t *testing.T) {
	t.Parallel()
	trace := &timelineVersionReads{}
	tour := testserver.NewRouteTourTracing(t, trace)
	tour.Served.Hooks.TimelineOptionalBudget.Store(int64(time.Minute))
	measure := func(revisions int) []string {
		t.Helper()
		issue := tour.Issue(t)
		const latest = "# Unmarked plan\n"
		doc := tour.IssueDocument(t, issue.Key, "plan.md", latest)
		apitest.SeedExec(t, tour.Database, "record the earlier plan revisions before selecting its task", `
			insert into artifact_versions (artifact_id, number, markdown, authors, created_at)
			select a.id, n, case when n = $2 then $3 else repeat('Earlier revision. ', 1200) end, '[]', a.created_at
			from artifacts a cross join generate_series(2, $2::int) n where a.id = $1`, doc.ID, revisions, latest)
		tour.WritePlan(t, issue, uuid.NewString(), map[string]any{"source": "default", "generation": 1,
			"tasks": []map[string]any{{"id": "default", "steps": []string{"implementer"}}}})

		request := timelineRequest(t, issue.Key, "alice")
		request = request.WithContext(context.WithValue(request.Context(), apitest.CountedRead{}, true))
		before := trace.count()
		answer := timelineOf[timelineTestAnswer](t, apitest.WantStatus(t, "read the selected task",
			tour.Serve(request), http.StatusOK))
		if task := timelineTaskByKey(t, answer, "default"); !task.InPlan {
			t.Fatalf("the generated task should be in the plan: %+v", task)
		}
		versionReads := trace.since(before)
		var versionText int
		for _, read := range versionReads {
			if strings.Contains(read, "artifact_version_text(") {
				versionText++
				if !strings.Contains(read, "limit 1") {
					t.Errorf("%d revisions: a read fetched text beyond the one newest version: %s", revisions, read)
				}
			}
		}
		if versionText != 1 {
			t.Errorf("%d revisions: want only the newest version text read, got %d reads", revisions, versionText)
		}
		t.Logf("%d revisions: %d statements read the document's versions, %d of them its text", revisions, len(versionReads), versionText)
		return versionReads
	}
	if short, long := measure(1), measure(400); !slices.Equal(short, long) {
		t.Errorf("the timeline read the document's versions otherwise with 400 revisions than with one; with one:\n%s\nwith 400:\n%s",
			strings.Join(short, "\n"), strings.Join(long, "\n"))
	}
}

type timelineVersionReads struct {
	mu    sync.Mutex
	reads []string
}

type timelineVersionRead struct{}

func (v *timelineVersionReads) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if ctx.Value(apitest.CountedRead{}) == nil || !strings.Contains(data.SQL, "artifact_version") {
		return ctx
	}
	return context.WithValue(ctx, timelineVersionRead{}, data.SQL)
}

func (v *timelineVersionReads) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	if sql, read := ctx.Value(timelineVersionRead{}).(string); read {
		v.add(sql, data.CommandTag.RowsAffected())
	}
}

func (v *timelineVersionReads) TraceBatchStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	return ctx
}

func (v *timelineVersionReads) TraceBatchQuery(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchQueryData) {
	if ctx.Value(apitest.CountedRead{}) != nil && strings.Contains(data.SQL, "artifact_version") {
		v.add(data.SQL, data.CommandTag.RowsAffected())
	}
}

func (v *timelineVersionReads) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

func (v *timelineVersionReads) add(sql string, rows int64) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.reads = append(v.reads, fmt.Sprintf("%d rows: %s", rows, sql))
}

func (v *timelineVersionReads) count() int {
	v.mu.Lock()
	defer v.mu.Unlock()
	return len(v.reads)
}

func (v *timelineVersionReads) since(from int) []string {
	v.mu.Lock()
	defer v.mu.Unlock()
	return slices.Clone(v.reads[from:])
}
