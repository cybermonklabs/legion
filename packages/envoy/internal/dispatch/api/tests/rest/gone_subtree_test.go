//go:build testhooks

package rest_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/graph/graphkit"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore/graphstoretest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

// If this test fails because it is brittle, delete it.
func TestANodeTakenGoneTakesItsWholePartOfSubtree(t *testing.T) {
	t.Parallel()
	apitest.OnEachNodeRoutes(t, aNodeTakenGoneTakesItsWholePartOfSubtreeOn)
}

func aNodeTakenGoneTakesItsWholePartOfSubtreeOn(t *testing.T, routes apitest.NodeRoutes) {
	t.Parallel()
	rig := testserver.NewReasoningRig(t)
	rig.Routes = routes
	first := rig.Invoke(rig.Spec, "trade-off", "alice", map[string]any{"findings": []string{"The first lens's finding."}})
	finding := first.Findings[0].Address
	onLens := rig.Invoke(first.Address, "trade-off", "alice", map[string]any{"findings": []string{"Said of the first lens."}})
	onFinding := rig.Invoke(finding, "trade-off", "alice", map[string]any{"findings": []string{"Said of the first lens's finding."}})
	hidden := rig.Invoke(first.Address, "trade-off", "bob", map[string]any{
		"visibility": graphstore.VisibilityAuthor, "findings": []string{"Bob keeps this one."}})

	rig.WriteState(first.Address, graphstore.StateGone)
	under := map[string]string{
		"the first lens's finding":                    finding,
		"the lens on the first lens":                  onLens.Address,
		"the finding of the lens on the first lens":   onLens.Findings[0].Address,
		"the lens on the first lens's finding":        onFinding.Address,
		"that lens's own finding":                     onFinding.Findings[0].Address,
		"bob's author-only lens on the first lens":    hidden.Address,
		"the finding of bob's author-only lens on it": hidden.Findings[0].Address,
	}
	for name, address := range under {
		if state := testserver.StoredNodeOf(t, rig.Database, address).State; state != graphstore.StateGone {
			t.Errorf("after alice took the lens %s to gone, %s %s is %s, want gone with it", first.Address, name, address, state)
		}
	}

	premortem := rig.Invoke(rig.Spec, graphstore.LensKindPreMortem, "alice", nil)
	riskWrite := rig.Post("/risks", map[string]any{
		"lens": premortem.Address, "heading": "The cache goes cold.", "early_warning": "Misses climb.", "prevention": "Warm it first.",
	}, "alice")
	if riskWrite.Code != http.StatusCreated {
		t.Fatalf("write the risk: status=%d body=%s", riskWrite.Code, riskWrite.Body.String())
	}
	risk := apitest.DecodeBody[issues.RiskWrittenForTest](t, riskWrite)
	onRisk := rig.Invoke(risk.Address, "trade-off", "alice", map[string]any{"findings": []string{"Said of the risk."}})
	constraintWrite := rig.Post("/constraints", map[string]any{"standard": "RFC 9110", "reference": "section 9.2.2"}, "alice")
	if constraintWrite.Code != http.StatusCreated {
		t.Fatalf("write the constraint: status=%d body=%s", constraintWrite.Code, constraintWrite.Body.String())
	}
	constraint := apitest.DecodeBody[issues.RiskWrittenForTest](t, constraintWrite).Address
	onConstraint := rig.Invoke(constraint, "trade-off", "alice", nil)

	rig.WriteState(risk.Address, graphstore.StateGone)
	rig.WriteState(constraint, graphstore.StateGone)
	for name, address := range map[string]string{
		"the lens on the risk": onRisk.Address, "that lens's finding": onRisk.Findings[0].Address,
		"the lens on the constraint": onConstraint.Address,
	} {
		if state := testserver.StoredNodeOf(t, rig.Database, address).State; state != graphstore.StateGone {
			t.Errorf("after alice took its parent to gone, %s %s is %s, want gone with it", name, address, state)
		}
	}

	token := testserver.PersonalTokenOwnedBy(t, rig.Database, "alice")
	asAgent := func(method, path string, body map[string]any) *httptest.ResponseRecorder {
		body["actor"] = map[string]any{"kind": "session", "id": "ses_alice_gone_agent"}
		response := httptest.NewRecorder()
		rig.Handler.ServeHTTP(response, apitest.BrokerRequest(t, method, path, body, "Bearer "+token, ""))
		return response
	}
	ownRisk := asAgent(http.MethodPost, routes.Under(rig.Issue, "/risks"), map[string]any{
		"lens": premortem.Address, "heading": "A job runs twice.", "early_warning": "Two drainers.", "prevention": "One drainer.",
	})
	ownConstraint := asAgent(http.MethodPost, routes.Under(rig.Issue, "/constraints"), map[string]any{"standard": "RFC 9111", "reference": "section 4"})
	ownLens := asAgent(http.MethodPost, routes.Lenses(rig.Issue), map[string]any{"on": rig.Spec, "kind": "trade-off", "findings": []string{"The agent's own finding."}})
	if ownLens.Code != http.StatusCreated {
		t.Fatalf("the agent invokes its own lens: status=%d body=%s", ownLens.Code, ownLens.Body.String())
	}
	ownFinding := apitest.DecodeBody[issues.LensInvokedForTest](t, ownLens).Findings[0].Address
	written := map[string]*httptest.ResponseRecorder{"risk": ownRisk, "constraint": ownConstraint}
	for name, response := range written {
		if response.Code != http.StatusCreated {
			t.Fatalf("the agent writes its own %s: status=%d body=%s", name, response.Code, response.Body.String())
		}
	}
	for name, address := range map[string]string{
		"risk": apitest.DecodeBody[issues.RiskWrittenForTest](t, ownRisk).Address, "constraint": apitest.DecodeBody[issues.RiskWrittenForTest](t, ownConstraint).Address,
		"finding": ownFinding,
	} {
		refused := asAgent(routes.State(rig.Issue, address, graphstore.StateGone))
		if refused.Code != http.StatusForbidden || !strings.Contains(refused.Body.String(), apicode.StateNotPermitted.V1Name()) ||
			!strings.Contains(refused.Body.String(), address) {
			t.Errorf("the agent's gone on its own %s %s answers %d %s, want 403 %s naming it: a person alone takes a %s to gone",
				name, address, refused.Code, refused.Body.String(), apicode.StateNotPermitted.V1Name(), name)
		}
		if state := testserver.StoredNodeOf(t, rig.Database, address).State; state != graphstore.StateLive {
			t.Errorf("after the agent's gone on its own %s %s, it is %s, want the live it held", name, address, state)
		}
		if overtaken := asAgent(routes.State(rig.Issue, address, graphstore.StateOvertaken)); overtaken.Code != http.StatusOK {
			t.Errorf("the agent marks its own %s %s overtaken: status=%d body=%s, want 200", name, address, overtaken.Code, overtaken.Body.String())
		}
	}

	settle := testserver.NewSettleRig(t)
	alice := model.Actor{Kind: "user", ID: "alice"}
	takeGone := func(name, address string) *httptest.ResponseRecorder {
		t.Helper()
		response := routes.WriteStateAs(t, settle.Handler, settle.Issue.Key, address, graphstore.StateGone, "alice")
		if response.Code != http.StatusOK {
			t.Errorf("alice's gone on %s %s: status=%d body=%s, want 200: a person takes a lens, a finding, a risk or a constraint to gone",
				name, address, response.Code, response.Body.String())
		}
		return response
	}
	hiddenFromAlice := func(name, address string) {
		t.Helper()
		if read := apitest.DispatchReferences(t, settle.Handler, address, "alice"); read.Code != http.StatusNotFound {
			t.Fatalf("alice reads %s %s: status=%d body=%s, want 404: the test's premise is that she may not see it",
				name, address, read.Code, read.Body.String())
		}
	}

	l1 := settle.Invoke(t, "alice's trade-off analysis L1 on the spec", settle.AsAlice, map[string]any{
		"on": settle.Spec, "kind": "trade-off", "findings": []string{"F1, the one finding of L1."},
	})
	f1 := l1.Findings[0]
	l3 := settle.Invoke(t, "the first agent's lens L3 on L1", settle.AsFirst, map[string]any{"on": l1.Address, "kind": "trade-off"})
	l4 := settle.Invoke(t, "the second agent's lens L4 on F1", settle.AsSecond, map[string]any{
		"on": f1.Address, "kind": "trade-off", "visibility": graphstore.VisibilityAuthor, "findings": []string{"F4, the one finding of L4."},
	})
	f4 := l4.Findings[0]
	l5 := settle.Invoke(t, "the second agent's lens L5 on F4", settle.AsSecond, map[string]any{
		"on": f4.Address, "kind": "trade-off", "visibility": graphstore.VisibilityAuthor,
	})
	tree := []struct {
		name, address, id string
		hidden            bool
	}{
		{"F1", f1.Address, f1.BlockID, false}, {"L3", l3.Address, l3.ID, false}, {"L4", l4.Address, l4.ID, true},
		{"F4", f4.Address, f4.BlockID, true}, {"L5", l5.Address, l5.ID, true},
	}
	treeTuples := map[string]int{}
	for _, node := range tree {
		if node.hidden {
			hiddenFromAlice(node.name, node.address)
		}
		treeTuples[node.name] = len(stateHistoryOf(t, settle.Database, node.address))
	}
	taken := takeGone("L1", l1.Address)
	wantTaken := issues.NodeStateWrittenForTest{
		Node:     graphkit.ReasoningEndForTest{Address: l1.Address, Kind: graphstore.KindLens, State: graphstore.StateGone, Visibility: graphstore.VisibilityProject},
		Previous: graphstore.StateLive,
	}
	if answer := apitest.DecodeBody[issues.NodeStateWrittenForTest](t, taken); answer != wantTaken {
		t.Errorf("alice's gone on L1 answers %+v, want %+v: L1 alone, moved from live to gone", answer, wantTaken)
	}
	l1History := stateHistoryOf(t, settle.Database, l1.Address)
	takenAt := l1History[len(l1History)-1].At
	for _, node := range tree {
		if strings.Contains(taken.Body.String(), node.address) || strings.Contains(taken.Body.String(), node.id) {
			t.Errorf("alice's gone on L1 answers %s, which names %s %s: its answer names L1 alone", taken.Body.String(), node.name, node.address)
		}
		if state := testserver.StoredNodeOf(t, settle.Database, node.address).State; state != graphstore.StateGone {
			t.Errorf("alice's gone on L1 %s left %s %s at %s, want gone with it: a node's gone takes its whole part_of subtree, at every depth and whoever may see each node",
				l1.Address, node.name, node.address, state)
			continue
		}
		history := stateHistoryOf(t, settle.Database, node.address)
		newest := history[len(history)-1]
		if len(history) != treeTuples[node.name]+1 || newest.ToID != graphstore.StateGone || !newest.Who.SameAs(alice) || !newest.At.Equal(takenAt) {
			t.Errorf("%s %s holds %d state tuples, the newest %s written by %+v at %s; want %d, the newest gone written by alice at %s, in L1's own write",
				node.name, node.address, len(history), newest.ToID, newest.Who, newest.At, treeTuples[node.name]+1, takenAt)
		}
	}
	testserver.RequireReadsAsALensNobodyWrote(t, func(read, status, login string) string {
		return fmt.Sprintf("%s's %s once L1 is gone answers %s, want 404 NOT_FOUND as for a lens nobody wrote", login, read, status)
	}, testserver.LensReader{Login: "the first agent", As: settle.AsFirst, Lens: l3}, testserver.LensReader{Login: "the second agent", As: settle.AsSecond, Lens: l4},
		testserver.LensReader{Login: "the second agent", As: settle.AsSecond, Lens: l5})

	requireTakenWith := func(parentName, parent, name, address string) {
		t.Helper()
		if state := testserver.StoredNodeOf(t, settle.Database, address).State; state != graphstore.StateGone {
			t.Errorf("alice's gone on %s %s left %s %s at %s, want gone with it: a node's gone takes its whole part_of subtree, at every depth and whoever invoked each node",
				parentName, parent, name, address, state)
		}
	}
	alicePremortem := settle.Invoke(t, "alice's pre-mortem", settle.AsAlice, map[string]any{"on": settle.Spec, "kind": graphstore.LensKindPreMortem})
	r := settle.Risk(t, "R, alice's risk", settle.AsAlice, alicePremortem.Address)
	l6 := settle.Invoke(t, "the first agent's lens L6 on R", settle.AsFirst, map[string]any{"on": r.Address, "kind": "trade-off"})
	aliceConstraint := apitest.DecodeBody[issues.RiskWrittenForTest](t, settle.Posted(t, "alice's constraint", "/api/v1/issues/"+settle.Issue.Key+"/constraints", settle.AsAlice,
		map[string]any{"standard": "RFC 9110", "reference": "section 9.2.2"})).Address
	onAliceConstraint := settle.Invoke(t, "the first agent's lens on alice's constraint", settle.AsFirst, map[string]any{"on": aliceConstraint, "kind": "trade-off"})
	takeGone("R", r.Address)
	requireTakenWith("R", r.Address, "L6", l6.Address)
	takeGone("her constraint", aliceConstraint)
	requireTakenWith("her constraint", aliceConstraint, "the first agent's lens on it", onAliceConstraint.Address)

	refusedGone := func(name, address, id string) string {
		t.Helper()
		held := testserver.StoredStateOf(t, settle.Database, address)
		response := settle.AsFirst(routes.State(settle.Issue.Key, address, graphstore.StateGone))
		t.Logf("%s: status=%d body=%s", name, response.Code, response.Body.String())
		refused := response.Code == http.StatusForbidden
		if refused {
			refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, response)
			refused = refusal.Code == apicode.StateNotPermitted.V1Name() && strings.Contains(refusal.Error, address)
		}
		if !refused {
			t.Errorf("%s answers %d %s, want 403 %s naming %s: a person alone takes a lens, a finding, a risk or a constraint to gone, its author included",
				name, response.Code, response.Body.String(), apicode.StateNotPermitted.V1Name(), address)
		}
		after := testserver.StoredStateOf(t, settle.Database, address)
		if after.State != held.State {
			t.Errorf("%s left %s at %s, want the %s it held", name, address, after.State, held.State)
		}
		if after.Tuples != held.Tuples {
			t.Errorf("%s left %s with %d state tuples, want the %d it held", name, address, after.Tuples, held.Tuples)
		}
		return strings.ReplaceAll(response.Body.String(), id, "<node>")
	}
	agentPremortem := settle.Invoke(t, "the first agent's pre-mortem", settle.AsFirst, map[string]any{"on": settle.Spec, "kind": graphstore.LensKindPreMortem})
	bare := settle.Risk(t, "The first agent's risk with nothing under it", settle.AsFirst, agentPremortem.Address)
	covered := settle.Risk(t, "The first agent's risk alice looks at", settle.AsFirst, agentPremortem.Address)
	settle.Invoke(t, "alice's lens on the first agent's second risk, reserved for her", settle.AsAlice, map[string]any{
		"on": covered.Address, "kind": "trade-off", "visibility": graphstore.VisibilityAuthor,
	})
	bareRefusal := refusedGone("the first agent's gone on its own risk "+bare.Address+", with nothing under it", bare.Address, bare.ID)
	coveredRefusal := refusedGone("the first agent's gone on its own risk "+covered.Address+", under which alice keeps a lens", covered.Address, covered.ID)
	if bareRefusal != coveredRefusal {
		t.Errorf("the first agent's gone on its risk %s with nothing under it answers %s, and on its risk %s under which alice keeps a lens %s: want the two alike",
			bare.Address, bareRefusal, covered.Address, coveredRefusal)
	}
	agentConstraint := apitest.DecodeBody[issues.RiskWrittenForTest](t, settle.Posted(t, "the first agent's constraint", "/api/v1/issues/"+settle.Issue.Key+"/constraints", settle.AsFirst,
		map[string]any{"standard": "RFC 9111", "reference": "section 4"}))
	refusedGone("the first agent's gone on its own constraint "+agentConstraint.Address, agentConstraint.Address, agentConstraint.ID)
	if marked := settle.AsFirst(routes.State(settle.Issue.Key, bare.Address, graphstore.StateOvertaken)); marked.Code != http.StatusOK {
		t.Errorf("the first agent marks its own risk %s overtaken: status=%d body=%s, want 200", bare.Address, marked.Code, marked.Body.String())
	}

	analysis := settle.Invoke(t, "the first agent's trade-off analysis", settle.AsFirst, map[string]any{
		"on": settle.Spec, "kind": "trade-off", "findings": []string{"F7, the first agent's own finding."},
	})
	f7 := analysis.Findings[0]
	l7 := settle.Invoke(t, "the second agent's lens L7 on F7", settle.AsSecond, map[string]any{
		"on": f7.Address, "kind": "trade-off", "visibility": graphstore.VisibilityAuthor,
	})
	hiddenFromAlice("L7", l7.Address)
	l7Held := testserver.StoredNodeOf(t, settle.Database, l7.Address).State
	refusedGone("the first agent's gone on its own finding F7 "+f7.Address, f7.Address, f7.BlockID)
	if state := testserver.StoredNodeOf(t, settle.Database, l7.Address).State; state != l7Held {
		t.Errorf("the first agent's gone on F7 %s left L7 %s at %s, want the %s it held", f7.Address, l7.Address, state, l7Held)
	}
	takeGone("F7", f7.Address)
	requireTakenWith("F7", f7.Address, "L7", l7.Address)
}

func TestAWriteOnALensOnARemovedDocumentIsRefusedAsGone(t *testing.T) {
	t.Parallel()
	apitest.OnEachNodeRoutes(t, aWriteOnALensOnARemovedDocumentIsRefusedAsGoneOn)
}

func aWriteOnALensOnARemovedDocumentIsRefusedAsGoneOn(t *testing.T, routes apitest.NodeRoutes) {
	t.Parallel()
	rig := testserver.NewReasoningRig(t)
	rig.Routes = routes
	type lensed struct {
		document     model.Artifact
		address      string
		lens, hidden issues.LensInvokedForTest
		finding      issues.LensFindingForTest
		risk         issues.RiskWrittenForTest
	}
	riskUnder := func(lens string) map[string]any {
		return map[string]any{"lens": lens, "heading": "The import stalls.", "early_warning": "Rows stop.", "prevention": "Batch it."}
	}
	makeLensed := func(name string) lensed {
		t.Helper()
		document := apitest.EmptyDocument(t, rig.Handler, rig.Issue, name)
		made := lensed{document: document, address: "dispatch://" + rig.Issue + "/artifact/" + document.Slug}
		made.lens = rig.Invoke(made.address, graphstore.LensKindPreMortem, "alice", nil)
		made.finding = apitest.DecodeBody[issues.LensFindingForTest](t, apitest.Created(t, "alice's finding under "+made.lens.Address,
			rig.Post(apitest.NodePath(made.lens.Address, "findings"), map[string]any{"text": "The import holds a lock."}, "alice")))
		made.risk = apitest.DecodeBody[issues.RiskWrittenForTest](t, apitest.Created(t, "alice's risk under "+made.lens.Address,
			rig.Post("/risks", riskUnder(made.lens.Address), "alice")))
		made.hidden = rig.Invoke(made.address, "trade-off", "alice", map[string]any{"visibility": graphstore.VisibilityAuthor})
		return made
	}
	requireHeld := func(when string, d lensed, want string) {
		t.Helper()
		for _, address := range []string{d.lens.Address, d.finding.Address, d.risk.Address, d.hidden.Address} {
			if state := testserver.StoredNodeOf(t, rig.Database, address).State; state != want {
				t.Fatalf("%s, %s reads %s in the store; the test's premise is %s", when, address, state, want)
			}
		}
	}
	requireGoneNamed := func(name string, response *httptest.ResponseRecorder, address string) {
		t.Helper()
		refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, response)
		if response.Code != http.StatusConflict || refusal.Code != apicode.NodeGone.V1Name() || !graphstoretest.NamesAsAWord(refusal.Error, address) {
			t.Errorf("%s answers %d %s, want 409 %s naming %s", name, response.Code, response.Body.String(), apicode.NodeGone.V1Name(), address)
		}
	}
	nobodysID := uuid.NewString()
	nobodys := refs.StoreRef(graphstore.KindLens, nobodysID)
	requireRefusedAsGone := func(when string, d lensed) {
		t.Helper()
		for _, node := range []struct{ name, address string }{
			{"the pre-mortem", d.lens.Address}, {"its finding", d.finding.Address}, {"its risk", d.risk.Address},
			{"her own analysis", d.hidden.Address},
		} {
			requireGoneNamed(fmt.Sprintf("%s, alice's overtaken on %s %s", when, node.name, node.address),
				routes.WriteStateAs(t, rig.Handler, rig.Issue, node.address, graphstore.StateOvertaken, "alice"), node.address)
		}
		requireGoneNamed(when+", a finding alice adds to the pre-mortem "+d.lens.Address,
			rig.Post(apitest.NodePath(d.lens.Address, "findings"), map[string]any{"text": "One more."}, "alice"), d.lens.Address)
		requireGoneNamed(when+", a risk alice writes under the pre-mortem "+d.lens.Address,
			rig.Post("/risks", riskUnder(d.lens.Address), "alice"), d.lens.Address)
		apitest.RequireNobodysAnswer(t, when+", bob's overtaken on alice's own analysis "+d.hidden.Address,
			routes.WriteStateAs(t, rig.Handler, rig.Issue, d.hidden.Address, graphstore.StateOvertaken, "bob"),
			routes.WriteStateAs(t, rig.Handler, rig.Issue, nobodys, graphstore.StateOvertaken, "bob"), d.hidden.ID, nobodysID)
		apitest.RequireNobodysAnswer(t, when+", a finding bob adds to alice's own analysis "+d.hidden.Address,
			rig.Post(apitest.NodePath(d.hidden.Address, "findings"), map[string]any{"text": "Bob's."}, "bob"),
			rig.Post(apitest.NodePath(nobodys, "findings"), map[string]any{"text": "Bob's."}, "bob"), d.hidden.ID, nobodysID)
	}

	d, e := makeLensed("Notes D.md"), makeLensed("Notes E.md")
	apitest.RemoveAsABuildStatingTheNodeGone(t, rig.Database, d.document)
	apitest.SweepAsTheTick(t, rig.Database)
	requireHeld("after D's removal as a build stating its node gone removes it, and the sweep", d, graphstore.StateGone)
	apitest.RemoveAsTheReleaseBefore(t, rig.Database, e.document)
	requireHeld("after E's removal as the release before this one removes it", e, graphstore.StateLive)

	lenses, partOfs := rig.Counts(graphstore.KindLens, graphstore.TuplePartOf)
	states := apitest.StateTupleCount(t, rig.Database)
	requireRefusedAsGone("after D's removal", d)
	requireGoneNamed("after D's removal, a lens alice invokes on D",
		rig.PostLens(map[string]any{"on": d.address, "kind": "trade-off"}, "alice"), d.address)
	requireRefusedAsGone("after E's removal as the release before this one removes it", e)
	if nodes, tuples := rig.Counts(graphstore.KindLens, graphstore.TuplePartOf); nodes != lenses || tuples != partOfs {
		t.Errorf("the refused writes moved the lenses from %d to %d and the part_of tuples from %d to %d", lenses, nodes, partOfs, tuples)
	}
	if after := apitest.StateTupleCount(t, rig.Database); after != states {
		t.Errorf("the refused writes moved the state tuples from %d to %d", states, after)
	}
}

func TestALensOnARemovedBlockOrARetiredDocumentNamesItsParent(t *testing.T) {
	t.Parallel()
	rig := testserver.NewReasoningRig(t)
	onBlock := rig.Invoke(rig.SecondCheck, "trade-off", "alice", nil)
	apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+rig.Issue, "verification.md", apitest.CheckServing("k1", rig.Requirement))
	if removed := apitest.DispatchReferences(t, rig.Handler, rig.SecondCheck, "alice"); removed.Code != http.StatusNotFound {
		t.Fatalf("version 2 of the verification document drops k2, yet %s answers %d %s", rig.SecondCheck, removed.Code, removed.Body.String())
	}
	if state := testserver.StoredNodeOf(t, rig.Database, onBlock.Address).State; state != graphstore.StateLive {
		t.Errorf("the lens %s on the removed block is %s, want live", onBlock.Address, state)
	}
	pinned := rig.SecondCheck + "@v1"
	if read := rig.Lenses(onBlock.Address, "alice"); read.Lens == nil || read.Lens.On == nil || *read.Lens.On != pinned {
		t.Errorf("the lens read of %s answers on=%v, want %s, the block at the last version that held it", onBlock.Address, testserver.LensOn(read), pinned)
	}
	requireNamedParent(t, rig, onBlock.Address, rig.SecondCheck)

	notes := apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+rig.Issue, "notes.md", "# Notes\n\nOne paragraph.\n")
	document := "dispatch://" + rig.Issue + "/artifact/" + notes.Artifact.Slug
	block := refs.BlockRef(document, testserver.FirstBlockOf(t, rig.Handler, notes.Artifact.ID))
	onDocument := rig.Invoke(document, "trade-off", "alice", nil)
	onNotesBlock := rig.Invoke(block, "trade-off", "alice", nil)
	ctx := context.Background()
	tx, err := rig.Database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the retirement: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := docs.RetireDocument(ctx, tx, events.NewBroker(), notes.Artifact.ID, model.Actor{Kind: "user", ID: "alice"}, "The test retires the notes."); err != nil {
		t.Fatalf("retire %s: %v", document, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the retirement: %v", err)
	}
	for address, on := range map[string]string{onDocument.Address: document, onNotesBlock.Address: block} {
		if state := testserver.StoredNodeOf(t, rig.Database, address).State; state != graphstore.StateLive {
			t.Errorf("the lens %s on %s of the retired document is %s, want live", address, on, state)
		}
		if read := rig.Lenses(address, "alice"); read.Lens == nil || read.Lens.On == nil || *read.Lens.On != on+"@v1" {
			t.Errorf("the lens read of %s answers on=%v, want %s@v1, at the last version of the retired document", address, testserver.LensOn(read), on)
		}
		requireNamedParent(t, rig, address, on)
	}
}

func requireNamedParent(t *testing.T, rig testserver.ReasoningRig, address, want string) {
	t.Helper()
	response := apitest.DispatchReferences(t, rig.Handler, address, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read %s: status=%d body=%s", address, response.Code, response.Body.String())
	}
	node := apitest.DecodeBody[model.GraphReferences](t, response).Node
	if node.Parent == nil || (node.Parent.Ref != want && node.Parent.Ref != want+"@v1") {
		t.Errorf("GET /api/v1/references of %s answers parent %+v, want one naming %s", address, node.Parent, want)
	}
	if node.ParentVersion == nil || *node.ParentVersion != 1 {
		t.Errorf("GET /api/v1/references of %s answers parent_version %v, want 1, the last version that held its parent", address, node.ParentVersion)
	}
}

func TestAFindingAskedForProjectUnderAnAuthorOnlyLensIsRefused(t *testing.T) {
	t.Parallel()
	apitest.OnEachNodeRoutes(t, aFindingAskedForProjectUnderAnAuthorOnlyLensIsRefusedOn)
}

func aFindingAskedForProjectUnderAnAuthorOnlyLensIsRefusedOn(t *testing.T, routes apitest.NodeRoutes) {
	t.Parallel()
	rig := testserver.NewReasoningRig(t)
	rig.Routes = routes
	lens := rig.Invoke(rig.Spec, "trade-off", "alice", map[string]any{"visibility": graphstore.VisibilityAuthor})
	nodes, tuples := rig.Counts(refs.BlockNodeKind, graphstore.TuplePartOf)
	asked := "a finding asked for project under alice's author-only lens " + lens.Address
	answer := apitest.RequireRefusedNaming(t, asked, rig.Post(apitest.NodePath(lens.Address, "findings"), map[string]any{
		"text": "Every reader would see this.", "visibility": graphstore.VisibilityProject}, "alice"),
		http.StatusBadRequest, apicode.VisibilityWiderThanParent.V1Name(), lens.Address)
	if !strings.HasPrefix(answer.Error, lens.Address+"#b-") {
		t.Errorf("%s is refused %q, want it to name the finding it drew, %s#b-<id>, first", asked, answer.Error, lens.Address)
	}
	if afterNodes, afterTuples := rig.Counts(refs.BlockNodeKind, graphstore.TuplePartOf); afterNodes != nodes || afterTuples != tuples {
		t.Errorf("the refused finding left %d block nodes and %d part_of tuples, want the %d and %d before it", afterNodes, afterTuples, nodes, tuples)
	}
	unasked := rig.Post(apitest.NodePath(lens.Address, "findings"), map[string]any{"text": "Alice keeps this."}, "alice")
	if unasked.Code != http.StatusCreated {
		t.Fatalf("a finding asked for no visibility under %s: status=%d body=%s", lens.Address, unasked.Code, unasked.Body.String())
	}
	if written := apitest.DecodeBody[issues.LensFindingForTest](t, unasked); written.Visibility != graphstore.VisibilityAuthor {
		t.Errorf("a finding asked for no visibility under the author-only lens %s is %q, want author, its lens's", lens.Address, written.Visibility)
	}
}

func stateHistoryOf(t *testing.T, database *store.Store, address string) []graphstore.Tuple {
	t.Helper()
	node := testserver.StoredNodeOf(t, database, address)
	return apitest.StateHistoryOfNode(t, database, node.Kind, node.ID)
}
