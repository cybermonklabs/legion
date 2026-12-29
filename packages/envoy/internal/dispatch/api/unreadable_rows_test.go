package api

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestAProjectTokensWriteReadsTheProjectItNames: a token that names the private project writes a
// lens on an issue of it, and moves that lens's state, for a person who may not read the project.
// The same token's read of the lens answers as its person's own.
func TestAProjectTokensWriteReadsTheProjectItNames(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	seedMember(t, rig.database, rig.deps, unlistedPerson, "full", "")
	issue := rig.issue(t, privateTestProject, "An issue the token writes on", nil)
	rig.makePrivate(t)
	token := rig.namingTokenOf(unlistedPerson)
	path := "/api/v1/issues/" + issue
	invoked := rig.send(t, token, http.MethodPost, path+"/lenses", map[string]any{
		"on": "dispatch://" + issue, "kind": graphstore.LensKindPreMortem, "findings": []string{"The finding."},
	})
	requireTaken(t, "the lens that the token writes", invoked, http.StatusCreated)
	lens := decodeBody[lensInvoked](t, invoked)
	requireTaken(t, "the state that the token writes on its lens", rig.send(t, token, http.MethodPost, statePath(issue, lens.Address, "state"),
		map[string]any{"state": graphstore.StateOvertaken}), http.StatusOK)
	requireTaken(t, "the token's read of the lens", rig.send(t, token, http.MethodGet, "/api/v1/references?to="+lens.Address, nil), http.StatusNotFound)
}

// TestALensOnAHiddenResultIsNotPlacedOnItsIssue: a public issue's child in a private project records
// a result against a check of the public issue, and a lens of that issue stands on the result. The
// public issue's list of proposed nodes and a write on the lens once it is gone say which issue the
// lens is on, so a reader who may not read the result gets the lens from neither: not in the list,
// and the 404 of a lens nobody holds.
func TestALensOnAHiddenResultIsNotPlacedOnItsIssue(t *testing.T) {
	t.Parallel()
	rig := newReasoningRig(t)
	createTestProject(t, rig.handler, "HIDE")
	hidden := createdIssue(t, "file the hidden child", dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": "HIDE", "title": "A child in a hidden project", "parent": rig.issue, "force": true}, "alice")).Key
	recorded := wantStatus(t, "record the hidden issue's result", dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+hidden+"/results",
		map[string]any{"check": "k1", "verdict": "pass", "commit": strings.Repeat("a", 40), "negative_control": "Broke the write and the run failed."}, "alice"),
		http.StatusCreated)
	result := decodeBody[struct {
		Result struct {
			ID string `json:"id"`
		} `json:"result"`
	}](t, recorded).Result.ID
	lens := rig.invoke(refs.StoreRef(refs.ResultNodeKind, result), graphstore.LensKindPreMortem, "alice", nil)
	hideProject(t, rig.database, rig.deps, "HIDE")

	proposed := func(login string) []string {
		t.Helper()
		return proposedRefs(decodeBody[issueProposed](t, wantStatus(t, login+" reads the proposed nodes",
			dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/issues/"+rig.issue+"/proposed", nil, login), http.StatusOK)))
	}
	rig.writeState(lens.Address, graphstore.StateProposed)
	if got := proposed("alice"); !slices.Contains(got, lens.Address) {
		t.Fatalf("alice, who may read the result, reads the proposed nodes %q, want the lens %s among them", got, lens.Address)
	}
	if got := proposed("bob"); slices.Contains(got, lens.Address) {
		t.Errorf("bob, who may not read the result, reads the proposed nodes %q, which place the lens on %s", got, rig.issue)
	}

	rig.writeState(lens.Address, graphstore.StateGone)
	requireGoneRefused(t, "alice's write on the gone lens", writeStateAs(t, rig.handler, rig.issue, lens.Address, graphstore.StateLive, "alice"), lens.Address)
	const nobodys = "dispatch://lens/6c1d2e3f-4a5b-4c6d-8e7f-9a0b1c2d3e4f"
	requireNobodysAnswer(t, "bob's write on the gone lens",
		writeStateAs(t, rig.handler, rig.issue, lens.Address, graphstore.StateLive, "bob"),
		writeStateAs(t, rig.handler, rig.issue, nobodys, graphstore.StateLive, "bob"), lens.Address, nobodys)
}

// TestAShortAnswerCountsOnlyTheOpenChildrenItsReaderMayRead: X has one open child in its own
// project and one in HIDE. The model of a run is given the number of open children that the asking
// reader may read, and a run that counted the child in HIDE is not found, with its stored frames,
// once its reader has lost HIDE.
func TestAShortAnswerCountsOnlyTheOpenChildrenItsReaderMayRead(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	handler, database, deps, served := newRegisteredTestServer(t, testServerOptions{})
	parent := createInteractionIssue(t, handler, "SEEN", "The issue asked about", "# The issue\n").Key
	createTestProject(t, handler, "HIDE")
	for _, project := range []string{"SEEN", "HIDE"} {
		wantStatus(t, "file a child in "+project, dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
			map[string]any{"project": project, "title": "A child in " + project, "parent": parent, "force": true}, "alice"), http.StatusCreated)
	}
	const words = "The answer's words."
	ask := func(login string) (run, given string) {
		t.Helper()
		reader := model.BrowserActor(login)
		ctx := withRequestViewer(served.requestContext(ctx), reader)
		asked, err := served.recordGoingRequest(ctx, reader.Recorded(), "", "How many children are open?")
		if err != nil {
			t.Fatal(err)
		}
		hit := going.Hit{Kind: "issue", ID: parent, Title: "The issue asked about"}
		bodies, err := served.goingBodies(asked.ID, reader)(ctx, []going.Hit{hit})
		if err != nil {
			t.Fatalf("give the issue to the model of %s's run: %v", login, err)
		}
		if _, err := appendGoingEvent(ctx, database.Pool, asked.ID, going.Text(words)); err != nil {
			t.Fatal(err)
		}
		if _, err := endGoingRun(ctx, database.Pool, asked.ID, going.End(1, 1)); err != nil {
			t.Fatal(err)
		}
		return asked.ID, bodies[hit.Key()].Fields
	}
	requests := storetest.Request(t, database)
	answers := func(run, login string) bool {
		t.Helper()
		readCtx, reader := goingReplayReaderForTest(t, database.Pool, model.BrowserActor(login))
		node, found, err := refs.Node(readCtx, requests.Pool, reader, graphstore.KindInteraction, run, false)
		if err != nil {
			t.Fatalf("read %s's run: %v", login, err)
		}
		return found && slices.ContainsFunc(node.Frames, func(frame model.GraphFrame) bool { return frame.Data["text"] == words })
	}
	counts := func(who, given, want string) {
		t.Helper()
		if !strings.Contains(given, "open children: "+want+";") {
			t.Errorf("the model of %s's run is given %q, want %s open children", who, given, want)
		}
	}

	seedMember(t, database, deps, "bob", "full", "")
	counted, given := ask("bob")
	counts("bob", given, "2")
	if !answers(counted, "bob") {
		t.Fatal("bob's run answers none of its frames while he may read both children")
	}
	hideProject(t, database, deps, "HIDE")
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
