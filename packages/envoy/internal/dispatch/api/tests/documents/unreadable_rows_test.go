//go:build testhooks

package documents_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/going"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	apiMoveGoing "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/going"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
)

// TestATokenWritesALensInAPrivateProjectForAPersonWhoSeesIt: a token that names the private project
// writes a lens on an issue of it, moves that lens's state and reads it, for a person on the
// project's list. For a person who may not read the project the same token writes neither, and its
// read of the lens answers as its person's own.
func TestATokenWritesALensInAPrivateProjectForAPersonWhoSeesIt(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	testserver.SeedMember(t, rig.Database, rig.Deps, apitest.UnlistedPerson, "full", "")
	issue := rig.Issue(t, apitest.PrivateTestProject, "An issue the token writes on", nil)
	rig.MakePrivate(t)
	path := "/api/v2/issues/" + issue
	body := map[string]any{
		"on": "dispatch://" + issue, "kind": graphstore.LensKindPreMortem, "findings": []string{"The finding."},
	}
	invoked := rig.Send(t, apitest.NamingToken, http.MethodPost, path+"/lenses", body)
	apitest.RequireTaken(t, "the lens that the member's token writes", invoked, http.StatusCreated)
	lens := apitest.DecodeBody[issues.LensInvokedForTest](t, invoked)
	state := map[string]any{"state": graphstore.StateOvertaken}
	apitest.RequireTaken(t, "the state that the member's token writes on its lens",
		rig.Send(t, apitest.NamingToken, http.MethodPost, apitest.StatePath(issue, lens.Address, "state"), state), http.StatusOK)
	reads := "/api/v1/references?to=" + lens.Address
	apitest.RequireTaken(t, "the member's token's read of the lens", rig.Send(t, apitest.NamingToken, http.MethodGet, reads, nil), http.StatusOK)
	unlisted := rig.NamingTokenOf(apitest.UnlistedPerson)
	for _, write := range []struct {
		path string
		body any
	}{{path + "/lenses", body}, {apitest.StatePath(issue, lens.Address, "state"), state}} {
		answer := rig.Send(t, unlisted, http.MethodPost, write.path, write.body)
		if code, _ := testserver.RefusalOf(t, answer); answer.Code != http.StatusForbidden || code != apicode.ProjectScope.V1Name() {
			t.Errorf("POST %s by the unlisted person's token: %d %s, want 403 %s", write.path, answer.Code, answer.Body, apicode.ProjectScope.V1Name())
		}
	}
	apitest.RequireTaken(t, "the unlisted person's token's read of the lens", rig.Send(t, unlisted, http.MethodGet, reads, nil), http.StatusNotFound)
}

// TestALensOnAHiddenResultIsNotPlacedOnItsIssue: a public issue's child in a private project records
// a result against a check of the public issue, and a lens of that issue stands on the result. The
// public issue's list of proposed nodes and a write on the lens once it is gone say which issue the
// lens is on, so a reader who may not read the result gets the lens from neither: not in the list,
// and the 404 of a lens nobody holds.
func TestALensOnAHiddenResultIsNotPlacedOnItsIssue(t *testing.T) {
	t.Parallel()
	apitest.OnEachNodeRoutes(t, aLensOnAHiddenResultIsNotPlacedOnItsIssueOn)
}

func aLensOnAHiddenResultIsNotPlacedOnItsIssueOn(t *testing.T, routes apitest.NodeRoutes) {
	t.Parallel()
	rig := testserver.NewReasoningRig(t)
	rig.Routes = routes
	apitest.CreateTestProject(t, rig.Handler, "HIDE")
	hidden := apitest.CreatedIssue(t, "file the hidden child", apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": "HIDE", "title": "A child in a hidden project", "parent": rig.Issue, "force": true}, "alice")).Key
	recorded := apitest.WantStatus(t, "record the hidden issue's result", apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v2/issues/"+hidden+"/results",
		map[string]any{"check": "k1", "verdict": "pass", "commit": strings.Repeat("a", 40), "negative_control": "Broke the write and the run failed."}, "alice"),
		http.StatusCreated)
	result := apitest.DecodeBody[struct {
		Result struct {
			ID string `json:"id"`
		} `json:"result"`
	}](t, recorded).Result.ID
	lens := rig.Invoke(refs.StoreRef(refs.ResultNodeKind, result), graphstore.LensKindPreMortem, "alice", nil)
	testserver.HideProject(t, rig.Database, rig.Deps, "HIDE")

	proposed := func(login string) []string {
		t.Helper()
		return testserver.ProposedRefs(testserver.ProposedOf(t, routes, rig.Issue,
			apitest.DispatchRequest(t, rig.Handler, http.MethodGet, routes.Proposed(rig.Issue), nil, login)))
	}
	rig.WriteState(lens.Address, graphstore.StateProposed)
	if got := proposed("alice"); !slices.Contains(got, lens.Address) {
		t.Fatalf("alice, who may read the result, reads the proposed nodes %q, want the lens %s among them", got, lens.Address)
	}
	if got := proposed("bob"); slices.Contains(got, lens.Address) {
		t.Errorf("bob, who may not read the result, reads the proposed nodes %q, which place the lens on %s", got, rig.Issue)
	}

	rig.WriteState(lens.Address, graphstore.StateGone)
	apitest.RequireGoneRefused(t, "alice's write on the gone lens", routes.WriteStateAs(t, rig.Handler, rig.Issue, lens.Address, graphstore.StateLive, "alice"), lens.Address)
	const nobodys = "dispatch://lens/6c1d2e3f-4a5b-4c6d-8e7f-9a0b1c2d3e4f"
	apitest.RequireNobodysAnswer(t, "bob's write on the gone lens",
		routes.WriteStateAs(t, rig.Handler, rig.Issue, lens.Address, graphstore.StateLive, "bob"),
		routes.WriteStateAs(t, rig.Handler, rig.Issue, nobodys, graphstore.StateLive, "bob"), lens.Address, nobodys)
}

// TestAShortAnswerCountsOnlyTheOpenChildrenItsReaderMayRead: X has one open child in its own
// project and one in HIDE. The model of a run is given the number of open children that the asking
// reader may read, and a run that counted the child in HIDE gives none of its stored frames once
// its reader has lost HIDE.
func TestAShortAnswerCountsOnlyTheOpenChildrenItsReaderMayRead(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	handler, database, deps, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	parent := apitest.CreateInteractionIssue(t, handler, "SEEN", "The issue asked about", "# The issue\n").Key
	apitest.CreateTestProject(t, handler, "HIDE")
	for _, project := range []string{"SEEN", "HIDE"} {
		apitest.WantStatus(t, "file a child in "+project, apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
			map[string]any{"project": project, "title": "A child in " + project, "parent": parent, "force": true}, "alice"), http.StatusCreated)
	}
	const words = "The answer's words."
	ask := func(login string) (run, given string) {
		t.Helper()
		reader := model.BrowserActor(login)
		asked, err := api.ServerRecordGoingRequestForTest(served, ctx, reader.Recorded(), "", "How many children are open?")
		if err != nil {
			t.Fatal(err)
		}
		hit := going.Hit{Kind: "issue", ID: parent, Title: "The issue asked about"}
		bodies, err := api.ServerGoingBodiesForTest(served, asked.ID, reader)(ctx, []going.Hit{hit})
		if err != nil {
			t.Fatalf("give the issue to the model of %s's run: %v", login, err)
		}
		if _, err := apiMoveGoing.AppendGoingEventForTest(ctx, database.Pool, asked.ID, going.Text(words)); err != nil {
			t.Fatal(err)
		}
		if _, err := apiMoveGoing.EndGoingRunForTest(ctx, database.Pool, asked.ID, going.End(1, 1)); err != nil {
			t.Fatal(err)
		}
		return asked.ID, bodies[hit.Key()].Fields
	}
	answers := func(run, login string) bool {
		t.Helper()
		reader := model.BrowserActor(login)
		viewer, err := access.Resolve(ctx, database.Pool, reader)
		if err != nil {
			t.Fatal(err)
		}
		reader.Viewer = &viewer
		node, found, err := refs.Node(ctx, database.Pool, reader, graphstore.KindInteraction, run, false)
		if err != nil || !found {
			t.Fatalf("read %s's run: found %t, %v", login, found, err)
		}
		return slices.ContainsFunc(node.Frames, func(frame model.GraphFrame) bool { return string(frame.Data["text"]) == `"`+words+`"` })
	}
	counts := func(who, given, want string) {
		t.Helper()
		if !strings.Contains(given, "open children: "+want+";") {
			t.Errorf("the model of %s's run is given %q, want %s open children", who, given, want)
		}
	}

	testserver.SeedMember(t, database, deps, "bob", "full", "")
	counted, given := ask("bob")
	counts("bob", given, "2")
	if !answers(counted, "bob") {
		t.Fatal("bob's run answers none of its frames while he may read both children")
	}
	testserver.HideProject(t, database, deps, "HIDE")
	if answers(counted, "bob") {
		t.Error("bob's run, which counted a child in HIDE, still answers its frames once he has lost HIDE")
	}
	apart, given := ask("bob")
	counts("bob", given, "1")
	if !answers(apart, "bob") {
		t.Error("bob's run that counted no child in HIDE answers none of its frames")
	}
	_, given = ask("alice")
	counts("alice", given, "2")
}
