//go:build testhooks

package routes_test

import (
	"maps"
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/apptest/callerfixture"
	"github.com/sjawhar/envoy/internal/dispatch/sidebyside/generate"
)

var (
	guardedEdits = []string{"POST /artifacts/{id}/edits", "POST /issues/{key}/artifacts/{slug}/edits", "POST /projects/{key}/artifacts/{slug}/edits"}
	guardedAsks  = []string{"POST /asks/{id}/answer", "PUT /asks/{id}/state"}
)

var sideBySideGuards = map[string][]sideBySideGuard{
	"precondition.document": {
		{at: guardedEdits, ready: guardedDocument, read: documentTokenRead, later: editedSince},
		{at: []string{"POST /issues/{key}/artifacts", "POST /projects/{key}/artifacts", "POST /agents/{session_id}/artifacts"},
			ready: guardedUpload, read: uploadTokenRead, later: uploadedSince},
	},
	"precondition.blocks": {{at: guardedEdits, ready: guardedPassage, read: blockTokensRead, later: editedSince}},
	"delete_count": {
		{at: guardedEdits, ready: deletedOnce(guardedDocument), read: deleteCountRead, later: deletedSince},
		{at: []string{"POST /issues/{key}/artifacts", "POST /projects/{key}/artifacts"}, ready: deletedOnce(guardedUpload), read: uploadDeleteCountRead, later: deletedSince},
		{at: []string{"POST /artifacts/{id}/rebuild", "POST /artifacts/{id}/rebuilds"}, ready: deletedOnce(guardedRebuild), read: deleteCountRead, later: deletedSince},
		{at: []string{"PATCH /asks/{id}"}, ready: deletedOnce(guardedBlockAsk), read: deleteCountRead, later: deletedSince},
	},
	"expected_sequence": {{
		at:    []string{"PATCH /issues/{key}", "POST /issues/{key}/status-change", "POST /issues/{key}/status-writes"},
		ready: guardedIssue,
		read: func(t *testing.T, g *guarding) map[string]any {
			t.Helper()
			return map[string]any{"expected_sequence": readsIssue(t, g).LastSeq}
		},
		later: retitledSince,
	}},
	"expected_edited_at": {{
		at: guardedAsks,
		ready: func(t *testing.T, g *guarding) {
			t.Helper()
			guardedAsk(t, g)
			rewordGuardedAsk(t, g, "Which way does alice go now?")
		},
		read: func(t *testing.T, g *guarding) map[string]any {
			t.Helper()
			edited := readsAsk(t, g).EditedAt
			if edited == nil {
				t.Fatalf("the ask %s was reworded and names no time of it", g.record)
			}
			return map[string]any{"expected_edited_at": *edited}
		},
		later: func(t *testing.T, g *guarding) {
			t.Helper()
			rewordGuardedAsk(t, g, "Which way does alice go after all?")
		},
	}},
	"expected_answer_at": {{
		at: guardedAsks,
		ready: func(t *testing.T, g *guarding) {
			t.Helper()
			guardedAsk(t, g)
			g.alice(t, http.MethodPost, "/api/v1/asks/"+g.record+"/answer", map[string]any{"text": "This way.", "expected_edited_at": nil})
		},
		read: answerTimeRead,
		later: func(t *testing.T, g *guarding) {
			t.Helper()
			changed := map[string]any{"text": "Another way.", "expected_edited_at": nil}
			maps.Copy(changed, answerTimeRead(t, g))
			g.alice(t, http.MethodPost, "/api/v1/asks/"+g.record+"/answer", changed)
		},
	}},
	"base_revision": {{
		at: []string{"PATCH /comments/{id}"}, ready: guardedComment, later: commentedSince,
		read: func(t *testing.T, g *guarding) map[string]any {
			t.Helper()
			held := apitest.DecodeBody[struct {
				Revision *int `json:"revision"`
				Blocks   []struct {
					ID string `json:"id"`
				} `json:"blocks"`
			}](t, g.alice(t, http.MethodGet, "/api/v1/comments/"+g.record+"/blocks", nil))
			if held.Revision == nil || len(held.Blocks) == 0 {
				t.Fatalf("the comment %s names no revision or no block: %+v", g.record, held)
			}
			return map[string]any{"base_revision": *held.Revision, "blocks": []map[string]any{{"id": held.Blocks[0].ID, "from": 0}}}
		},
	}},
	generate.GuardIfMatch: {{
		at: []string{"PUT /comments/{id}/body"}, ready: guardedComment, later: commentedSince,
		read: func(t *testing.T, g *guarding) map[string]any {
			t.Helper()
			_, tag := testserver.CommentBodyRead(t, g.w.Handler, g.record)
			return map[string]any{generate.GuardIfMatch: tag}
		},
	}},
	"expected": {{
		at: []string{"PATCH /priorities/{id}"},
		ready: func(t *testing.T, g *guarding) {
			t.Helper()
			g.record, g.body = g.mount.PathValues(g.built.Send.Target)["id"], map[string]any{"title": "Renamed over the title that was read"}
		},
		read: func(t *testing.T, g *guarding) map[string]any {
			t.Helper()
			listed := apitest.DecodeBody[struct {
				Items []struct{ ID, Title string } `json:"items"`
			}](t, g.alice(t, http.MethodGet, "/api/v2/priorities?limit=200", nil)).Items
			for _, priority := range listed {
				if priority.ID == g.record {
					return map[string]any{"expected": map[string]any{"title": priority.Title}}
				}
			}
			t.Fatalf("no priority of %d is %s", len(listed), g.record)
			return nil
		},
		later: func(t *testing.T, g *guarding) {
			t.Helper()
			g.alice(t, http.MethodPatch, "/api/v1/priorities/"+g.record, map[string]any{"title": "Renamed since it was read"})
		},
	}},
	"revision": {
		{
			at: []string{"PUT /projects/{key}/controller"}, caller: "daemon",
			ready: func(t *testing.T, g *guarding) {
				t.Helper()
				g.record, g.body = g.mount.PathValues(g.built.Send.Target)["key"], map[string]any{"session": g.w.Session, "status_session": g.w.Session}
				publishController(t, g, 1)
			},
			read: func(t *testing.T, g *guarding) map[string]any {
				t.Helper()
				return revisionOf(t, g.alice(t, http.MethodGet, "/api/v2/projects/"+g.record+"/controller", nil))
			},
			later: func(t *testing.T, g *guarding) { t.Helper(); publishController(t, g, 2) },
		},
		{
			at: []string{"PUT /projects/{key}/privacy-state/acks/{store}"},
			ready: func(t *testing.T, g *guarding) {
				t.Helper()
				g.record = g.mount.PathValues(g.built.Send.Target)["key"]
			},
			read: func(t *testing.T, g *guarding) map[string]any {
				t.Helper()
				return revisionOf(t, g.caller(t, callerfixture.CallerSend{Method: http.MethodGet, Target: "/api/v2/projects/" + g.record + "/privacy-state"}))
			},
			later: func(t *testing.T, g *guarding) {
				t.Helper()
				testserver.SeedPrivacyPreparation(t, testserver.AccessFixture{Database: g.w.Database}, g.record, "preparing", 2)
			},
		},
		{
			at: []string{"PUT /issues/{key}/runs/{run}/launches/{number}"}, caller: "daemon", ready: guardedTasks(launchedOnAPull),
			read: func(t *testing.T, g *guarding) map[string]any {
				t.Helper()
				return map[string]any{"revision": boundPull(t, g).Head}
			},
			later: func(t *testing.T, g *guarding) {
				t.Helper()
				pull := boundPull(t, g)
				readPullHead(t, g, pull.Repository, pull.Number, apitest.LifecycleNextHead)
			},
		},
	},
	"advances_revision": {{
		at: []string{"PATCH /issues/{key}"},
		ready: func(t *testing.T, g *guarding) {
			t.Helper()
			guardedIssue(t, g)
			g.body = map[string]any{"advances": []string{g.w.Tour.Priority(t)}}
		},
		read: func(t *testing.T, g *guarding) map[string]any {
			t.Helper()
			return map[string]any{"advances_revision": readsIssue(t, g).AdvancesRevision}
		},
		later: func(t *testing.T, g *guarding) {
			t.Helper()
			g.alice(t, http.MethodPatch, "/api/v1/issues/"+g.record, map[string]any{"advances": []string{g.w.Tour.Priority(t)}})
		},
	}},
	"version": {
		{
			at: []string{"POST /artifacts/{id}/plan-reviews", "POST /artifacts/{id}/reviews"},
			ready: func(t *testing.T, g *guarding) {
				t.Helper()
				g.record = g.mount.PathValues(g.built.Send.Target)["id"]
			},
			read: latestVersionRead("version"), later: lengthenedSince,
		},
		{
			at: []string{"PUT /going-runs/{id}/plan-review"},
			ready: func(t *testing.T, g *guarding) {
				t.Helper()
				g.record = g.mount.PathValues(g.built.Send.Target)["id"]
			},
			read: func(t *testing.T, g *guarding) map[string]any {
				t.Helper()
				return map[string]any{"version": readsGoingPlan(t, g).Version}
			},
			later: func(t *testing.T, g *guarding) {
				t.Helper()
				retitle(t, g, readsGoingPlan(t, g).Rows[0].Arguments.Issue)
				g.caller(t, g.built.Send)
			},
		},
		{
			at: []string{"PUT /issues/{key}/plans/{id}"}, caller: "daemon",
			ready: guardedTasks(func(t *testing.T, g *guarding) callerfixture.CallerSend {
				t.Helper()
				document, plan := planDocument(t, g, 1), uuid.NewString()
				apitest.WantStatus(t, "select the plan that a guarded write selects again", g.tasks.Call(t, http.MethodPut, "/plans/"+plan, g.tasks.Daemon,
					apitest.WithFields(ownedPlan(document), map[string]any{"version": 1})), http.StatusOK)
				revisePlanDocument(t, g, document, 2)
				return g.selects(t, plan, ownedPlan(document))
			}),
			read: func(t *testing.T, g *guarding) map[string]any {
				t.Helper()
				return map[string]any{"version": newestVersionOf(t, g, g.member(t, "artifact_id"))}
			},
			later: func(t *testing.T, g *guarding) {
				t.Helper()
				document := g.member(t, "artifact_id")
				revisePlanDocument(t, g, document, 3)
				selectPlan(t, g, g.mount.PathValues(g.built.Send.Target)["id"], apitest.WithFields(ownedPlan(document), map[string]any{"version": 3}))
			},
		},
	},
	"passes_over_version": {{
		at: []string{"PUT /issues/{key}/plans/{id}"}, caller: "daemon",
		ready: guardedTasks(func(t *testing.T, g *guarding) callerfixture.CallerSend {
			t.Helper()
			plan := uuid.NewString()
			apitest.WantStatus(t, "select the owner's plan that a guarded write passes over", g.tasks.Call(t, http.MethodPut, "/plans/"+plan, g.tasks.Daemon,
				apitest.WithFields(ownedPlan(planDocument(t, g, 1)), map[string]any{"version": 1})), http.StatusOK)
			return g.selects(t, plan, map[string]any{"source": "default", "generation": 1, "plan_group": "default", "tasks": []map[string]any{apitest.JoinedTask()}})
		}),
		read: planVersionRead("passes_over_version"),
		later: func(t *testing.T, g *guarding) {
			t.Helper()
			document := readsPlan(t, g).Document
			revisePlanDocument(t, g, document, 2)
			selectPlan(t, g, g.mount.PathValues(g.built.Send.Target)["id"], apitest.WithFields(ownedPlan(document), map[string]any{"version": 2}))
		},
	}},
	"previous_version": {{
		at: []string{"PUT /issues/{key}/plans/{id}"}, caller: "daemon", ready: guardedTasks(importedPlan),
		read: planVersionRead("previous_version"),
		later: func(t *testing.T, g *guarding) {
			t.Helper()
			selectPlan(t, g, g.mount.PathValues(g.built.Send.Target)["id"],
				apitest.WithFields(editedPlan(g.member(t, "artifact_id")), map[string]any{"version": 2, "previous_version": 1}))
		},
	}},
	"generation": {
		{
			at: []string{"PUT /issues/{key}/plans/{id}"}, caller: "daemon",
			ready: guardedTasks(func(t *testing.T, g *guarding) callerfixture.CallerSend {
				t.Helper()
				g.tasks.SetPlan(t, buildTask(false))
				return g.selects(t, uuid.NewString(), map[string]any{"source": "default", "tasks": []map[string]any{buildTask(false)}})
			}),
			read: planGenerationRead,
			later: func(t *testing.T, g *guarding) {
				t.Helper()
				selectPlan(t, g, uuid.NewString(), apitest.WithFields(ownedPlan(planDocument(t, g, 1)),
					map[string]any{"generation": readsPlan(t, g).Generation + 1, "version": 1}))
			},
		},
		{
			at: []string{"PUT /issues/{key}/workflow/import/continuation"}, caller: "daemon", ready: guardedIssue, read: planGenerationRead,
			later: func(t *testing.T, g *guarding) {
				t.Helper()
				selectPlan(t, g, uuid.NewString(), map[string]any{"source": "default", "generation": readsPlan(t, g).Generation + 1,
					"tasks": []map[string]any{buildTask(false), {"id": "default", "role": "tester", "type": "testing", "merges": false}}})
			},
		},
		{
			at: []string{"POST /issues/{key}/workflow/prepared-pull-check"}, caller: "daemon",
			ready: func(t *testing.T, g *guarding) {
				t.Helper()
				guardedIssue(t, g)
				selectSteps(t, g, 1)
			},
			read:  planGenerationRead,
			later: func(t *testing.T, g *guarding) { t.Helper(); selectSteps(t, g, 2) },
		},
		{
			at: []string{"POST /deploys"},
			ready: func(t *testing.T, g *guarding) {
				t.Helper()
				g.record = g.member(t, "program")
				deploysAt(t, g, 1)
			},
			read: func(t *testing.T, g *guarding) map[string]any {
				t.Helper()
				return map[string]any{"generation": deployedAt(t, g) + 1}
			},
			later: func(t *testing.T, g *guarding) { t.Helper(); deploysAt(t, g, deployedAt(t, g)+2) },
		},
		{
			at: []string{"POST /session-moves/assign"}, caller: "service-account-listed", ready: guardedAssignment,
			read: func(*testing.T, *guarding) map[string]any {
				return map[string]any{"generation": "2026-12-21T14:25:00Z"}
			},
			later: func(t *testing.T, g *guarding) {
				t.Helper()
				sent := g.built.Send
				sent.Raw, sent.Body = nil, apitest.WithFields(g.body, map[string]any{"sandbox_uid": uuid.NewString(), "generation": "2026-12-21T14:26:00Z"})
				g.caller(t, sent)
			},
		},
	},
	"expected_revision": {{
		at: []string{"POST /issues/{key}/close"}, ready: guardedIssue, later: retitledSince,
		read: func(t *testing.T, g *guarding) map[string]any {
			t.Helper()
			held := revisionOf(t, g.alice(t, http.MethodGet, "/api/v2/issues/"+g.record+"/close", nil))
			return map[string]any{"expected_revision": held["revision"]}
		},
	}},
	"readiness_revision": {
		{
			at: []string{"PUT /issues/{key}/runs/{run}/launches/{number}"}, caller: "daemon",
			ready: guardedTasks(func(t *testing.T, g *guarding) callerfixture.CallerSend {
				t.Helper()
				g.tasks.SetPlan(t, buildTask(false))
				return g.launches(t, "build")
			}),
			read: launchReadinessRead, later: replannedSince,
		},
		{
			at: []string{"POST /issues/{key}/tasks/{task}/take"}, caller: "daemon",
			ready: guardedTasks(func(t *testing.T, g *guarding) callerfixture.CallerSend {
				t.Helper()
				g.tasks.SetPlan(t, buildTask(false))
				return callerfixture.CallerSend{Method: g.mount.Method, Target: callerfixture.CallerFilled(t, g.mount.Pattern, map[string]string{"key": g.record, "task": "build"}, nil),
					Body: map[string]any{"team_run": uuid.NewString(), "request_id": uuid.NewString()}}
			}),
			read: func(t *testing.T, g *guarding) map[string]any {
				t.Helper()
				return map[string]any{"readiness_revision": g.tasks.Revision(t, "build")}
			},
			later: replannedSince,
		},
	},
	"ask_revision": {{
		at: []string{"PUT /issues/{key}/workflow/waits/{id}"}, caller: "session-own", ready: guardedIssue,
		read: func(t *testing.T, g *guarding) map[string]any {
			t.Helper()
			ask := g.member(t, "ask_id")
			listed := apitest.DecodeBody[struct {
				Asks []struct {
					ID       string `json:"id"`
					Revision int    `json:"revision"`
				} `json:"asks"`
			}](t, g.alice(t, http.MethodGet, "/api/v2/issues/"+g.record+"/workflow", nil)).Asks
			for _, open := range listed {
				if open.ID == ask {
					return map[string]any{"ask_revision": open.Revision}
				}
			}
			t.Fatalf("no ask of %d on %s is %s", len(listed), g.record, ask)
			return nil
		},
		later: func(t *testing.T, g *guarding) {
			t.Helper()
			g.caller(t, callerfixture.CallerSend{Method: http.MethodPatch, Target: "/api/v2/asks/" + g.member(t, "ask_id"),
				Body: map[string]any{"question": "Which way does the wait go now?"}})
		},
	}},
	"spec_version": {{
		at: []string{"POST /issues/{key}/parent-approvals"}, caller: "session-own",
		ready: func(t *testing.T, g *guarding) {
			t.Helper()
			guardedIssue(t, g)
			g.record = readsIssue(t, g).PrimaryArtifactID
		},
		read: latestVersionRead("spec_version"), later: lengthenedSince,
	}},
	"verification_version": {{
		at: []string{"POST /issues/{key}/parent-approvals"}, caller: "session-own",
		ready: func(t *testing.T, g *guarding) {
			t.Helper()
			guardedIssue(t, g)
			g.record = testserver.CreateIssueDocument(t, g.w.Handler, g.record, "verification.md", "# Verification\n\nOne.\n").ID
			testserver.AwaitSettled(t, g.w.Database, g.record)
			g.body = map[string]any{}
		},
		read: latestVersionRead("verification_version"), later: lengthenedSince,
	}},
}

const (
	uploadedBlocks = "none is held: an upload whose precondition names blocks is refused, 400 INVALID_PRECONDITION, whichever tokens it names"
	stepGeneration = "no guard: the step's first write stores it, and a later write that names another is answered 200 and changes nothing by it"
	attestedHead   = "no guard: a commit the attester read, which the write stores and compares with nothing"
)

var sideBySideUnguarding = map[string]string{
	"PUT /me/documents/{id}/read version":      "no guard: how far the reader has read, which the write stores",
	"PATCH /me/marks/{kind}/{id} read_version": "no guard: how far the reader has read, which the write stores",
	"PATCH /me/marks/{kind}/{id} version":      "no guard: the reply that a dismissal reaches, which the write stores",
	"POST /definitions version":                "no guard: it picks the version whose words are defined",

	"POST /issues/{key}/artifacts precondition.blocks":        uploadedBlocks,
	"POST /projects/{key}/artifacts precondition.blocks":      uploadedBlocks,
	"POST /agents/{session_id}/artifacts precondition.blocks": uploadedBlocks,

	"POST /agents/{session_id}/artifacts delete_count": "none is held: a conversation holds files and images only, and no file is deleted and restored",

	"PUT /api/v1/issues/{key}/plans/{id} previous_version": "none is held: this version of the API refuses an edit of a plan's text, 400 PLAN_INPUT, whichever version the edit names",

	"PUT /issues/{key}/steps/{id} generation":            stepGeneration,
	"PUT /issues/{key}/steps/{id}/rating generation":     stepGeneration,
	"PUT /issues/{key}/steps/{id}/experiment generation": stepGeneration,
	"PUT /issues/{key}/steps/{id}/commit-set generation": stepGeneration,

	"PUT /issues/{key}/attestations/{generation}/{task}/{attester}/{place} read_head":                                        attestedHead,
	"PUT /issues/{key}/attestations/{generation}/{task}/{attester}/{place} source_head":                                      attestedHead,
	"PUT /issues/{key}/pull-request-attestations/{generation}/{task}/{attester}/{place}/{owner}/{repo}/{number} read_head":   attestedHead,
	"PUT /issues/{key}/pull-request-attestations/{generation}/{task}/{attester}/{place}/{owner}/{repo}/{number} source_head": attestedHead,
}
