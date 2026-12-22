package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/google/uuid"
)

// TestCaptureTheStepsReadOfEachStateTableRow writes the answer of GET /api/v1/issues/{key}/steps
// for each row of the Steps model's state table while two tasks run, one file per row. Each row
// seeds its own issue through the route's own writes, as the daemon writes them (plan records and
// step runs over the daemon's credential). It writes into STEPS_CAPTURE_DIR where that is set, and
// otherwise into a directory of its own, so every run with a database takes each row through the
// writes and the read a capture depends on.
func TestCaptureTheStepsReadOfEachStateTableRow(t *testing.T) {
	t.Parallel()
	dir := os.Getenv("STEPS_CAPTURE_DIR")
	if dir == "" {
		dir = t.TempDir()
	}
	handler := newTestHandler(t)
	daemon := daemonSessionOf("LEG")
	type task = map[string]any
	example := []task{
		{"id": "a", "steps": []string{"implementer", "reviewer"}, "needs": []string{}},
		{"id": "b", "steps": []string{"implementer", "reviewer"}, "needs": []string{}},
		{"id": "c", "steps": []string{"implementer:cd", "reviewer:r"}, "needs": []string{"b"}},
		{"id": "d", "steps": []string{"implementer:cd", "reviewer:r"}, "needs": []string{"a", "c"}},
		{"id": "e", "steps": []string{"tester"}, "needs": []string{"d"}},
	}
	plan := func(issue, id, artifact string, version int, tasks []task) {
		t.Helper()
		putPlanRecordOK(t, handler, issue, id, map[string]any{
			"actor": daemon, "generation": 1, "source": "owner", "artifact_id": artifact, "version": version, "tasks": tasks,
		})
	}
	start := func(issue, taskID, role string, place, minute int) string {
		t.Helper()
		return startRun(t, handler, "LEG", issue, taskID, role, place, 1, at(minute))
	}
	end := func(issue, run, taskID, role string, place, minute int, result string, returnedTo int) {
		t.Helper()
		body := map[string]any{"actor": daemon, "task": taskID, "step": place, "kind": "step", "role": role,
			"generation": 1, "result": result, "ended_at": at(minute)}
		if returnedTo > 0 {
			body["returned_to"] = returnedTo
		}
		putStepOK(t, handler, issue, run, body)
	}
	write := func(row, issue string) {
		t.Helper()
		response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue+"/steps", nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("read the steps of %s for row %s: status=%d body=%s", issue, row, response.Code, response.Body.String())
		}
		var pretty bytes.Buffer
		if err := json.Indent(&pretty, response.Body.Bytes(), "", "  "); err != nil {
			t.Fatalf("indent the answer of row %s: %v", row, err)
		}
		pretty.WriteByte('\n')
		if err := os.WriteFile(filepath.Join(dir, row+".json"), pretty.Bytes(), 0o644); err != nil {
			t.Fatalf("write row %s: %v", row, err)
		}
		t.Logf("row %s: issue %s, %d bytes", row, issue, pretty.Len())
	}

	// The plan before any run: version 1 of the example plan, no run recorded.
	issue := createTestIssue(t, handler, "LEG", "The plan before any run")
	plan(issue, uuid.NewString(), uuid.NewString(), 1, example)
	write("plan-before-any-run", issue)

	// A and B both running: the first step of each started, neither ended.
	issue = createAdvancingIssue(t, handler, map[string]any{"project": "LEG", "title": "A and B both running"}, "alice").Key
	plan(issue, uuid.NewString(), uuid.NewString(), 1, example)
	start(issue, "a", "implementer", 1, 0)
	start(issue, "b", "implementer", 1, 1)
	write("two-running", issue)

	// A task whose step waits for its join (C: B is done, C's first step has no run) and one whose
	// step waits for its agent (Y: X holds agent k and runs, Y names k and has no run), while A runs.
	issue = createAdvancingIssue(t, handler, map[string]any{"project": "LEG", "title": "A step waits for its join, another for its agent"}, "alice").Key
	plan(issue, uuid.NewString(), uuid.NewString(), 1, []task{
		{"id": "a", "steps": []string{"implementer", "reviewer"}, "needs": []string{}},
		{"id": "b", "steps": []string{"implementer", "reviewer"}, "needs": []string{}},
		{"id": "c", "steps": []string{"implementer:cd", "reviewer:r"}, "needs": []string{"b"}},
		{"id": "x", "steps": []string{"implementer:k"}, "needs": []string{}},
		{"id": "y", "steps": []string{"implementer:k"}, "needs": []string{}},
		{"id": "e", "steps": []string{"tester"}, "needs": []string{"a", "c", "x", "y"}},
	})
	start(issue, "a", "implementer", 1, 0)
	end(issue, start(issue, "b", "implementer", 1, 0), "b", "implementer", 1, 5, "passed", 0)
	end(issue, start(issue, "b", "reviewer", 2, 6), "b", "reviewer", 2, 10, "passed", 0)
	start(issue, "x", "implementer", 1, 1)
	write("waits-for-join-and-for-agent", issue)

	// A stopped while B advances: A's first step ended stopped; B's first passed and its second runs.
	issue = createAdvancingIssue(t, handler, map[string]any{"project": "LEG", "title": "A stopped while B advances"}, "alice").Key
	plan(issue, uuid.NewString(), uuid.NewString(), 1, example)
	end(issue, start(issue, "a", "implementer", 1, 0), "a", "implementer", 1, 4, "stopped", 0)
	end(issue, start(issue, "b", "implementer", 1, 0), "b", "implementer", 1, 5, "passed", 0)
	start(issue, "b", "reviewer", 2, 6)
	write("stopped-while-other-advances", issue)

	// A return and a new attempt of A: A's review failed back to place 1, and A's implementer runs
	// again, while B runs.
	issue = createAdvancingIssue(t, handler, map[string]any{"project": "LEG", "title": "A return and a new attempt of A"}, "alice").Key
	plan(issue, uuid.NewString(), uuid.NewString(), 1, example)
	end(issue, start(issue, "a", "implementer", 1, 0), "a", "implementer", 1, 5, "passed", 0)
	end(issue, start(issue, "a", "reviewer", 2, 6), "a", "reviewer", 2, 10, "failed", 1)
	start(issue, "a", "implementer", 1, 11)
	start(issue, "b", "implementer", 1, 0)
	write("return-and-new-attempt", issue)

	// A later version that adds a task: version 2 of the same plan adds F, which needs nothing,
	// while A and B run.
	issue = createAdvancingIssue(t, handler, map[string]any{"project": "LEG", "title": "A later version adds a task"}, "alice").Key
	id, artifact := uuid.NewString(), uuid.NewString()
	plan(issue, id, artifact, 1, example)
	start(issue, "a", "implementer", 1, 0)
	start(issue, "b", "implementer", 1, 1)
	plan(issue, id, artifact, 2, append(append([]task{}, example...), task{"id": "f", "steps": []string{"implementer", "reviewer"}, "needs": []string{}}))
	write("later-version-adds-task", issue)

	// A node that records no needs: a daemon of the release before wrote the plan's tasks with no
	// needs key, while both tasks run.
	issue = createAdvancingIssue(t, handler, map[string]any{"project": "LEG", "title": "A node that records no needs"}, "alice").Key
	plan(issue, uuid.NewString(), uuid.NewString(), 1, []task{
		{"id": "a", "steps": []string{"implementer", "reviewer"}},
		{"id": "b", "steps": []string{"implementer", "reviewer"}},
	})
	start(issue, "a", "implementer", 1, 0)
	start(issue, "b", "implementer", 1, 1)
	write("node-without-needs", issue)
}
