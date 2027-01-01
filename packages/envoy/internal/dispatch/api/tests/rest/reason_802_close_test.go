//go:build testhooks

package rest_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/workflowstore"
)

// INFRA-9633's two generations, as the daemon's own import writes them. testdata/reason802 holds the
// payloads the producer wrote with the conversion that carries the delivering generation; the
// fixture and the producer are on the daemon side (dispatch://INFRA-3570/artifact/reason-802-trace-md,
// section 8). The commits are the issue's own.
const (
	reason802Repository  = "theorem-labs/agent-infra"
	reason802Pull        = 22004
	reason802PullHead    = "d093ac43495aed0f012614d6bc6462a6df7a01fc"
	reason802Squash      = "4e9a0da6ec134ccbb4fac2b2b2ef657c36b32a4a"
	reason802Delivered   = "5c897a43-a9c3-5f4f-9ade-afd4f4baaa34"
	reason802Planner     = "7f6f0a4e-2c91-4c2e-9d3b-1b0c2f5a8e41"
	reason802Session     = "session-9633-implementer"
	reason802Binding     = "dcad6d1c-be3c-538f-9fbb-614016f8adac"
	reason802UnmergedSHA = "1111111111111111111111111111111111111111"
)

type reason802Import struct {
	body     map[string]any
	team     string
	commit   string
	handoff  string
	session  string
	handoffs []string
	sessions []string
	planner  map[string]any
}

// reason802Payload reads one producer payload and makes the three adaptations the Dispatch side owns:
// the team run becomes this test's own UUID, each launch stands on the branch of this test's issue, and the
// delivered attempt of the earlier generation is selected as the slot's result. The planner keeps custody, so its history is retained.
func reason802Payload(t *testing.T, dir, variant, issue string, stamp bool) reason802Import {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("../../testdata", dir, variant+".json"))
	if err != nil {
		t.Fatalf("read the %s payload: %v", variant, err)
	}
	var body map[string]any
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatalf("decode the %s payload: %v", variant, err)
	}
	team := uuid.NewString()
	body["import_id"] = uuid.NewString()
	if _, held := body["team_run"]; held {
		body["team_run"] = team
	}
	plan, _ := body["plan"].(map[string]any)
	if plan == nil {
		t.Fatalf("the %s payload has no plan", variant)
	}
	plan["id"] = uuid.NewString()
	loaded := reason802Import{body: body, team: team}
	attempts, _ := body["attempts"].([]any)
	if len(attempts) < 2 {
		t.Fatalf("the %s payload holds %d attempts, want at least the delivered one and the planner", variant, len(attempts))
	}
	for _, entry := range attempts {
		attempt, _ := entry.(map[string]any)
		attempt["team_run"] = team
		launches, _ := attempt["launches"].([]any)
		for _, launched := range launches {
			launch, _ := launched.(map[string]any)
			if placement, held := launch["placement"].(map[string]any); held {
				placement["place_key"] = "legion/" + issue
			}
		}
		switch attempt["id"] {
		case reason802Delivered:
			if stamp {
				attempt["result"] = true
			}
			receipt, _ := attempt["report"].(map[string]any)
			if receipt == nil {
				t.Fatalf("the %s payload's delivered attempt carries no report", variant)
			}
			loaded.commit, _ = receipt["commit"].(string)
			loaded.handoff, _ = receipt["handoff_id"].(string)
			loaded.session, _ = receipt["session"].(string)
		case reason802Planner:
			loaded.planner = attempt
		}
		// Every carried report names the daemon's issue and its own handoff. Re-target the issue and
		// keep each handoff, which newReason802Rig carries into this Dispatch under its own id.
		if receipt, held := attempt["report"].(map[string]any); held {
			receipt["issue"] = issue
			if id, _ := receipt["handoff_id"].(string); id != "" && !slices.Contains(loaded.handoffs, id) {
				loaded.handoffs = append(loaded.handoffs, id)
			}
			if session, _ := receipt["session"].(string); session != "" && !slices.Contains(loaded.sessions, session) {
				loaded.sessions = append(loaded.sessions, session)
			}
		}
	}
	if loaded.commit == "" || loaded.planner == nil {
		t.Fatalf("the %s payload is not the two-generation shape: %+v", variant, body)
	}
	return loaded
}

type reason802Rig struct {
	testserver.TaskWorkflowRig
	loaded reason802Import
	task   string
}

func newReason802Rig(t *testing.T, dir, variant string, stamp bool, edit ...func(*reason802Import)) reason802Rig {
	t.Helper()
	rig := testserver.NewTaskWorkflowRig(t)
	loaded := reason802Payload(t, dir, variant, rig.Issue.Key, stamp)
	for _, change := range edit {
		change(&loaded)
	}
	apitest.SeedExec(t, rig.Database, "the default branch of "+reason802Repository,
		`insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ($1, 'main', 'base', '{}', now()) on conflict (repo) do nothing`, reason802Repository)
	if len(loaded.handoffs) == 0 {
		t.Fatalf("the %s payload carries no handoff to carry across", variant)
	}
	// The daemon's accepted handoffs, carried into this Dispatch under their own identities. The
	// import resolves each receipt.handoff_id against these rows (workflowstore/task_import.go,
	// importTaskLaunches). Nothing here blanks a handoff.
	for i, id := range loaded.handoffs {
		apitest.SeedExec(t, rig.Database, "carry an earlier generation's handoff",
			`insert into handoffs (id, issue_key, phase, version, body, author, step_session)
			values ($1::uuid, $2, 'implement', $4, '{}', jsonb_build_object('kind','session','id',$3::text), $3)`,
			id, rig.Issue.Key, loaded.sessions[i], i+1)
	}
	apitest.WantStatus(t, "import the two generations", rig.Call(t, http.MethodPut, "/workflow/import", rig.Daemon, loaded.body), http.StatusOK)

	apitest.WriteKnownMergeOnBase(t, rig.Database, reason802Repository, reason802Pull, reason802PullHead, rig.Issue.Key, "main", reason802Squash)
	apitest.VerifyFixturePullRepository(t, rig.Database, reason802Repository, reason802Pull)
	return reason802Rig{TaskWorkflowRig: rig, loaded: loaded, task: "default"}
}

func (rig reason802Rig) Revision(t *testing.T) int {
	t.Helper()
	return apitest.ReadMarkedIssueState(t, rig.Database, rig.Issue.Key).LastSeq
}

func (rig reason802Rig) Close(t *testing.T) *httptest.ResponseRecorder {
	t.Helper()
	return rig.Call(t, http.MethodPost, "/close", rig.Daemon,
		map[string]any{"request_id": uuid.NewString(), "expected_revision": rig.Revision(t)})
}

// endPlanner drives generation 4's no-work planner to its real end through the release routes. It is
// not a cancel: a cancelled slot answers no result at all. OpenTask keeps the slot's selected result
// because a planner that built nothing neither passed nor delivered.
func (rig reason802Rig) endPlanner(t *testing.T) {
	t.Helper()
	release := uuid.NewString()
	apitest.WantStatus(t, "release the planner's custody", rig.Call(t, http.MethodPost, "/tasks/"+rig.task+"/release/close", rig.Daemon,
		map[string]any{"team_run": rig.loaded.team, "attempt": reason802Planner, "release_id": release}), http.StatusOK)
	apitest.WantStatus(t, "end the planner", rig.Call(t, http.MethodPost, "/tasks/"+rig.task+"/release/open", rig.Daemon,
		map[string]any{"team_run": rig.loaded.team, "release_id": release, "ended": []workflowstore.LaunchEnd{}}), http.StatusOK)
}

// TestTheEarlierProvenResultStandsOnlyWhenTheNoWorkPlannerEnds is the paired protected close of
// INFRA-9633's shape, three ways.
func TestTheEarlierProvenResultStandsOnlyWhenTheNoWorkPlannerEnds(t *testing.T) {
	newAnchoredRig := func(t *testing.T, variant string) reason802Rig {
		t.Helper()
		return newReason802Rig(t, "reason802", variant, false, func(loaded *reason802Import) {
			for _, entry := range loaded.body["attempts"].([]any) {
				attempt := entry.(map[string]any)
				if attempt["id"] != reason802Delivered {
					continue
				}
				receipt := attempt["report"].(map[string]any)
				for _, entry := range attempt["launches"].([]any) {
					launch := entry.(map[string]any)
					if launch["number"] != receipt["launch"] {
						continue
					}
					placement := launch["placement"].(map[string]any)
					if placement["repository"] != reason802Repository || placement["pull_request"] != float64(reason802Pull) {
						t.Fatalf("the delivered launch names a different pull: %+v", placement)
					}
					placement["repository_id"], placement["pull_id"] = apitest.TestPullIDs(reason802Repository, reason802Pull)
					return
				}
			}
			t.Fatal("the captured receipt names no launch of the delivered attempt")
		})
	}
	t.Run("the current head closes once the planner has ended", func(t *testing.T) {
		rig := newAnchoredRig(t, "current-head")
		testserver.WantCloseRefused(t, rig.Close(t), apicode.CloseDeliveryMissing, rig.task)
		rig.endPlanner(t)
		testserver.WantClosed(t, rig.Close(t), core.CloseOutcomeClosedForTest)
	})
	t.Run("a truly unmerged earlier head stays refused", func(t *testing.T) {
		rig := newAnchoredRig(t, "unmerged")
		testserver.WantCloseRefused(t, rig.Close(t), apicode.CloseDeliveryMissing, rig.task)
		rig.endPlanner(t)
		testserver.WantCloseRefused(t, rig.Close(t), apicode.CloseDeliveryMissing, rig.task)
	})
	t.Run("the genuinely later attempt displaces the result until it ends", func(t *testing.T) {
		rig := newAnchoredRig(t, "current-head")
		// Generation 4's planner is a real later attempt of the same task, and it holds the slot. The
		// reader takes the slot's current attempt first, so the earlier proven result does not stand
		// and the close is refused, even though the import selected it.
		tasks := rig.Snapshot(t).Tasks
		if len(tasks) != 1 || tasks[0].Attempt != reason802Planner {
			t.Fatalf("the slot's current attempt is %+v, want the later planner %s", tasks, reason802Planner)
		}
		testserver.WantCloseRefused(t, rig.Close(t), apicode.CloseDeliveryMissing, rig.task)
		rig.endPlanner(t)
		testserver.WantClosed(t, rig.Close(t), core.CloseOutcomeClosedForTest)
	})
	t.Run("an ambiguous history is refused at the import", func(t *testing.T) {
		rig := testserver.NewTaskWorkflowRig(t)
		loaded := reason802Payload(t, "reason802", "ambiguous", rig.Issue.Key, false)
		_ = loaded
		// Two earlier results cannot both stand for the slot. The receiver refuses the import rather
		// than choose between them.
		attempts, _ := loaded.body["attempts"].([]any)
		for _, entry := range attempts {
			attempt, _ := entry.(map[string]any)
			if attempt["id"] == reason802Planner {
				continue
			}
			attempt["result"] = true
		}
		second := map[string]any{"id": uuid.NewString(), "task": "default", "team_run": loaded.team,
			"current": false, "result": true, "decision": "pass",
			"report": map[string]any{"id": uuid.NewString(), "issue": rig.Issue.Key, "launch": 1,
				"session": loaded.session, "verdict": "pass", "commit": reason802PullHead}}
		second["report"].(map[string]any)["run"] = second["id"]
		loaded.body["attempts"] = append(attempts, second)
		apitest.WantStatus(t, "refuse an import that names two results for one task",
			rig.Call(t, http.MethodPut, "/workflow/import", rig.Daemon, loaded.body), http.StatusConflict)
	})
	t.Run("with no result selected the close stays refused", func(t *testing.T) {
		rig := newReason802Rig(t, "reason802", "ambiguous", false)
		// This is the producer's "selects none": an ambiguous history leaves the slot with no result,
		// so ending the planner leaves nothing to stand and the close is refused.
		testserver.WantCloseRefused(t, rig.Close(t), apicode.CloseDeliveryMissing, rig.task)
		rig.endPlanner(t)
		testserver.WantCloseRefused(t, rig.Close(t), apicode.CloseDeliveryMissing, rig.task)
	})
}
