//go:build testhooks

package rest_test

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

// INFRA-9633's two generations, as the daemon's own import writes them. testdata/reason802 holds the
// payloads the producer wrote with the conversion that carries the delivering generation; the
// fixture and the producer are on the daemon side (dispatch://INFRA-3570/artifact/reason-802-trace-md,
// section 8). The commits are the issue's own.
const (
	reason802Issue       = "LEGION-9633"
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
	handoffs []reason802Handoff
	planner  map[string]any
}

type reason802Handoff struct {
	id      string
	session string
}

// reason802Payload reads one producer payload and makes the three adaptations the Dispatch side owns:
// the team run becomes this test's own UUID, each launch stands on the branch of this test's issue, and the
// delivered attempt of the earlier generation is selected as the slot's result. The planner keeps custody, so its history is retained.
// It reads payloads of the current generator only, whose issue launches stand on LEGION-9633's branch (daemon placement since
// 9b48c93b); testdata/reason802/daemon-8247a797 holds older captures at default/default, which it does not read.
func reason802Payload(t *testing.T, dir, variant, issue string, stamp bool) reason802Import {
	t.Helper()
	if !filepath.IsAbs(dir) {
		dir = filepath.Join("../../testdata", dir)
	}
	raw, err := os.ReadFile(filepath.Join(dir, variant+".json"))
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
			placement, _ := launch["placement"].(map[string]any)
			if placement == nil || placement["workspace"] != "issue" || placement["place_key"] != "legion/"+reason802Issue {
				t.Fatalf("the %s payload's attempt %v has a launch off %s's own branch, which the current generator does not write (daemon placement since 9b48c93b): %+v",
					variant, attempt["id"], reason802Issue, placement)
			}
			placement["place_key"] = "legion/" + issue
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
		// keep each handoff, which keepReason802Handoffs carries into this Dispatch under its own id.
		if receipt, held := attempt["report"].(map[string]any); held {
			if receipt["issue"] != reason802Issue {
				t.Fatalf("the %s payload's attempt %v reports for issue %v, want %s", variant, attempt["id"], receipt["issue"], reason802Issue)
			}
			receipt["issue"] = issue
			if id, _ := receipt["handoff_id"].(string); id != "" {
				session, _ := receipt["session"].(string)
				if session == "" {
					t.Fatalf("the %s payload's handoff %s has no report session", variant, id)
				}
				i := slices.IndexFunc(loaded.handoffs, func(handoff reason802Handoff) bool { return handoff.id == id })
				switch {
				case i < 0:
					loaded.handoffs = append(loaded.handoffs, reason802Handoff{id: id, session: session})
				case loaded.handoffs[i].session != session:
					t.Fatalf("the %s payload's handoff %s names sessions %q and %q", variant, id, loaded.handoffs[i].session, session)
				}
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
	return importReason802Rig(t, testserver.NewTaskWorkflowRig(t), dir, variant, stamp, edit...)
}

func importReason802Rig(t *testing.T, rig testserver.TaskWorkflowRig, dir, variant string, stamp bool, edit ...func(*reason802Import)) reason802Rig {
	t.Helper()
	imported := importReason802RigWithoutMerge(t, rig, dir, variant, stamp, edit...)
	apitest.WriteKnownMergeOnBase(t, rig.Database, reason802Repository, reason802Pull, reason802PullHead, rig.Issue.Key, "main", reason802Squash)
	apitest.VerifyFixturePullRepository(t, rig.Database, reason802Repository, reason802Pull)
	return imported
}

func importReason802RigWithoutMerge(t *testing.T, rig testserver.TaskWorkflowRig, dir, variant string, stamp bool, edit ...func(*reason802Import)) reason802Rig {
	t.Helper()
	loaded := reason802Payload(t, dir, variant, rig.Issue.Key, stamp)
	for _, change := range edit {
		change(&loaded)
	}
	seedReason802(t, rig, loaded)
	apitest.WantStatus(t, "import the two generations", rig.Call(t, http.MethodPut, "/workflow/import", rig.Daemon, loaded.body), http.StatusOK)
	return reason802Rig{TaskWorkflowRig: rig, loaded: loaded, task: "default"}
}

func seedReason802(t *testing.T, rig testserver.TaskWorkflowRig, loaded reason802Import) {
	t.Helper()
	apitest.SeedExec(t, rig.Database, "the default branch of "+reason802Repository,
		`insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ($1, 'main', 'base', '{}', now()) on conflict (repo) do nothing`, reason802Repository)
	keepReason802Handoffs(t, rig, loaded)
}

func keepReason802Handoffs(t *testing.T, rig testserver.TaskWorkflowRig, loaded reason802Import) {
	t.Helper()
	if len(loaded.handoffs) == 0 {
		t.Fatal("the payload carries no handoff")
	}
	// The daemon's accepted handoffs, carried into this Dispatch under their own identities. The
	// import resolves each receipt.handoff_id against these rows (workflowstore/task_import.go,
	// importTaskLaunches). Nothing here blanks a handoff.
	for i, handoff := range loaded.handoffs {
		apitest.SeedExec(t, rig.Database, "carry an earlier generation's handoff",
			`insert into handoffs (id, issue_key, phase, version, body, author, step_session)
			values ($1::uuid, $2, 'implement', $4, '{}', jsonb_build_object('kind','session','id',$3::text), $3)`,
			handoff.id, rig.Issue.Key, handoff.session, i+1)
	}
}

func anchorReason802Delivery(t *testing.T, loaded *reason802Import) {
	t.Helper()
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
			if placement["repository_id"] != nil || placement["pull_id"] != nil {
				t.Fatalf("the imported fixture already carries GitHub IDs before the test supplies them: %+v", placement)
			}
			placement["repository_id"], placement["pull_id"] = apitest.TestPullIDs(reason802Repository, reason802Pull)
			return
		}
	}
	t.Fatal("the captured receipt names no launch of the delivered attempt")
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
	testserver.WantCloseRefused(t, rig.Close(t), apicode.CloseDeliveryMissing,
		"Its tasks "+rig.task+" have no delivered pull request merge")
	apitest.WantStatus(t, "end the planner", rig.Call(t, http.MethodPost, "/tasks/"+rig.task+"/release/open", rig.Daemon,
		map[string]any{"team_run": rig.loaded.team, "release_id": release, "ended": []workflowstore.LaunchEnd{}}), http.StatusOK)
}

// TestTheEarlierProvenResultStandsOnlyWhenTheNoWorkPlannerEnds is the paired protected close of
// INFRA-9633's shape, three ways.
func TestTheEarlierProvenResultStandsOnlyWhenTheNoWorkPlannerEnds(t *testing.T) {
	newAnchoredRig := func(t *testing.T, variant string) reason802Rig {
		t.Helper()
		return newReason802Rig(t, "reason802", variant, false, func(loaded *reason802Import) {
			anchorReason802Delivery(t, loaded)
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
		seedReason802(t, rig, loaded)
		// Two earlier results cannot both stand for the slot. The receiver refuses the import rather
		// than choose between them.
		attempts, _ := loaded.body["attempts"].([]any)
		selected := 0
		for _, entry := range attempts {
			attempt, _ := entry.(map[string]any)
			if attempt["result"] != nil && attempt["result"] != false {
				t.Fatalf("the ambiguous payload already selects attempt %v", attempt["id"])
			}
			if attempt["id"] == reason802Planner {
				continue
			}
			receipt, _ := attempt["report"].(map[string]any)
			if attempt["task"] != "default" || attempt["current"] == true || receipt == nil || attempt["decision"] != "pass" {
				t.Fatalf("the ambiguous payload's attempt %v must be a non-current attempt of the default task with a passing decision and a report", attempt["id"])
			}
			attempt["result"] = true
			selected++
		}
		if selected != 2 {
			t.Fatalf("the ambiguous payload holds %d earlier attempts, want two", selected)
		}
		apitest.RequireRefused(t, rig.Call(t, http.MethodPut, "/workflow/import", rig.Daemon, loaded.body),
			http.StatusConflict, "RUN_REPORT_CONFLICT")
		for _, entry := range attempts {
			delete(entry.(map[string]any), "result")
		}
		apitest.WantStatus(t, "import the same history with no result selected",
			rig.Call(t, http.MethodPut, "/workflow/import", rig.Daemon, loaded.body), http.StatusOK)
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

func TestNewestEarlierImportClosesOnlyAfterItsIndependentCheck(t *testing.T) {
	t.Parallel()
	dir := "reason802"
	artifacts := os.Getenv("LEGION_GO_JOB_ARTIFACTS")
	generated := artifacts != "" && os.Getenv("LEGION_TEST_REASON802_GENERATIONS_WRITE") == "1"
	if generated {
		dir = filepath.Join(artifacts, "reason802-generations")
	}
	const check = "delivery-receipt"
	const reportedCommit = "8f0ecfb8a1ee42b3e6378561532842befd2946a3"
	newFinalizedRig := func(t *testing.T, comparison string) (reason802Rig, *atomic.Int32) {
		t.Helper()
		workflow := testserver.NewTaskWorkflowRig(t)
		workflow.ServeTaskPullIdentity(reason802Repository, reason802Pull)
		testserver.SetDefaultRepository(t, workflow.Handler, core.LegionProjectOfForTest(workflow.Issue.Key), reason802Repository)
		compares := new(atomic.Int32)
		comparePrefix := "/repos/" + reason802Repository + "/compare/"
		workflow.Github.Answer(http.MethodGet, comparePrefix+reason802PullHead+"..."+reportedCommit,
			func(w http.ResponseWriter, _ *http.Request) {
				compares.Add(1)
				core.WriteJSON(w, http.StatusOK, map[string]string{"status": comparison})
			})
		workflow.Github.Answer(http.MethodGet, comparePrefix+"main..."+reason802Squash,
			func(w http.ResponseWriter, _ *http.Request) {
				core.WriteJSON(w, http.StatusOK, map[string]string{"status": "behind"})
			})
		rig := importReason802Rig(t, workflow, dir, "newest-delivered", false, func(loaded *reason802Import) {
			anchorReason802Delivery(t, loaded)
		})
		if rig.loaded.commit != reportedCommit || rig.loaded.handoff != "896a18d6-b10d-4456-aec6-076d964832f8" {
			t.Fatalf("import changed the recorded delivery: commit %s handoff %s", rig.loaded.commit, rig.loaded.handoff)
		}
		testserver.WantCloseRefused(t, rig.Close(t), apicode.CloseDeliveryMissing, rig.task)
		rig.endPlanner(t)
		verification := apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+rig.Issue.Key, "verification.md", apitest.CiCheckBlock(check, `when="after_merge"`))
		apitest.ApproveVersion(t, rig.Handler, verification.Artifact.ID, "alice", 1)
		return rig, compares
	}
	t.Run("unique-newest-delivery", func(t *testing.T) {
		rig, compares := newFinalizedRig(t, "behind")
		testserver.WantCloseRefused(t, rig.Close(t), apicode.CloseCheckPending, check)
		if got := rig.EventCount(t, rig.Issue.Key, "issue.closed"); got != 0 {
			t.Fatalf("found %d close events before the independent result", got)
		}
		testserver.CloseCheckResult(t, rig.Handler, rig.Issue.Key, check, "pass", reason802Squash)
		request := uuid.NewString()
		body := map[string]any{"request_id": request, "expected_revision": rig.Revision(t)}
		first := rig.Call(t, http.MethodPost, "/close", rig.Daemon, body)
		testserver.WantClosed(t, first, core.CloseOutcomeClosedForTest)
		again := rig.Call(t, http.MethodPost, "/close", rig.Daemon, body)
		if again.Code != first.Code || !bytes.Equal(again.Body.Bytes(), first.Body.Bytes()) {
			t.Fatalf("close replay returned %d %s, want the original %s", again.Code, again.Body.String(), first.Body.String())
		}
		state := testserver.CloseRig{RouteTour: rig.RouteTour, Issue: rig.Issue.Key, Daemon: rig.Daemon}
		mark := state.ClosedMark(t)
		if got := state.Events(t, "issue.closed"); got != 1 || mark == nil ||
			mark.Disposition != model.IssueCloseVerified || mark.RequestID == nil || *mark.RequestID != request {
			t.Fatalf("verified close for request %s recorded %d events, mark %+v", request, got, mark)
		}
		if compares.Load() == 0 {
			t.Fatal("the protected pull's final head was never compared with the exact imported commit")
		}
		if count := apitest.CountRows(t, rig.Database, `select count(*) from workflow_merge_inclusions
			where accepted_attempt = $1 and reported_sha = $2 and head_sha = $3 and merge_sha = $4 and included`,
			reason802Delivered, reportedCommit, reason802PullHead, reason802Squash); count != 1 {
			t.Fatalf("found %d durable inclusions for the original delivery, want exactly one", count)
		}
		if count := apitest.CountRows(t, rig.Database, `select count(*) from pull_request_heads
			where lower(repo) = lower($1) and number = $2 and issue_key = $3
				and state = 'merged' and base_ref = 'main' and merge_commit_sha = $4`,
			reason802Repository, reason802Pull, rig.Issue.Key, reason802Squash); count != 1 {
			t.Fatalf("found %d protected delivery rows for the positive control, want one", count)
		}
	})
	t.Run("finalized-pull-excludes-reported-commit", func(t *testing.T) {
		rig, compares := newFinalizedRig(t, "diverged")
		testserver.CloseCheckResult(t, rig.Handler, rig.Issue.Key, check, "pass", reason802Squash)
		testserver.WantCloseRefused(t, rig.Close(t), apicode.CloseDeliveryMissing, rig.task, reportedCommit,
			"not part of the history of finalized pull request head "+reason802PullHead, "The protected merge is "+reason802Squash)
		if compares.Load() == 0 {
			t.Fatal("the protected pull's final head was never compared with the exact imported commit")
		}
		if count := apitest.CountRows(t, rig.Database, `select count(*) from workflow_merge_inclusions
			where accepted_attempt = $1 and included`, reason802Delivered); count != 0 {
			t.Fatalf("found %d positive inclusions for the excluded report", count)
		}
		if got := rig.EventCount(t, rig.Issue.Key, "issue.closed"); got != 0 {
			t.Fatalf("a finalized pull that excluded the report wrote %d close events", got)
		}
	})
	newDefaultBranchRig := func(t *testing.T, protected bool) reason802Rig {
		t.Helper()
		workflow := testserver.NewTaskWorkflowRig(t)
		workflow.ServeTaskPullIdentity(reason802Repository, reason802Pull)
		testserver.SetDefaultRepository(t, workflow.Handler, core.LegionProjectOfForTest(workflow.Issue.Key), reason802Repository)
		repoPath := "/repos/" + reason802Repository
		workflow.Github.Answer(http.MethodGet, repoPath+"/git/ref/heads/main", func(w http.ResponseWriter, _ *http.Request) {
			core.WriteJSON(w, http.StatusOK, map[string]any{"ref": "refs/heads/main", "object": map[string]string{"sha": reason802Squash}})
		})
		workflow.Github.Answer(http.MethodGet, repoPath+"/compare/main..."+reason802Squash, func(w http.ResponseWriter, _ *http.Request) {
			core.WriteJSON(w, http.StatusOK, map[string]string{"status": "identical"})
		})
		workflow.Github.Answer(http.MethodGet, repoPath+"/compare/"+reason802PullHead+"..."+reportedCommit, func(w http.ResponseWriter, _ *http.Request) {
			core.WriteJSON(w, http.StatusOK, map[string]string{"status": "behind"})
		})
		importWorkflow := importReason802RigWithoutMerge
		if protected {
			importWorkflow = importReason802Rig
		}
		rig := importWorkflow(t, workflow, dir, "newest-delivered", false, func(loaded *reason802Import) {
			anchorReason802Delivery(t, loaded)
		})
		rig.endPlanner(t)
		repositoryID, pullID := apitest.TestPullIDs(reason802Repository, reason802Pull)
		if count := apitest.CountRows(t, rig.Database, `select count(*) from workflow_task_slots s
			join workflow_run_launches l on l.issue_key = s.issue_key and l.run_id = s.result_attempt
			where s.issue_key = $1 and s.task_id = $2 and s.attempt is null and s.result_attempt = $3
				and l.launch = 1 and (l.placement->>'repository_id')::bigint = $4 and (l.placement->>'pull_id')::bigint = $5`,
			rig.Issue.Key, rig.task, reason802Delivered, repositoryID, pullID); count != 1 {
			t.Fatalf("found %d released slots selecting the earlier delivery with its exact fixture pull IDs, want one", count)
		}
		verification := apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+rig.Issue.Key, "verification.md", apitest.CiCheckBlock(check, `when="default_branch"`))
		apitest.ApproveVersion(t, rig.Handler, verification.Artifact.ID, "alice", 1)
		testserver.CloseCheckResult(t, rig.Handler, rig.Issue.Key, check, "pass", reason802Squash)
		if stands := apitest.CheckOf(t, apitest.ReadResults(t, rig.Handler, rig.Issue.Key), check).PassStands; stands.Answer != model.PassStandsYes || stands.Commit != reason802Squash {
			t.Fatalf("check pass stands = %+v, want a standing pass at %s", stands, reason802Squash)
		}
		return rig
	}
	t.Run("default-branch-pass-with-protected-delivery", func(t *testing.T) {
		rig := newDefaultBranchRig(t, true)
		testserver.WantClosed(t, rig.Close(t), core.CloseOutcomeClosedForTest)
		if count := apitest.CountRows(t, rig.Database, `select count(*) from workflow_merge_inclusions
			where accepted_attempt = $1 and reported_sha = $2 and head_sha = $3 and merge_sha = $4 and included`,
			reason802Delivered, reportedCommit, reason802PullHead, reason802Squash); count != 1 {
			t.Fatalf("found %d positive inclusions with protected delivery, want one", count)
		}
		if got := rig.EventCount(t, rig.Issue.Key, "issue.closed"); got != 1 {
			t.Fatalf("protected delivery wrote %d close events, want one", got)
		}
	})
	t.Run("missing-protected-delivery", func(t *testing.T) {
		rig := newDefaultBranchRig(t, false)
		if count := apitest.CountRows(t, rig.Database, `select count(*) from pull_request_heads
			where lower(repo) = lower($1) and number = $2`, reason802Repository, reason802Pull); count != 0 {
			t.Fatalf("found %d pull rows for the missing delivery, want zero", count)
		}
		testserver.WantCloseRefused(t, rig.Close(t), apicode.CloseDeliveryMissing, rig.task, "no delivered pull request merge")
		if count := apitest.CountRows(t, rig.Database, `select count(*) from workflow_merge_inclusions
			where accepted_attempt = $1 and included`, reason802Delivered); count != 0 {
			t.Fatalf("found %d positive inclusions with no protected delivery, want zero", count)
		}
		if got := rig.EventCount(t, rig.Issue.Key, "issue.closed"); got != 0 {
			t.Fatalf("missing protected delivery wrote %d close events", got)
		}
	})
	t.Run("missing-original-launch-identity", func(t *testing.T) {
		rig := newReason802Rig(t, dir, "newest-delivered", false)
		rig.endPlanner(t)
		testserver.WantCloseRefused(t, rig.Close(t), apicode.CloseDeliveryMissing, rig.task, "its launch recorded no GitHub ids")
	})
	t.Run("ambiguous-newest-delivery", func(t *testing.T) {
		rig := newReason802Rig(t, dir, "ambiguous-newest-generation", false)
		if count := apitest.CountRows(t, rig.Database, `select count(*) from workflow_task_slots
			where issue_key = $1 and task_id = $2 and result_attempt is null`, rig.Issue.Key, rig.task); count != 1 {
			t.Fatalf("ambiguous generation left %d slots with no result, want one", count)
		}
		testserver.WantCloseRefused(t, rig.Close(t), apicode.CloseDeliveryMissing, rig.task)
		rig.endPlanner(t)
		testserver.WantCloseRefused(t, rig.Close(t), apicode.CloseDeliveryMissing, rig.task)
		if got := rig.EventCount(t, rig.Issue.Key, "issue.closed"); got != 0 {
			t.Fatalf("an ambiguous newest result wrote %d close events", got)
		}
	})
	t.Run("changed-head-history", func(t *testing.T) {
		const handoff = "896a18d6-b10d-4456-aec6-076d964832f8"
		const receipt = "d8bb6753-0c02-51b8-8624-a626db80a817"
		workflow := testserver.NewTaskWorkflowRig(t)
		variant := "newest-delivered"
		if generated {
			variant = "superseded-newest-head"
		}
		loaded := reason802Payload(t, dir, variant, workflow.Issue.Key, false)
		if loaded.handoff != handoff || loaded.session != reason802Session || loaded.commit != reportedCommit {
			t.Fatalf("history has handoff %s, session %s, commit %s, want %s, %s, %s",
				loaded.handoff, loaded.session, loaded.commit, handoff, reason802Session, reportedCommit)
		}
		for _, entry := range loaded.body["attempts"].([]any) {
			attempt := entry.(map[string]any)
			if !generated && attempt["id"] == reason802Delivered {
				delete(attempt, "result")
			}
			if attempt["result"] == true {
				t.Fatalf("history payload selected attempt %v", attempt["id"])
			}
		}
		keepReason802Handoffs(t, workflow, loaded)
		setAuthority := func(t *testing.T, session string) {
			t.Helper()
			apitest.SeedExec(t, workflow.Database, "set the retained handoff's session authority",
				`update handoffs set step_session = $3 where id = $1 and issue_key = $2`, handoff, workflow.Issue.Key, session)
			var recorded string
			if err := workflow.Database.Pool.QueryRow(t.Context(), `select step_session from handoffs
				where id = $1 and issue_key = $2`, handoff, workflow.Issue.Key).Scan(&recorded); err != nil || recorded != session {
				t.Fatalf("stored handoff session = %q, error = %v, want %q", recorded, err, session)
			}
		}
		send := func(t *testing.T) *httptest.ResponseRecorder {
			t.Helper()
			return workflow.Call(t, http.MethodPut, "/workflow/import", workflow.Daemon, loaded.body)
		}
		t.Run("mismatched-handoff-session", func(t *testing.T) {
			setAuthority(t, "session-9633-unrelated")
			before := workflow.Snapshot(t)
			refused := apitest.WantStatus(t, "refuse the same issue handoff from a different session", send(t), http.StatusConflict)
			apitest.WantCode(t, refused, apicode.RunReportConflict.Name())
			after := workflow.Snapshot(t)
			if after.Revision != before.Revision || len(after.Plan.Tasks) != len(before.Plan.Tasks) || len(after.Attempts) != len(before.Attempts) {
				t.Fatalf("refusal changed the workflow from %+v to %+v", before, after)
			}
			var imports, attempts, launches, reports int64
			if err := workflow.Database.Pool.QueryRow(t.Context(), `select
				(select count(*) from workflow_task_imports where issue_key = $1),
				(select count(*) from workflow_task_attempts where issue_key = $1),
				(select count(*) from workflow_run_launches where issue_key = $1),
				(select count(*) from workflow_run_reports where issue_key = $1)`, workflow.Issue.Key).
				Scan(&imports, &attempts, &launches, &reports); err != nil || imports != 0 || attempts != 0 || launches != 0 || reports != 0 {
				t.Fatalf("refused import left imports=%d attempts=%d launches=%d reports=%d: %v", imports, attempts, launches, reports, err)
			}
		})
		t.Run("matching-handoff-session", func(t *testing.T) {
			setAuthority(t, reason802Session)
			apitest.CheckImportReceipt(t, send(t), loaded.body["import_id"].(string), loaded.body["plan"].(map[string]any)["id"].(string), 1)
			if count := apitest.CountRows(t, workflow.Database, `select count(*) from workflow_run_reports r
				join workflow_run_launches l using (issue_key, run_id, launch)
				join handoffs h on h.id = r.handoff_id and h.issue_key = r.issue_key and h.step_session = l.session
				where r.issue_key = $1 and r.run_id = $2 and r.id = $3 and r.handoff_id = $4
					and r.commit_id = $5 and r.verdict = 'pass' and r.launch = 1 and l.session = $6
					and l.binding_id = $7 and l.retired and l.placement->>'repository_id' is null and l.placement->>'pull_id' is null`,
				workflow.Issue.Key, reason802Delivered, receipt, handoff, reportedCommit, reason802Session, reason802Binding); count != 1 {
				t.Fatalf("found %d copies of the exact retired history report and authorized handoff, want one", count)
			}
			rig := reason802Rig{TaskWorkflowRig: workflow, loaded: loaded, task: "default"}
			rig.endPlanner(t)
			if count := apitest.CountRows(t, rig.Database, `select count(*) from workflow_task_slots
				where issue_key = $1 and task_id = $2 and attempt is null and result_attempt is null`, rig.Issue.Key, rig.task); count != 1 {
				t.Fatalf("found %d released slots without a result, want one", count)
			}
			testserver.WantCloseRefused(t, rig.Close(t), apicode.CloseDeliveryMissing, rig.task)
			if got := rig.EventCount(t, rig.Issue.Key, "issue.closed"); got != 0 {
				t.Fatalf("changed-head history wrote %d close events", got)
			}
		})
	})
}

func TestCountedFailedImportKeepsOnlyHistory(t *testing.T) {
	t.Parallel()
	producer := os.Getenv("LEGION_TEST_FAILED_HISTORY_PRODUCER")
	if producer == "" {
		t.Skip("set LEGION_TEST_FAILED_HISTORY_PRODUCER to the compiled daemon test binary")
	}
	dir, err := os.MkdirTemp(os.Getenv("LEGION_TEST_FAILED_HISTORY_ARTIFACTS"), "failed-history-wire-")
	if err != nil {
		t.Fatal(err)
	}
	workflow := testserver.NewTaskWorkflowRig(t)
	rig := reason802Rig{TaskWorkflowRig: workflow, task: "default"}
	writeHandoff := func(session string) model.HandoffSummary {
		t.Helper()
		actor := workflow.Daemon
		path := "/api/v1/issues/" + workflow.Issue.Key + "/handoffs/implement"
		written := workflow.Serve(actor.Broker.Presenting(t, http.MethodPost, path, actor.Token,
			map[string]any{"step_session": session, "body": `{"summary":"Implementation report"}`}))
		handoff := apitest.DecodeBody[model.HandoffSummary](t, apitest.WantStatus(t, "write the historical handoff", written, http.StatusCreated))
		if handoff.ID == "" || handoff.StepSession == nil || *handoff.StepSession != session || handoff.IssueKey != workflow.Issue.Key {
			t.Fatalf("Dispatch wrote a handoff with different authority: %+v", handoff)
		}
		return handoff
	}
	failed := writeHandoff("failed-implementation")
	older := writeHandoff("passed-implementation")
	identities, err := json.Marshal(map[string]string{
		"Issue": workflow.Issue.Key, "Session": *failed.StepSession, "Handoff": failed.ID,
		"OlderSession": *older.StepSession, "OlderHandoff": older.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "handoffs.json"), identities, 0o600); err != nil {
		t.Fatal(err)
	}
	command := exec.CommandContext(t.Context(), producer, "-test.v", "-test.run", "^TestImportKeepsCountedFailedEarlierWorkAsHistory$", "-test.count=1")
	command.Env = append(os.Environ(), "LEGION_TEST_FAILED_HISTORY_DIR="+dir)
	output, runErr := command.CombinedOutput()
	if err := os.WriteFile(filepath.Join(dir, "producer.log"), output, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Logf("authenticated handoffs and original producer output in %s", dir)
	if runErr != nil {
		t.Fatalf("the producer did not retain the failed report: %v\n%s", runErr, output)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "failed-with-matching-passed-head-forward.json"))
	if err != nil {
		t.Fatal(err)
	}
	var input workflowstore.TaskWorkflowImport
	if err := json.Unmarshal(raw, &input); err != nil {
		t.Fatal(err)
	}
	if len(input.Attempts) != 2 {
		t.Fatalf("converter bytes hold %d attempts, want earlier pass and failed history", len(input.Attempts))
	}
	i := slices.IndexFunc(input.Attempts, func(a workflowstore.TaskImportAttempt) bool {
		return a.Report != nil && a.Report.HandoffID == failed.ID
	})
	if i < 0 || input.Attempts[i].Report.Verdict != "fail" || len(input.Attempts[i].Launches) != 1 {
		t.Fatal("converter bytes lack the original failed report with its launch")
	}
	attempt := input.Attempts[i]
	receipt, launch := attempt.Report, attempt.Launches[0]
	send := func(t *testing.T) *httptest.ResponseRecorder {
		t.Helper()
		request := workflow.RequestFor(t, http.MethodPut, "/workflow/import", workflow.Daemon, nil)
		request.Body, request.ContentLength = io.NopCloser(bytes.NewReader(raw)), int64(len(raw))
		return workflow.Serve(request)
	}
	t.Run("mismatched-handoff-session", func(t *testing.T) {
		apitest.SeedExec(t, workflow.Database, "set the failed handoff to a different session",
			`update handoffs set step_session = $3 where id = $1 and issue_key = $2`, failed.ID, workflow.Issue.Key, *older.StepSession)
		refused := apitest.WantStatus(t, "refuse the failed report from another session", send(t), http.StatusConflict)
		apitest.WantCode(t, refused, apicode.RunReportConflict.Name())
		if count := apitest.CountRows(t, rig.Database, `select
			(select count(*) from workflow_task_imports where issue_key = $1) +
			(select count(*) from workflow_task_attempts where issue_key = $1) +
			(select count(*) from workflow_task_slots where issue_key = $1) +
			(select count(*) from workflow_run_launches where issue_key = $1) +
			(select count(*) from workflow_run_reports where issue_key = $1)`, rig.Issue.Key); count != 0 {
			t.Fatalf("refused import left %d workflow rows", count)
		}
		apitest.WantStatus(t, "refuse verified close after the import was refused", rig.Close(t), http.StatusConflict)
		if got := rig.EventCount(t, rig.Issue.Key, "issue.closed"); got != 0 {
			t.Fatalf("refused history wrote %d close events", got)
		}
	})
	t.Run("matching-handoff-session-without-delivery", func(t *testing.T) {
		apitest.SeedExec(t, workflow.Database, "restore the failed handoff's original session",
			`update handoffs set step_session = $3 where id = $1 and issue_key = $2`, failed.ID, workflow.Issue.Key, *failed.StepSession)
		apitest.CheckImportReceipt(t, send(t), input.ID, input.Plan.ID, 1)
		if count := apitest.CountRows(t, rig.Database, `select count(*) from workflow_run_reports r
			join workflow_run_launches l using (issue_key, run_id, launch)
			join handoffs h on h.id = r.handoff_id and h.issue_key = r.issue_key and h.step_session = l.session
			where r.issue_key = $1 and h.id = $2 and r.commit_id = $3 and r.verdict = 'fail'
				and r.task_decision = 'fail' and r.launch = $4 and l.session = $5 and l.retired
				and r.run_id = $6 and r.id = $7 and l.binding_id = $8
				and l.placement->>'repository_id' is null and l.placement->>'pull_id' is null`,
			rig.Issue.Key, failed.ID, receipt.Commit, launch.Number, *failed.StepSession, attempt.ID, receipt.ID, launch.BindingID); count != 1 {
			t.Fatalf("found %d authorized copies of the original failed history, want one", count)
		}
		if count := apitest.CountRows(t, rig.Database, `select count(*) from workflow_task_slots
			where issue_key = $1 and task_id = $2 and attempt is null and result_attempt is null`, rig.Issue.Key, rig.task); count != 1 {
			t.Fatalf("found %d slots without a current attempt or result, want one", count)
		}
		if count := apitest.CountRows(t, rig.Database, `select
			(select count(*) from pull_request_heads where issue_key = $1) +
			(select count(*) from workflow_merge_inclusions where included and accepted_attempt in
				(select id from workflow_task_attempts where issue_key = $1))`, rig.Issue.Key); count != 0 {
			t.Fatalf("failed history acquired %d pull or inclusion rows", count)
		}
		testserver.WantCloseRefused(t, rig.Close(t), apicode.CloseDeliveryMissing, rig.task)
		if got := rig.EventCount(t, rig.Issue.Key, "issue.closed"); got != 0 {
			t.Fatalf("failed history wrote %d close events", got)
		}
	})
}

func TestMountedConverterPreservesEarlierHistory(t *testing.T) {
	t.Parallel()
	path := os.Getenv("LEGION_TEST_RENAME_BRIDGE_WITNESS")
	if path == "" {
		t.Skip("set LEGION_TEST_RENAME_BRIDGE_WITNESS to the synthetic daemon test capture")
	}
	t.Run("earlier-pass-follows-task-rename", func(t *testing.T) {
		const (
			older   = "1440cf74-0000-4000-8000-000000000001"
			handoff = "fe18dffd-0000-4000-8000-000000000001"
			session = "session-9633-generation-2-first"
			head    = "3e1556cb01234567890123456789012345678901"
			task    = "renamed"
			block   = "b-implementation"
		)
		phase := func(name string) { t.Log("RENAME_BRIDGE_PHASE=" + name) }
		phase("read-producer-capture")
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal("RENAME_BRIDGE_ASSERT=read-synthetic-capture")
		}
		var input workflowstore.TaskWorkflowImport
		if err := json.Unmarshal(raw, &input); err != nil {
			t.Fatal("RENAME_BRIDGE_ASSERT=decode-synthetic-capture")
		}
		phase("boot-mounted-dispatch")
		rig := testserver.NewTaskWorkflowRig(t)
		phase("retarget-original-issue")
		input.ID, input.Plan.ID, input.TeamRun = uuid.NewString(), uuid.NewString(), uuid.NewString()
		loaded := reason802Import{}
		var historical *workflowstore.TaskImportAttempt
		for i := range input.Attempts {
			a := &input.Attempts[i]
			a.TeamRun = input.TeamRun
			for _, launch := range a.Launches {
				if launch.Placement == nil || launch.Placement.Workspace != "issue" || launch.Placement.PlaceKey != "legion/"+reason802Issue {
					t.Fatal("RENAME_BRIDGE_ASSERT=original-launch-placement")
				}
				launch.Placement.PlaceKey = "legion/" + rig.Issue.Key
			}
			if receipt := a.Report; receipt != nil {
				if receipt.Issue != reason802Issue || receipt.HandoffID == "" || receipt.Session == "" {
					t.Fatal("RENAME_BRIDGE_ASSERT=original-report-authority")
				}
				receipt.Issue = rig.Issue.Key
				loaded.handoffs = append(loaded.handoffs, reason802Handoff{id: receipt.HandoffID, session: receipt.Session})
			}
			if a.ID == older {
				historical = a
			}
		}
		if historical == nil || historical.Task != task || historical.LegacyTask != "default" ||
			historical.Current || !historical.Result || historical.Decision != "pass" {
			t.Fatal("RENAME_BRIDGE_ASSERT=original-attempt-keeps-identity-and-standing")
		}
		phase("compare-original-report")
		original := historical.Report
		if original == nil || original.Run != older || original.HandoffID != handoff || original.Session != session ||
			original.Commit != head || original.Verdict != "pass" || original.Status != "applied" ||
			original.PullRequest == nil || original.PullRequest.Repository != reason802Repository || original.PullRequest.Number != 21878 {
			t.Fatal("RENAME_BRIDGE_ASSERT=original-report-facts")
		}
		phase("seed-original-handoff")
		seedReason802(t, rig, loaded)
		phase("import-transport")
		response := rig.Call(t, http.MethodPut, "/workflow/import", rig.Daemon, input)
		if response.Code != http.StatusOK {
			t.Fatalf("RENAME_BRIDGE_ASSERT=import-http-status status=%d", response.Code)
		}
		phase("import-receipt")
		var receipt struct {
			ID         string `json:"import_id"`
			Plan       string `json:"plan_id"`
			Recipients struct {
				Events []int64 `json:"event_ids"`
			} `json:"write_recipients"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &receipt); err != nil ||
			receipt.ID != input.ID || receipt.Plan != input.Plan.ID || len(receipt.Recipients.Events) != 1 {
			t.Fatal("RENAME_BRIDGE_ASSERT=exact-import-receipt-with-one-event")
		}
		phase("read-selected-block")
		snapshot := rig.Snapshot(t)
		if len(snapshot.Plan.Tasks) != 1 || snapshot.Plan.Tasks[0].ID != task || snapshot.Plan.Tasks[0].BlockID != block {
			t.Fatal("RENAME_BRIDGE_ASSERT=selected-original-block-under-renamed-task")
		}
		phase("read-result-slot")
		if count := apitest.CountRows(t, rig.Database, `select count(*) from workflow_task_slots
			where issue_key = $1 and task_id = $2 and result_attempt = $3::uuid
				and attempt is distinct from $3::uuid`, rig.Issue.Key, task, older); count != 1 {
			t.Fatal("RENAME_BRIDGE_ASSERT=renamed-slot-selects-original-result")
		}
		phase("read-retained-report")
		wantFacts := original.Facts
		wantFacts.Body = "{}"
		saved, err := workflowstore.ReadRunReport(t.Context(), rig.Database.Pool, rig.Issue.Key, older, original.ID)
		if err != nil || saved.ID != original.ID || saved.Issue != rig.Issue.Key || saved.Run != older ||
			saved.Launch != original.Launch || saved.Session != session || saved.HandoffID != handoff ||
			saved.Status != original.Status || saved.Reason != original.Reason || !saved.Facts.SameAs(wantFacts) {
			t.Fatal("RENAME_BRIDGE_ASSERT=stored-original-older-report")
		}
	})
}
