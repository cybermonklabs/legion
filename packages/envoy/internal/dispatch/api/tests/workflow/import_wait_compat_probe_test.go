//go:build testhooks

package workflow_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

// importWaitProbeBody is the import body in the shape that daemon c3f0dbe6 marshals: dispatch.TaskImportWait
// (packages/daemon/internal/dispatch/task_workflow_import.go:75-81) writes id, attempt, session, waiting_on and
// wake_at, and convertTaskWorkflowReadingSteps (daemon/task_workflow_import.go:511-514) fills them from the
// retained run's declared_wait.
func importWaitProbeBody(importID, planID, attemptID, teamID, session string, waits ...string) json.RawMessage {
	list := "["
	for i, wait := range waits {
		if i > 0 {
			list += ","
		}
		list += wait
	}
	list += "]"
	return json.RawMessage(fmt.Sprintf(`{"import_id":%q,"plan":{"id":%q,"source":"default","generation":1,`+
		`"tasks":[{"id":"published-check","role":"tester","needs":[],"merges":false}]},`+
		`"attempts":[{"id":%q,"task":"published-check","team_run":%q,"current":true,`+
		`"launches":[{"number":1,"session":%q,"binding_id":"8a8117dc-c563-4507-9d64-55ba7d6f8e8c",`+
		`"placement":{"workspace":"issue","place_key":"default/published-check"}}]}],"waits":%s}`,
		importID, planID, attemptID, teamID, session, list))
}

func importWaitProbeWait(id, attempt, session, waitingOn, wakeAt string) string {
	return fmt.Sprintf(`{"id":%q,"attempt":%q,"session":%q,"waiting_on":%q,"wake_at":%q}`, id, attempt, session, waitingOn, wakeAt)
}

func TestImportWaitCompatKeepsRetainedWaitsWithTheirDeadlines(t *testing.T) {
	rig := testserver.NewTaskWorkflowRig(t)
	issue := rig.Issue.Key
	worker := rig.Worker(t, "session-0123456789abcdef")
	importID, planID, attemptID, teamID := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	oldWait, liveWait := "9e526bc7-8b0b-433e-b346-a3d08a3d3b74", "0f0a2f55-3c4b-4d1e-9a8f-5b6c7d8e9f01"
	// An old saved wait: declared by an earlier daemon, its deadline already past when the import runs.
	past := "2026-12-27T08:00:00.123456Z"
	future := time.Now().UTC().Add(20 * time.Hour).Truncate(time.Microsecond).Format(time.RFC3339Nano)
	body := importWaitProbeBody(importID, planID, attemptID, teamID, worker.Token,
		importWaitProbeWait(oldWait, attemptID, worker.Token, "the benchmark", past),
		importWaitProbeWait(liveWait, attemptID, worker.Token, "CI of #1", future))
	t.Logf("PROBE request body: %s", body)

	first := rig.Call(t, http.MethodPut, "/workflow/import", rig.Daemon, body)
	t.Logf("PROBE first import: status %d body %s", first.Code, first.Body.String())
	apitest.CheckImportReceipt(t, first, importID, planID, 1)
	written := rig.Snapshot(t)

	replay := rig.Call(t, http.MethodPut, "/workflow/import", rig.Daemon, body)
	t.Logf("PROBE retry of the same import: status %d body %s", replay.Code, replay.Body.String())
	apitest.CheckImportReceipt(t, replay, importID, planID, 0)
	if again := rig.Snapshot(t); again.Revision != written.Revision {
		t.Errorf("PROBE the exact retry changed the issue revision from %d to %d", written.Revision, again.Revision)
	}

	var stored json.RawMessage
	if err := rig.Database.Pool.QueryRow(t.Context(), `select contents->'waits' from workflow_task_imports
		where issue_key = $1 and import_id = $2::uuid`, issue, importID).Scan(&stored); err != nil {
		t.Fatalf("PROBE read the saved import: %v", err)
	}
	t.Logf("PROBE saved import waits: %s", stored)
	var kept []map[string]any
	if err := json.Unmarshal(stored, &kept); err != nil {
		t.Fatalf("PROBE decode the saved waits: %v", err)
	}
	if len(kept) != 2 || kept[0]["id"] != oldWait || kept[0]["wake_at"] != past || kept[1]["id"] != liveWait || kept[1]["wake_at"] != future {
		t.Errorf("PROBE saved waits %v, want %s at %s and %s at %s", kept, oldWait, past, liveWait, future)
	}

	var native int
	if err := rig.Database.Pool.QueryRow(t.Context(), `select count(*) from workflow_task_waits where issue_key = $1`, issue).Scan(&native); err != nil {
		t.Fatalf("PROBE count native task waits: %v", err)
	}
	t.Logf("PROBE native task wait rows of %s after the import and its retry: %d", issue, native)
	if native != 0 {
		t.Errorf("PROBE the import declared %d native task waits; the receiver has no such write", native)
	}
	read := rig.Call(t, http.MethodGet, "/workflow", rig.Daemon, nil)
	apitest.WantStatus(t, "read the workflow", read, http.StatusOK)
	workflow := apitest.DecodeBody[struct {
		People struct {
			Waits []map[string]any `json:"waits"`
		} `json:"people"`
	}](t, read)
	t.Logf("PROBE GET /workflow people.waits: %v", workflow.People.Waits)
	for _, wait := range workflow.People.Waits {
		if wait["id"] == oldWait || wait["id"] == liveWait {
			t.Errorf("PROBE GET /workflow shows the imported wait %v", wait)
		}
	}
}

func TestImportWaitCompatReceiverRefusals(t *testing.T) {
	for _, tc := range []struct {
		name   string
		wait   func(attempt, session string) string
		status int
	}{
		{"zero deadline", func(attempt, session string) string {
			return importWaitProbeWait(uuid.NewString(), attempt, session, "the benchmark", "0001-01-01T00:00:00Z")
		}, http.StatusConflict},
		{"attempt outside the import", func(_, session string) string {
			return importWaitProbeWait(uuid.NewString(), uuid.NewString(), session, "the benchmark", "2026-12-27T08:00:00Z")
		}, http.StatusConflict},
		{"empty session", func(attempt, _ string) string {
			return importWaitProbeWait(uuid.NewString(), attempt, "", "the benchmark", "2026-12-27T08:00:00Z")
		}, http.StatusConflict},
		{"empty waiting_on", func(attempt, session string) string {
			return importWaitProbeWait(uuid.NewString(), attempt, session, "", "2026-12-27T08:00:00Z")
		}, http.StatusOK},
		{"no waiting_on member", func(attempt, session string) string {
			return fmt.Sprintf(`{"id":%q,"attempt":%q,"session":%q,"wake_at":"2026-12-27T08:00:00Z"}`, uuid.NewString(), attempt, session)
		}, http.StatusBadRequest},
		{"an unknown member", func(attempt, session string) string {
			return fmt.Sprintf(`{"id":%q,"attempt":%q,"session":%q,"waiting_on":"x","wake_at":"2026-12-27T08:00:00Z","blockers":[]}`, uuid.NewString(), attempt, session)
		}, http.StatusBadRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := testserver.NewTaskWorkflowRig(t)
			worker := rig.Worker(t, "session-0123456789abcdef")
			importID, planID, attemptID, teamID := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
			response := rig.Call(t, http.MethodPut, "/workflow/import", rig.Daemon,
				importWaitProbeBody(importID, planID, attemptID, teamID, worker.Token, tc.wait(attemptID, worker.Token)))
			t.Logf("PROBE %s: status %d body %s", tc.name, response.Code, response.Body.String())
			if response.Code != tc.status {
				t.Errorf("PROBE %s: status %d, want %d", tc.name, response.Code, tc.status)
			}
		})
	}
}
