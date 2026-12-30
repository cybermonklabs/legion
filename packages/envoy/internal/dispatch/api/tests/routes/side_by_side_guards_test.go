//go:build testhooks

package routes_test

import (
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/sidebyside"
)

type guarding struct {
	w      *callerWorld
	mount  callerMount
	as     capturedCaller
	built  callerBuilt
	record string
	tasks  testserver.TaskWorkflowRig
	// body takes the place of the valid request's body where it is set.
	body map[string]any
	// last is done once the guard has its value, before the write is sent.
	last func(t *testing.T)
}

// sideBySideGuard is how the recorder fills a guard in on the routes of at, each without its version:
// ready makes the record that the write names, read answers the members that guard the write out of what
// the recorder's server answers to a read of the record, and later writes the record as another caller
// would. caller sends the write in place of the caller of the valid request.
type sideBySideGuard struct {
	at     []string
	caller string
	ready  func(t *testing.T, g *guarding)
	read   func(t *testing.T, g *guarding) map[string]any
	later  func(t *testing.T, g *guarding)
}

var (
	guardedEdits = []string{"POST /artifacts/{id}/edits", "POST /issues/{key}/artifacts/{slug}/edits", "POST /projects/{key}/artifacts/{slug}/edits"}
	guardedAsks  = []string{"POST /asks/{id}/answer", "PUT /asks/{id}/state"}
)

// sideBySideGuards are the guards that the recorder has a read for, by the name sidebyside.GuardsOf gives.
var sideBySideGuards = map[string][]sideBySideGuard{
	"precondition.document": {
		{at: guardedEdits, ready: guardedDocument, read: documentTokenRead, later: editedSince},
		{at: []string{"POST /issues/{key}/artifacts", "POST /projects/{key}/artifacts", "POST /agents/{session_id}/artifacts"},
			ready: guardedUpload, read: uploadTokenRead, later: uploadedSince},
	},
	"precondition.blocks": {{at: guardedEdits, ready: guardedPassage, read: blockTokensRead, later: editedSince}},
	"delete_count": {
		{at: guardedEdits, ready: deletedOnce(guardedDocument), read: deleteCountRead, later: deletedSince},
		{at: []string{"POST /issues/{key}/artifacts", "POST /projects/{key}/artifacts"}, ready: deletedOnce(guardedUpload), read: deleteCountRead, later: deletedSince},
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
		// The server reads base_revision only beside the blocks an editor carried from that revision.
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
	sidebyside.GuardIfMatch: {{
		at: []string{"PUT /comments/{id}/body"}, ready: guardedComment, later: commentedSince,
		read: func(t *testing.T, g *guarding) map[string]any {
			t.Helper()
			_, tag := testserver.CommentBodyRead(t, g.w.handler, g.record)
			return map[string]any{sidebyside.GuardIfMatch: tag}
		},
	}},
	"expected": {{
		at: []string{"PATCH /priorities/{id}"},
		ready: func(t *testing.T, g *guarding) {
			t.Helper()
			g.record, g.body = g.mount.pathValues(g.built.send.target)["id"], map[string]any{"title": "Renamed over the title that was read"}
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
				g.record, g.body = g.mount.pathValues(g.built.send.target)["key"], map[string]any{"session": g.w.session, "status_session": g.w.session}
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
				g.record = g.mount.pathValues(g.built.send.target)["key"]
			},
			read: func(t *testing.T, g *guarding) map[string]any {
				t.Helper()
				return revisionOf(t, g.caller(t, callerSend{method: http.MethodGet, target: "/api/v2/projects/" + g.record + "/privacy-state"}))
			},
			later: func(t *testing.T, g *guarding) {
				t.Helper()
				testserver.SeedPrivacyPreparation(t, testserver.AccessFixture{Database: g.w.database}, g.record, "preparing", 2)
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
			g.body = map[string]any{"advances": []string{g.w.tour.Priority(t)}}
		},
		read: func(t *testing.T, g *guarding) map[string]any {
			t.Helper()
			return map[string]any{"advances_revision": readsIssue(t, g).AdvancesRevision}
		},
		later: func(t *testing.T, g *guarding) {
			t.Helper()
			g.alice(t, http.MethodPatch, "/api/v1/issues/"+g.record, map[string]any{"advances": []string{g.w.tour.Priority(t)}})
		},
	}},
	"version": {
		{
			at: []string{"POST /artifacts/{id}/plan-reviews", "POST /artifacts/{id}/reviews"},
			ready: func(t *testing.T, g *guarding) {
				t.Helper()
				g.record = g.mount.pathValues(g.built.send.target)["id"]
			},
			read: latestVersionRead("version"), later: lengthenedSince,
		},
		{
			at: []string{"PUT /going-runs/{id}/plan-review"},
			ready: func(t *testing.T, g *guarding) {
				t.Helper()
				g.record = g.mount.pathValues(g.built.send.target)["id"]
			},
			read: func(t *testing.T, g *guarding) map[string]any {
				t.Helper()
				return map[string]any{"version": readsGoingPlan(t, g).Version}
			},
			// A review looks its plan's issues up again before it is decided, and keeps the plan at a new version
			// where one changed.
			later: func(t *testing.T, g *guarding) {
				t.Helper()
				retitle(t, g, readsGoingPlan(t, g).Rows[0].Arguments.Issue)
				g.caller(t, g.built.send)
			},
		},
		{
			at: []string{"PUT /issues/{key}/plans/{id}"}, caller: "daemon",
			ready: guardedTasks(func(t *testing.T, g *guarding) callerSend {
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
				selectPlan(t, g, g.mount.pathValues(g.built.send.target)["id"], apitest.WithFields(ownedPlan(document), map[string]any{"version": 3}))
			},
		},
	},
	"previous_version": {{
		at: []string{"PUT /issues/{key}/plans/{id}"}, caller: "daemon", ready: guardedTasks(importedPlan),
		read: func(t *testing.T, g *guarding) map[string]any {
			t.Helper()
			selected := readsPlan(t, g).Version
			if selected == nil {
				t.Fatalf("the plan selected on %s names no version of its document", g.record)
			}
			return map[string]any{"previous_version": *selected}
		},
		later: func(t *testing.T, g *guarding) {
			t.Helper()
			selectPlan(t, g, g.mount.pathValues(g.built.send.target)["id"],
				apitest.WithFields(editedPlan(g.member(t, "artifact_id")), map[string]any{"version": 2, "previous_version": 1}))
		},
	}},
	"generation": {
		{
			at: []string{"PUT /issues/{key}/plans/{id}"}, caller: "daemon",
			ready: guardedTasks(func(t *testing.T, g *guarding) callerSend {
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
			// The caller reads the watch's record of the Sandbox, which no route of Dispatch answers.
			read: func(*testing.T, *guarding) map[string]any {
				return map[string]any{"generation": "2026-12-21T14:25:00Z"}
			},
			later: func(t *testing.T, g *guarding) {
				t.Helper()
				sent := g.built.send
				sent.raw, sent.body = nil, apitest.WithFields(g.body, map[string]any{"sandbox_uid": uuid.NewString(), "generation": "2026-12-21T14:26:00Z"})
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
			ready: guardedTasks(func(t *testing.T, g *guarding) callerSend {
				t.Helper()
				g.tasks.SetPlan(t, buildTask(false))
				return g.launches(t, "build")
			}),
			read: launchReadinessRead, later: replannedSince,
		},
		{
			at: []string{"POST /issues/{key}/tasks/{task}/take"}, caller: "daemon",
			ready: guardedTasks(func(t *testing.T, g *guarding) callerSend {
				t.Helper()
				g.tasks.SetPlan(t, buildTask(false))
				return callerSend{method: g.mount.method, target: callerFilled(t, g.mount.pattern, map[string]string{"key": g.record, "task": "build"}, nil),
					body: map[string]any{"team_run": uuid.NewString(), "request_id": uuid.NewString()}}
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
			g.caller(t, callerSend{method: http.MethodPatch, target: "/api/v2/asks/" + g.member(t, "ask_id"),
				body: map[string]any{"question": "Which way does the wait go now?"}})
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
			g.record = testserver.CreateIssueDocument(t, g.w.handler, g.record, "verification.md", "# Verification\n\nOne.\n").ID
			testserver.AwaitSettled(t, g.w.database, g.record)
			g.body = map[string]any{}
		},
		read: latestVersionRead("verification_version"), later: lengthenedSince,
	}},
}

// sideBySideUnguarding are the members that sidebyside.GuardsOf takes for a guard by their name and that no
// write can hold and then find stale, by the route without its version, or with it where the versions differ,
// each with what the server does with them.
var sideBySideUnguarding = map[string]string{
	"PUT /me/documents/{id}/read version":      "no guard: how far the reader has read, which the write stores",
	"PATCH /me/marks/{kind}/{id} read_version": "no guard: how far the reader has read, which the write stores",
	"PATCH /me/marks/{kind}/{id} version":      "no guard: the reply that a dismissal reaches, which the write stores",
	"POST /definitions version":                "no guard: it picks the version whose words are defined",

	"POST /issues/{key}/artifacts precondition.blocks":        uploadedBlocks,
	"POST /projects/{key}/artifacts precondition.blocks":      uploadedBlocks,
	"POST /agents/{session_id}/artifacts precondition.blocks": uploadedBlocks,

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

const (
	uploadedBlocks = "none is held: an upload whose precondition names blocks is refused, 400 INVALID_PRECONDITION, whichever tokens it names"
	stepGeneration = "no guard: the step's first write stores it, and a later write that names another is answered 200 and changes nothing by it"
	attestedHead   = "no guard: a commit the attester read, which the write stores and compares with nothing"
)

const guardedText, guardedSince = "# A document that a guarded write names\n\nIts one passage.\n", "Its one passage, edited since it was read."

// alice sends a request of the recorder's own as alice, and answers what a 2xx held.
func (g *guarding) alice(t *testing.T, method, target string, body any) *httptest.ResponseRecorder {
	t.Helper()
	return mustGuard(t, method+" "+target, apitest.DispatchRequest(t, g.w.handler, method, target, body, "alice"))
}

// caller sends a request of the recorder's own as the caller of the guarded write.
func (g *guarding) caller(t *testing.T, send callerSend) *httptest.ResponseRecorder {
	t.Helper()
	selected, _ := g.w.forCaller(t, g.mount, g.as)
	response := httptest.NewRecorder()
	selected.handler.ServeHTTP(response, g.as.present(t, selected, send.rekeyed(), g.built.target))
	return mustGuard(t, send.method+" "+send.target, response)
}

func mustGuard(t *testing.T, sent string, response *httptest.ResponseRecorder) *httptest.ResponseRecorder {
	t.Helper()
	if response.Code/100 != 2 {
		t.Fatalf("make a guarded write ready: %s: status=%d body=%s", sent, response.Code, apitest.CutBody(response.Body.String()))
	}
	return response
}

// changes makes the write out of the request it is so far.
func (g *guarding) changes(t *testing.T, change func(sidebyside.Template) sidebyside.Template) {
	t.Helper()
	changed := change(sideBySideTemplate(t, g.built.send))
	g.built.send.header, g.built.send.raw, g.built.send.contentType, g.built.send.body = changed.Header, changed.Body, changed.Type, nil
}

func guardedDocument(t *testing.T, g *guarding) {
	t.Helper()
	owner := g.w.artifactOwner(t, g.mount, g.built)
	if owner == "" {
		t.Fatalf("%s: %s", g.built.send.target, noDocument)
	}
	named, document := besideDocument(t, g.mount, g.built, g.alice(t, http.MethodPost, owner+"/artifacts",
		map[string]string{"name": "guarded-" + uuid.NewString()[:8] + ".md", "content": guardedText}))
	testserver.AwaitSettled(t, g.w.database, document.ID)
	g.built, g.record = named, document.ID
}

// guardedPassage makes the write one beside the document's passage: the server takes the tokens of blocks
// only with an operation that names a block. The words it names the passage by stay through editedSince, so
// that only the token refuses the stale write.
func guardedPassage(t *testing.T, g *guarding) {
	t.Helper()
	guardedDocument(t, g)
	g.changes(t, func(valid sidebyside.Template) sidebyside.Template {
		return valid.WithMembers(map[string]any{"ops": []map[string]string{{"op": "insert", "after": "Its one passage", "markdown": "A line beside the passage."}}})
	})
}

type guardedUploadAnswer struct {
	Artifact struct {
		ID string `json:"id"`
	} `json:"artifact"`
}

// guardedUpload stores what the valid request uploads, so that the write replaces it with another text.
func guardedUpload(t *testing.T, g *guarding) {
	t.Helper()
	g.record = apitest.DecodeBody[guardedUploadAnswer](t, g.caller(t, g.built.send)).Artifact.ID
	testserver.AwaitSettled(t, g.w.database, g.record)
	g.changes(t, func(valid sidebyside.Template) sidebyside.Template {
		return valid.WithText("# Design\n\nThe text of the guarded write.\n")
	})
}

// guardedRebuild names a document whose history stops loading once its count of deletes is read.
func guardedRebuild(t *testing.T, g *guarding) {
	t.Helper()
	guardedDocument(t, g)
	g.body = map[string]any{"markdown": "The text the rebuild gives.\n"}
	g.last = func(t *testing.T) {
		t.Helper()
		g.w.Set(t, sidebyside.State{Evicted: g.record})
		apitest.BreakHistory(t, g.w.database, g.record)
	}
}

// guardedBlockAsk names an ask that a question block of a document holds, beside the one the request names.
func guardedBlockAsk(t *testing.T, g *guarding) {
	t.Helper()
	key := g.issueOfAsk(t)
	g.record = apitest.DecodeBody[guardedUploadAnswer](t, g.alice(t, http.MethodPost, "/api/v1/issues/"+key+"/artifacts",
		map[string]string{"name": "asking-" + uuid.NewString()[:8] + ".md", "content": apitest.TourQuestionBlock})).Artifact.ID
	testserver.AwaitSettled(t, g.w.database, g.record)
	block, _, _ := strings.Cut(strings.TrimPrefix(apitest.TourQuestionBlock, ":::ask{#"), "}")
	asked := apitest.OutsideAskOfBlock(t, apitest.OutsideAsksOf(t, g.w.handler, key, "all"), block).ID
	g.built = renamed(t, g.mount, g.built, func(named map[string]string) { named["id"] = asked })
}

func (g *guarding) issueOfAsk(t *testing.T) string {
	t.Helper()
	id := g.mount.pathValues(g.built.send.target)["id"]
	keys := g.w.strings(t, `select issue_key from asks where id::text = $1 and issue_key is not null`, id)
	if len(keys) != 1 {
		t.Fatalf("the ask %s is no issue's", id)
	}
	return keys[0]
}

// guardedAsk names an ask of alice's own on the issue of the one the request names: she may reword it, and
// answer it.
func guardedAsk(t *testing.T, g *guarding) {
	t.Helper()
	key := g.issueOfAsk(t)
	g.record = testserver.IdOf(t, "ask that a guarded write answers", g.alice(t, http.MethodPost, "/api/v1/issues/"+key+"/asks", map[string]any{"question": "Which way does alice go?"}))
	g.built = renamed(t, g.mount, g.built, func(named map[string]string) { named["id"] = g.record })
	g.body = map[string]any{"text": "That way.", "expected_edited_at": nil}
	if g.mount.method == http.MethodPut {
		g.body["state"] = "answered"
	}
}

func rewordGuardedAsk(t *testing.T, g *guarding, question string) {
	t.Helper()
	g.alice(t, http.MethodPatch, "/api/v1/asks/"+g.record, map[string]any{"question": question})
}

type guardedAskRead struct {
	EditedAt *string `json:"edited_at"`
	Answer   *struct {
		At string `json:"at"`
	} `json:"answer"`
}

func readsAsk(t *testing.T, g *guarding) guardedAskRead {
	t.Helper()
	return apitest.DecodeBody[guardedAskRead](t, g.alice(t, http.MethodGet, "/api/v2/asks/"+g.record, nil))
}

func answerTimeRead(t *testing.T, g *guarding) map[string]any {
	t.Helper()
	answer := readsAsk(t, g).Answer
	if answer == nil {
		t.Fatalf("the ask %s was answered and holds no answer", g.record)
	}
	return map[string]any{"expected_answer_at": answer.At}
}

func guardedIssue(t *testing.T, g *guarding) {
	t.Helper()
	g.record = g.mount.pathValues(g.built.send.target)["key"]
}

func retitle(t *testing.T, g *guarding, issue string) {
	t.Helper()
	g.alice(t, http.MethodPatch, "/api/v1/issues/"+issue, map[string]any{"title": "Renamed since it was read"})
}

func retitledSince(t *testing.T, g *guarding) {
	t.Helper()
	retitle(t, g, g.record)
}

func (g *guarding) member(t *testing.T, name string) string {
	t.Helper()
	named, _ := g.members(t)[name].(string)
	if named == "" {
		t.Fatalf("%s %s names no %s", g.built.send.method, g.built.send.target, name)
	}
	return named
}

func (g *guarding) members(t *testing.T) map[string]any {
	t.Helper()
	var body map[string]any
	if err := json.Unmarshal(sideBySideTemplate(t, g.built.send).Body, &body); err != nil {
		t.Fatalf("read the body of %s %s: %v", g.built.send.method, g.built.send.target, err)
	}
	return body
}

func newestVersionOf(t *testing.T, g *guarding, document string) int {
	t.Helper()
	latest := apitest.DecodeBody[struct {
		LatestVersion *int `json:"latest_version"`
	}](t, g.alice(t, http.MethodGet, "/api/v2/artifacts/"+document, nil)).LatestVersion
	if latest == nil {
		t.Fatalf("the document %s has no version", document)
	}
	return *latest
}

func latestVersionRead(name string) func(t *testing.T, g *guarding) map[string]any {
	return func(t *testing.T, g *guarding) map[string]any {
		t.Helper()
		return map[string]any{name: newestVersionOf(t, g, g.record)}
	}
}

func lengthenedSince(t *testing.T, g *guarding) {
	t.Helper()
	g.alice(t, http.MethodPost, "/api/v1/artifacts/"+g.record+"/edits",
		map[string]any{"ops": []map[string]string{{"op": "insert", "after": "end", "markdown": "A line since it was read."}}})
	testserver.AwaitSettled(t, g.w.database, g.record)
}

type guardedGoingPlan struct {
	Version string `json:"version"`
	Rows    []struct {
		Arguments struct {
			Issue string `json:"issue"`
		} `json:"arguments"`
	} `json:"rows"`
}

func readsGoingPlan(t *testing.T, g *guarding) guardedGoingPlan {
	t.Helper()
	plan := apitest.DecodeBody[guardedGoingPlan](t, g.caller(t, callerSend{method: http.MethodGet, target: "/api/v2/going-runs/" + g.record + "/plan"}))
	if plan.Version == "" || len(plan.Rows) == 0 || plan.Rows[0].Arguments.Issue == "" {
		t.Fatalf("the plan of the run %s names no version or no issue: %+v", g.record, plan)
	}
	return plan
}

// The broker caches a token's answer, so each project daemon needs a distinct issue key.
func guardedTasks(request func(t *testing.T, g *guarding) callerSend) func(t *testing.T, g *guarding) {
	return func(t *testing.T, g *guarding) {
		t.Helper()
		g.built = g.w.writesBuild(g.mount, func(t *testing.T) callerSend {
			t.Helper()
			issue := g.w.tour.Issue(t)
			g.record = issue.Key
			g.tasks = testserver.TaskWorkflowRig{RouteTour: g.w.tour, Issue: issue, Daemon: testserver.OutageByItsDaemon(t, g.w.tour, core.LegionProjectOfForTest(issue.Key), nil).As}
			return request(t, g)
		})(t)
	}
}

func buildTask(merges bool) map[string]any {
	return map[string]any{"id": "build", "role": "implementer", "merges": merges}
}

func (g *guarding) selects(t *testing.T, plan string, body map[string]any) callerSend {
	t.Helper()
	return callerSend{method: g.mount.method, target: callerFilled(t, g.mount.pattern, map[string]string{"key": g.record, "id": plan}, nil), body: body}
}

func selectPlan(t *testing.T, g *guarding, plan string, body map[string]any) {
	t.Helper()
	g.caller(t, callerSend{method: http.MethodPut, target: "/api/v2/issues/" + g.record + "/plans/" + plan, body: body})
}

func selectSteps(t *testing.T, g *guarding, generation int) {
	t.Helper()
	selectPlan(t, g, uuid.NewString(), map[string]any{"actor": apitest.DaemonSessionOf(core.LegionProjectOfForTest(g.record)), "source": "default", "generation": generation,
		"tasks": []map[string]any{{"id": "d", "steps": []string{"implementer"}}}})
}

func replannedSince(t *testing.T, g *guarding) {
	t.Helper()
	selectPlan(t, g, uuid.NewString(), map[string]any{"source": "default", "generation": 2, "tasks": []map[string]any{buildTask(true)}})
}

// Imported-plan edits may change task text, but not task identities or attributes.
func planDocument(t *testing.T, g *guarding, versions int) string {
	t.Helper()
	document := testserver.CreateIssueDocument(t, g.w.handler, g.record, "plan.md", ":::plan_task{#build steps=\"implementer\"}\nBuild the parser.\n:::\n").ID
	testserver.AwaitSettled(t, g.w.database, document)
	for version := 2; version <= versions; version++ {
		revisePlanDocument(t, g, document, version)
	}
	return document
}

func revisePlanDocument(t *testing.T, g *guarding, document string, version int) {
	t.Helper()
	apitest.EditToVersion(t, g.w.handler, document, version, map[string]any{"op": "replace", "find": "the parser", "with": "the parser again"})
	testserver.AwaitSettled(t, g.w.database, document)
}

func ownedPlan(document string) map[string]any {
	return map[string]any{"source": "owner", "generation": 1, "artifact_id": document, "tasks": []map[string]any{buildTask(false)}}
}

func editedPlan(document string) map[string]any {
	return apitest.WithFields(ownedPlan(document), map[string]any{"plan_group": "owner", "tasks": []map[string]any{}})
}

func importedPlan(t *testing.T, g *guarding) callerSend {
	t.Helper()
	document, plan, imported := planDocument(t, g, 3), uuid.NewString(), uuid.NewString()
	apitest.CheckImportReceipt(t, g.tasks.Call(t, http.MethodPut, "/workflow/import", g.tasks.Daemon, map[string]any{
		"import_id": imported, "attempts": []map[string]any{},
		"plan": map[string]any{"id": plan, "source": "owner", "plan_group": "owner", "generation": 1, "artifact_id": document, "version": 1,
			"tasks": []map[string]any{apitest.WithFields(buildTask(false), map[string]any{"text": "Build the parser."})}},
	}), imported, plan, 1)
	return g.selects(t, plan, apitest.WithFields(editedPlan(document), map[string]any{"version": 3}))
}

type guardedPlanRead struct {
	Generation int64 `json:"generation"`
	Version    *int  `json:"version"`
}

func readsPlan(t *testing.T, g *guarding) guardedPlanRead {
	t.Helper()
	plan := apitest.DecodeBody[struct {
		Plan *guardedPlanRead `json:"plan"`
	}](t, g.alice(t, http.MethodGet, "/api/v2/issues/"+g.record+"/workflow", nil)).Plan
	if plan == nil || plan.Generation < 1 {
		t.Fatalf("the issue %s has no plan selected: %+v", g.record, plan)
	}
	return *plan
}

func planGenerationRead(t *testing.T, g *guarding) map[string]any {
	t.Helper()
	return map[string]any{"generation": readsPlan(t, g).Generation}
}

func (g *guarding) launches(t *testing.T, task string) callerSend {
	t.Helper()
	team := uuid.NewString()
	return callerSend{method: g.mount.method,
		target: callerFilled(t, g.mount.pattern, map[string]string{"key": g.record, "run": g.tasks.Take(t, task, team), "number": "1"}, nil),
		body:   map[string]any{"team_run": team, "binding_id": uuid.NewString()}}
}

func launchReadinessRead(t *testing.T, g *guarding) map[string]any {
	t.Helper()
	return map[string]any{"readiness_revision": g.tasks.LaunchRevision(t, g.mount.pathValues(g.built.send.target)["run"])}
}

// launchedOnAPull confirms a launch of a task that a pull request is bound to: the server compares the revision
// of no other first launch. The launch names what the task is ready at once the revision is read, so that only
// the revision refuses the stale write. A pull request is bound by the id GitHub gave the repository of the
// issue's project.
func launchedOnAPull(t *testing.T, g *guarding) callerSend {
	t.Helper()
	const number = 73
	project := core.LegionProjectOfForTest(g.record)
	repository := "acme/" + strings.ToLower(project)
	repositoryID, _ := apitest.TestPullIDs(repository, number)
	apitest.SeedExec(t, g.w.database, "GitHub's id of the project's repository",
		`insert into project_repository_ids (project, repo, repository_id) values ($1, $2, $3)`, project, repository, repositoryID)
	testserver.SetDefaultRepository(t, g.w.handler, project, repository)
	readPullHead(t, g, repository, number, apitest.TaskWorkflowHead)
	g.tasks.SetPlan(t, map[string]any{"id": "check", "role": "tester", "repository": repository, "pull_request": number})
	g.last = func(t *testing.T) {
		t.Helper()
		g.body = apitest.WithFields(g.members(t), launchReadinessRead(t, g))
	}
	return g.launches(t, "check")
}

func readPullHead(t *testing.T, g *guarding, repository string, number int, head string) {
	t.Helper()
	apitest.WriteHead(t, g.w.database, repository, number, head, "open", g.record)
	apitest.VerifyFixturePullRepository(t, g.w.database, repository, number)
}

func boundPull(t *testing.T, g *guarding) apitest.OriginalPullSnapshot {
	t.Helper()
	pulls := testserver.ReadOriginalPullWorkflow(t, g.tasks).PullRequests
	if len(pulls) != 1 || pulls[0].Head == "" {
		t.Fatalf("the workflow of %s names no head of its one pull request: %+v", g.record, pulls)
	}
	return pulls[0]
}

func deploysAt(t *testing.T, g *guarding, generation int64) {
	t.Helper()
	g.alice(t, http.MethodPost, "/api/v1/deploys", apitest.WithFields(g.members(t), map[string]any{"generation": generation}))
}

func deployedAt(t *testing.T, g *guarding) int64 {
	t.Helper()
	listed := apitest.CurrentGenerationDeploys(t, g.w.handler, "v1")
	for _, deploy := range listed {
		if deploy.Program == g.record && deploy.Generation != nil {
			return *deploy.Generation
		}
	}
	t.Fatalf("no deploy of %d is one of %s at a generation", len(listed), g.record)
	return 0
}

// guardedAssignment names a session that the watch moves off the Sandbox it was assigned: the server refuses an
// assignment of a session that no one ever moved.
func guardedAssignment(t *testing.T, g *guarding) {
	t.Helper()
	g.record = "session-guarded-" + uuid.NewString()
	apitest.SeedExec(t, g.w.database, "the assignment that a guarded one follows", `
		insert into session_moves (session_id, person, source_machine, sandbox_uid, expires_at, consumed_at, generation)
		values ($1, 'alice', 'box', $2::uuid, $3, $3, $3)`, g.record, uuid.NewString(), time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC))
	g.body = map[string]any{"session_id": g.record, "person": "alice", "sandbox_uid": uuid.NewString()}
}

func readsIssue(t *testing.T, g *guarding) model.Issue {
	t.Helper()
	return apitest.DecodeBody[model.Issue](t, g.alice(t, http.MethodGet, "/api/v1/issues/"+g.record, nil))
}

func guardedComment(t *testing.T, g *guarding) {
	t.Helper()
	g.record = g.mount.pathValues(g.built.send.target)["id"]
}

func commentedSince(t *testing.T, g *guarding) {
	t.Helper()
	g.alice(t, http.MethodPatch, "/api/v1/comments/"+g.record, map[string]any{"body": "Edited since it was read."})
}

type guardedTextRead struct {
	Token       string `json:"token"`
	DeleteCount int64  `json:"delete_count"`
}

func readsText(t *testing.T, g *guarding) guardedTextRead {
	t.Helper()
	return apitest.DecodeBody[guardedTextRead](t, g.alice(t, http.MethodGet, "/api/v1/artifacts/"+g.record+"/text", nil))
}

func documentTokenRead(t *testing.T, g *guarding) map[string]any {
	t.Helper()
	token := readsText(t, g).Token
	if token == "" {
		t.Fatalf("the text of %s names no token", g.record)
	}
	return map[string]any{"precondition": map[string]any{"document": token}}
}

// uploadTokenRead reads the token of a document's text, or of a file's newest version, which has no text.
func uploadTokenRead(t *testing.T, g *guarding) map[string]any {
	t.Helper()
	if kinds := g.w.strings(t, `select kind from artifacts where id = $1::uuid`, g.record); slices.Equal(kinds, []string{"doc"}) {
		return documentTokenRead(t, g)
	}
	versions := apitest.DecodeBody[struct {
		Items []struct {
			Token string `json:"token"`
		} `json:"items"`
	}](t, g.caller(t, callerSend{method: http.MethodGet, target: "/api/v2/artifacts/" + g.record + "/versions?sort=-number&limit=1"})).Items
	if len(versions) != 1 || versions[0].Token == "" {
		t.Fatalf("the newest version of the file %s names no token: %+v", g.record, versions)
	}
	return map[string]any{"precondition": map[string]any{"document": versions[0].Token}}
}

func blockTokensRead(t *testing.T, g *guarding) map[string]any {
	t.Helper()
	type guard struct {
		ID    string `json:"id"`
		Token string `json:"token"`
	}
	blocks := apitest.DecodeBody[[]guard](t, g.alice(t, http.MethodGet, "/api/v1/artifacts/"+g.record+"/blocks", nil))
	if len(blocks) == 0 {
		t.Fatalf("the document %s lists no block", g.record)
	}
	return map[string]any{"precondition": map[string]any{"blocks": blocks}}
}

func editedSince(t *testing.T, g *guarding) {
	t.Helper()
	g.alice(t, http.MethodPost, "/api/v1/artifacts/"+g.record+"/edits",
		map[string]any{"ops": []map[string]string{{"op": "replace", "find": "Its one passage.", "with": guardedSince}}})
}

func uploadedSince(t *testing.T, g *guarding) {
	t.Helper()
	later := sideBySideTemplate(t, g.built.send).WithText("# Design\n\nThe text of another upload, since it was read.\n")
	sent := g.built.send
	sent.raw, sent.contentType, sent.body = later.Body, later.Type, nil
	g.caller(t, sent)
}

// deletedOnce makes the document ready and deletes and restores it, so that its count of deletes is one that
// a write without the guard does not name.
func deletedOnce(ready func(t *testing.T, g *guarding)) func(t *testing.T, g *guarding) {
	return func(t *testing.T, g *guarding) {
		t.Helper()
		ready(t, g)
		deletedSince(t, g)
	}
}

func deletedSince(t *testing.T, g *guarding) {
	t.Helper()
	apitest.MarkDeleted(t, g.w.database, g.record, 1)
	apitest.UnmarkDeleted(t, g.w.database, g.record)
}

func deleteCountRead(t *testing.T, g *guarding) map[string]any {
	t.Helper()
	count := readsText(t, g).DeleteCount
	if count < 1 {
		t.Fatalf("the text of %s names %d deletes, want the one it has had", g.record, count)
	}
	return map[string]any{"delete_count": count}
}

func publishController(t *testing.T, g *guarding, revision int) {
	t.Helper()
	g.caller(t, callerSend{method: http.MethodPut, target: "/api/v2/projects/" + g.record + "/controller",
		body: map[string]any{"session": g.w.session, "status_session": g.w.session, "revision": revision}})
}

func revisionOf(t *testing.T, response *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	revision := apitest.DecodeBody[struct {
		Revision *int64 `json:"revision"`
	}](t, response).Revision
	if revision == nil {
		t.Fatalf("the read names no revision: %s", apitest.CutBody(response.Body.String()))
	}
	return map[string]any{"revision": *revision}
}

// declaredBodies are the bodies the mount's route declares: one, or each arm of a union.
func declaredBodies(mount callerMount) []*sidebyside.Object {
	if mount.socket {
		return nil
	}
	if arms := mount.route.Body.Arms; len(arms) > 0 {
		var bodies []*sidebyside.Object
		for _, arm := range slices.Sorted(maps.Keys(arms)) {
			bodies = append(bodies, sidebyside.ObjectOf(reflect.TypeOf(arms[arm])))
		}
		return bodies
	}
	if body := core.ApiRouteShapeForTest(mount.route).Request; body != nil {
		return []*sidebyside.Object{sidebyside.ObjectOf(reflect.TypeOf(body))}
	}
	return nil
}

// unversioned is the mount's method and pattern without the version of the API.
func (mount callerMount) unversioned() string {
	return mount.method + " " + strings.TrimPrefix(strings.TrimPrefix(mount.pattern, "/api/v1"), "/api/v2")
}

// guarded sends the mount's valid request with each guard it declares, held and stale, each to a record of
// its own. A guard the recorder has no read for is named as a gap.
func (rec *sideBySideRecording) guarded(t *testing.T, w *callerWorld, mount callerMount, valid capturedCaller, template sidebyside.Template, build func(t *testing.T) callerBuilt) {
	t.Helper()
	cannot := func(guard, why string) {
		rec.cannot(mount.Name(), sidebyside.Unmade{Kind: sidebyside.KindGuard, Detail: guard, Reason: why})
	}
	if mount.method == http.MethodGet {
		cannot("", "a read writes nothing")
		return
	}
	guards := sidebyside.GuardsOf(template, declaredBodies(mount)...)
	if len(guards) == 0 {
		cannot("", "it declares no member that names a state its caller read")
		return
	}
	at := mount.unversioned()
	for _, name := range guards {
		if why := cmp.Or(sideBySideUnguarding[mount.Name()+" "+name], sideBySideUnguarding[at+" "+name]); why != "" {
			cannot(name, why)
			continue
		}
		reads := sideBySideGuards[name]
		k := slices.IndexFunc(reads, func(guard sideBySideGuard) bool { return slices.Contains(guard.at, at) })
		if k < 0 {
			cannot(name, "a gap: the recorder has no read of what it names")
			continue
		}
		for _, stale := range []bool{false, true} {
			rec.guard(t, w, mount, valid, name, reads[k], stale, build)
		}
	}
}

func (rec *sideBySideRecording) guard(t *testing.T, w *callerWorld, mount callerMount, as capturedCaller, name string, guard sideBySideGuard, stale bool, build func(t *testing.T) callerBuilt) {
	t.Helper()
	rec.kind, rec.detail = sidebyside.KindGuard, name+sidebyside.GuardHeld
	if stale {
		rec.detail = name + sidebyside.GuardStale
	}
	if guard.caller != "" {
		as = sideBySideCaller(t, guard.caller)
	}
	rec.Setup(as.id)
	g := &guarding{w: w, mount: mount, as: as, built: build(t)}
	if strings.HasPrefix(as.id, "personal-") || as.id == "shared" {
		g.built.send = g.built.send.withBearerActor(w.session)
	}
	guard.ready(t, g)
	members := guard.read(t, g)
	if stale {
		guard.later(t, g)
	}
	if g.last != nil {
		g.last(t)
	}
	g.changes(t, func(valid sidebyside.Template) sidebyside.Template {
		if g.body != nil {
			encoded, err := json.Marshal(g.body)
			if err != nil {
				t.Fatalf("encode the body of a guarded write: %v", err)
			}
			valid.Body, valid.Type = encoded, "application/json"
		}
		if tag, isTag := members[sidebyside.GuardIfMatch].(string); isTag {
			valid.Header.Set(sidebyside.GuardIfMatch, tag)
			return valid
		}
		return valid.WithMembers(members)
	})
	selected, bound := w.forCaller(t, mount, as)
	presented := as.present(t, selected, g.built.send.rekeyed(), g.built.target)
	rec.sends(as.id)
	selected.Send(t, bound, presented)
}

// The two halves of a guard differ in one thing: whether another write came between the read and the write.
// A guard with the read taken out, or with no later write, fails here.
func TestTheRecorderGuardsAWriteByWhatItJustRead(t *testing.T) {
	t.Parallel()
	const (
		edits, uploads, rebuilds = "POST /api/v2/artifacts/{id}/edits", "POST /api/v2/projects/{key}/artifacts", "POST /api/v1/artifacts/{id}/rebuild"
		answers, asks            = "POST /api/v1/asks/{id}/answer", "PATCH /api/v1/asks/{id}"
		moves, comments          = "POST /api/v2/issues/{key}/status-writes", "PUT /api/v2/comments/{id}/body"
		controllers, retracts    = "PUT /api/v2/projects/{key}/controller", "POST /api/v1/results/{id}/retract"
		deliveries, unread       = "PUT /api/v2/issues/{key}/plans/{id}", "/unread"
	)
	w := newCallerWrites(t, callerServer{}, apitest.NewServiceTokenIssuer(t), newCallerIAP(t), callerQuiet)
	lines, unmade := recordMounts(t, w, []string{edits, uploads, rebuilds, answers, asks, moves, comments, controllers, retracts, deliveries},
		func(t *testing.T, rec *sideBySideRecording, mount callerMount, request callerRequest) {
			build := w.builds(request(t, w, mount))
			if mount.Name() == deliveries {
				mount.pattern += unread
			}
			rec.guarded(t, w, mount, sideBySideCaller(t, "cookie"), sideBySideTemplate(t, build(t).send), build)
		})
	got := map[string]string{}
	for _, line := range lines {
		if line.Sent() && line.Setup == 0 {
			got[line.Mount+": "+line.Detail] = fmt.Sprint(line.Answer.Status)
		}
	}
	for _, missing := range unmade {
		got[missing.Mount+": "+missing.Detail] = missing.Reason
	}
	for at, refused := range map[string]int{
		edits + ": precondition.document":   http.StatusConflict,
		edits + ": precondition.blocks":     http.StatusConflict,
		edits + ": delete_count":            http.StatusConflict,
		uploads + ": precondition.document": http.StatusConflict,
		uploads + ": delete_count":          http.StatusConflict,
		rebuilds + ": delete_count":         http.StatusConflict,
		asks + ": delete_count":             http.StatusConflict,
		answers + ": expected_edited_at":    http.StatusConflict,
		answers + ": expected_answer_at":    http.StatusConflict,
		moves + ": expected_sequence":       http.StatusConflict,
		comments + ": If-Match":             http.StatusConflict,
		// An older publication changes nothing and is answered with the newer one.
		controllers + ": revision": http.StatusOK,
	} {
		if held := got[at+sidebyside.GuardHeld]; !strings.HasPrefix(held, "2") {
			t.Errorf("%s: a write that names what was just read is answered %q, want a 2xx", at, held)
		}
		if stale := got[at+sidebyside.GuardStale]; stale != fmt.Sprint(refused) {
			t.Errorf("%s: a write that names what another write changed is answered %q, want %d", at, stale, refused)
		}
	}
	if why := got[retracts+": "]; why != "it declares no member that names a state its caller read" {
		t.Errorf("%s: %q, want that it declares no guard", retracts, why)
	}
	if why := got[deliveries+unread+": version"]; !strings.HasPrefix(why, "a gap: ") {
		t.Errorf("%s: its guard with no read says %q, want a gap", deliveries+unread, why)
	}
}

func TestTheRecorderReadsTheRemainingWriteGuards(t *testing.T) {
	t.Parallel()
	const (
		close, review            = "POST /api/v2/issues/{key}/close", "PUT /api/v2/going-runs/{id}/plan-review"
		plans, plansV1           = "PUT /api/v2/issues/{key}/plans/{id}", "PUT /api/v1/issues/{key}/plans/{id}"
		launch, take             = "PUT /api/v2/issues/{key}/runs/{run}/launches/{number}", "POST /api/v2/issues/{key}/tasks/{task}/take"
		deploys, deploysV1       = "POST /api/v2/deploys", "POST /api/v1/deploys"
		assignments, waits       = "POST /api/v2/session-moves/assign", "PUT /api/v2/issues/{key}/workflow/waits/{id}"
		continuations, approvals = "PUT /api/v2/issues/{key}/workflow/import/continuation", "POST /api/v2/issues/{key}/parent-approvals"
		prepared                 = "POST /api/v2/issues/{key}/workflow/prepared-pull-check"
	)
	w := newCallerWrites(t, callerServer{}, apitest.NewServiceTokenIssuer(t), newCallerIAP(t), callerQuiet)
	lines, unmade := recordMounts(t, w, []string{close, review, plans, plansV1, launch, take, deploys, deploysV1, assignments, waits, continuations, approvals, prepared},
		func(t *testing.T, rec *sideBySideRecording, mount callerMount, request callerRequest) {
			if mount.Name() == review {
				// Each way to sign in to a review is served by a handler of its own (callerWorld.forCaller).
				for _, name := range []string{sidebyside.SignInCookie, sidebyside.SignInIAP} {
					signIn, _ := w.forCaller(t, mount, capturedCaller{id: name})
					signIn.handler = rec.Handler(signIn.handler, name)
				}
			}
			build := w.builds(request(t, w, mount))
			rec.guarded(t, w, mount, sideBySideCaller(t, "cookie"), sideBySideTemplate(t, build(t).send), build)
		})
	got := map[string]int{}
	codes := map[string]string{}
	answers := map[string]map[string]any{}
	for _, line := range lines {
		if line.Sent() && line.Setup == 0 {
			got[line.Mount+": "+line.Detail] = line.Answer.Status
			t.Logf("%s: %s %s body=%s: %d %s", line.Detail, line.Method, line.Target, line.Body, line.Answer.Status, line.Answer.Body)
			if len(line.Answer.Body) > 0 {
				var body map[string]any
				if err := json.Unmarshal(line.Answer.Body, &body); err != nil {
					t.Errorf("%s: read the answer: %v", line.Mount, err)
				}
				answers[line.Mount+": "+line.Detail] = body
			}
			if strings.HasSuffix(line.Detail, sidebyside.GuardStale) {
				var answer struct {
					Code string `json:"code"`
				}
				if err := json.Unmarshal(line.Answer.Body, &answer); err != nil {
					t.Errorf("%s: read the refusal: %v", line.Mount, err)
				}
				codes[line.Mount+": "+line.Detail] = answer.Code
			}
		}
	}
	for _, missing := range unmade {
		t.Logf("%s %s: %s", missing.Mount, missing.Detail, missing.Reason)
		if strings.HasPrefix(missing.Reason, "a gap: ") {
			t.Errorf("%s: its guard %s is %s", missing.Mount, missing.Detail, missing.Reason)
		}
	}
	for at, code := range map[string]string{
		close + ": expected_revision":   "CLOSE_REVISION_STALE",
		review + ": version":            "GOING_PLAN_CHANGED",
		plans + ": previous_version":    "RUN_REPORT_CONFLICT",
		launch + ": readiness_revision": "RUN_REPORT_CONFLICT",
		launch + ": revision":           "RUN_REPORT_CONFLICT",
		take + ": readiness_revision":   "RUN_REPORT_CONFLICT",
		continuations + ": generation":  "RUN_REPORT_CONFLICT",
		deploys + ": generation":        "DEPLOY_NOT_NEWEST",
		deploysV1 + ": generation":      "DEPLOY_NOT_NEWEST",
		assignments + ": generation":    "ALREADY_ACTIONED",
		waits + ": ask_revision":        "ASK_EDITED",
	} {
		if held := got[at+sidebyside.GuardHeld]; held/100 != 2 {
			t.Errorf("%s: held answered %d, want 2xx", at, held)
		}
		if stale := got[at+sidebyside.GuardStale]; stale != http.StatusConflict {
			t.Errorf("%s: stale answered %d, want 409 %s", at, stale, code)
		}
		if actual := codes[at+sidebyside.GuardStale]; actual != code {
			t.Errorf("%s: stale code is %q, want %q", at, actual, code)
		}
	}
	for at, stands := range map[string]struct{ member, value string }{
		plans + ": generation":               {"source", "owner"},
		plansV1 + ": generation":             {"source", "owner"},
		plans + ": version":                  {"version", "3"},
		plansV1 + ": version":                {"version", "3"},
		approvals + ": spec_version":         {"reviews", "[]"},
		approvals + ": verification_version": {"reviews", "[]"},
		prepared + ": generation":            {"reason", "plan_mismatch"},
	} {
		held, stale := at+sidebyside.GuardHeld, at+sidebyside.GuardStale
		if got[held]/100 != 2 || fmt.Sprint(answers[held][stands.member]) == stands.value {
			t.Errorf("%s: held answered %d with the %s %v, want a 2xx with another than %s", at, got[held], stands.member, answers[held][stands.member], stands.value)
		}
		if got[stale] != http.StatusOK || fmt.Sprint(answers[stale][stands.member]) != stands.value {
			t.Errorf("%s: stale answered %d with the %s %v, want 200 with %s", at, got[stale], stands.member, answers[stale][stands.member], stands.value)
		}
	}
}

func TestTheListNamesTheOptionalPartsOfARequest(t *testing.T) {
	t.Parallel()
	const edits, comments, uploads = "POST /api/v1/artifacts/{id}/edits", "GET /api/v2/issues/{key}/comments", "POST /api/v1/projects/{key}/artifacts"
	optional := map[string][]string{}
	for _, mount := range callerMounts(t) {
		optional[mount.Name()] = sideBySideOptional(mount)
	}
	for mount, parts := range map[string][]string{
		edits:    {"body delete_count", "body precondition.blocks.token", "body precondition.document", "header Idempotency-Key", "query session"},
		comments: {"query limit", "query session"},
		uploads:  {"body content"},
	} {
		for _, part := range parts {
			if !slices.Contains(optional[mount], part) {
				t.Errorf("%s: the optional parts %q hold no %q", mount, optional[mount], part)
			}
		}
	}
	if slices.Contains(optional[uploads], "body name") {
		t.Errorf("%s: the required member name is listed as optional", uploads)
	}
}
