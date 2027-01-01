//go:build testhooks

package graph_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/documentkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/documents"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore/graphstoretest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/explaintest"
)

func requireNodeState(t *testing.T, handler http.Handler, address, want string) {
	t.Helper()
	if got := apitest.GraphEdges(t, handler, url.Values{"to": {address}}).Node.State; got != want {
		t.Fatalf("%s reads node state %q, want %q", address, got, want)
	}
}

func proposedRead(t *testing.T, routes apitest.NodeRoutes, handler http.Handler, issue string) []issues.ProposedNodeForTest {
	t.Helper()
	return testserver.ProposedOf(t, routes, issue, apitest.DispatchRequest(t, handler, http.MethodGet, routes.Proposed(issue), nil, "alice"))
}

func newestStateTuple(t *testing.T, database *store.Store, kind, id string) graphstore.Tuple {
	t.Helper()
	history := apitest.StateHistoryOfNode(t, database, kind, id)
	if len(history) == 0 {
		t.Fatalf("the store holds no state tuple of %s %s", kind, id)
	}
	return history[len(history)-1]
}

// If this test fails because it is brittle, delete it.
func TestTheStateRouteTakesTheFiveValuesWhereTheyApplyAndRefusesTheRest(t *testing.T) {
	t.Parallel()
	apitest.OnEachNodeRoutes(t, theStateRouteTakesTheFiveValuesWhereTheyApplyAndRefusesTheRestOn)
}

func theStateRouteTakesTheFiveValuesWhereTheyApplyAndRefusesTheRestOn(t *testing.T, routes apitest.NodeRoutes) {
	t.Parallel()
	rig := testserver.NewReasoningRig(t)
	rig.Routes = routes
	ctx := context.Background()
	lens := rig.Invoke(rig.Spec, "trade-off", "alice", nil)

	for _, state := range []string{graphstore.StateProposed, graphstore.StateOvertaken, graphstore.StateLive, graphstore.StateGone} {
		before := apitest.GraphEdges(t, rig.Handler, url.Values{"to": {lens.Address}}).Node.State
		written := rig.WriteState(lens.Address, state)
		if written.Node.State != state || written.Previous != before || written.Node.Kind != graphstore.KindLens {
			t.Fatalf("the write of %s on the lens answers %+v, want the lens at %s from %s", state, written, state, before)
		}
		newest := newestStateTuple(t, rig.Database, graphstore.KindLens, lens.ID)
		if newest.ToID != state || newest.Who.Kind != "user" || newest.Who.ID != "alice" || newest.SourceEvent != graphstore.NoEvent {
			t.Fatalf("the lens's newest state tuple is %+v, want %s written by alice at no event", newest, state)
		}
		if state != graphstore.StateGone {
			requireNodeState(t, rig.Handler, lens.Address, state)
		}
	}
	if node, held, err := graphstore.ReadNode[graphstore.LensAttributes](ctx, rig.Database.Pool, graphstore.KindLens, lens.ID); err != nil || !held || node.State != graphstore.StateGone {
		t.Fatalf("the lens's row is %+v (held %t, %v), want it at gone", node, held, err)
	}
	held := apitest.StateTupleCount(t, rig.Database)
	for _, asked := range []string{graphstore.StateLive, graphstore.StateProposed, graphstore.StateOvertaken} {
		apitest.RequireGoneRefused(t, asked+" on the gone lens", routes.WriteStateAs(t, rig.Handler, rig.Issue, lens.Address, asked, "alice"), lens.Address)
	}
	if after := apitest.StateTupleCount(t, rig.Database); after != held {
		t.Fatalf("the refused writes on the gone lens moved the state tuples from %d to %d", held, after)
	}

	for _, state := range []string{graphstore.StateProposed, graphstore.StateOvertaken, graphstore.StateLive} {
		rig.WriteState(rig.Requirement, state)
		requireNodeState(t, rig.Handler, rig.Requirement, state)
	}
	apitest.RequireRefusedNaming(t, "gone on the requirement", routes.WriteStateAs(t, rig.Handler, rig.Issue, rig.Requirement, graphstore.StateGone, "alice"),
		http.StatusConflict, apicode.NodeStateNotWritable.V1Name(), refs.BlockNodeKind, rig.Requirement, graphstore.StateLive, graphstore.StateGone)
	requireNodeState(t, rig.Handler, rig.Requirement, graphstore.StateLive)
	settleRefused := apicode.NodeStateNotWritable
	if routes.Version == "v2" {
		settleRefused = apicode.NodeNotProposed
	}
	apitest.RequireRefusedNaming(t, "settled on the live requirement through the state route",
		routes.WriteStateAs(t, rig.Handler, rig.Issue, rig.Requirement, graphstore.StateSettled, "alice"),
		http.StatusConflict, settleRefused.V1Name(), refs.BlockNodeKind, rig.Requirement, graphstore.StateLive, graphstore.StateSettled)

	before := apitest.StateTupleCount(t, rig.Database)
	apitest.RequireRefusedNaming(t, "a word that is no value", routes.WriteStateAs(t, rig.Handler, rig.Issue, rig.Requirement, "propsed", "alice"),
		http.StatusBadRequest, "INVALID_ATTRIBUTE_VALUE", append([]string{graphstore.AttributeState, "propsed"}, graphstoretest.NodeStates()...)...)
	method, path, body := routes.State(rig.Issue, rig.Requirement, "")
	delete(body, "state")
	apitest.RequireRefusedNaming(t, "a body that names no state", apitest.DispatchRequest(t, rig.Handler, method, path, body, "alice"),
		http.StatusBadRequest, "INVALID_ATTRIBUTE_VALUE", append([]string{graphstore.AttributeState}, graphstoretest.NodeStates()...)...)
	misspelled := apitest.CountRows(t, rig.Database, `select count(*) from graph_tuples where to_id = 'propsed'`)
	if after := apitest.StateTupleCount(t, rig.Database); misspelled != 0 || after != before {
		t.Fatalf("the refused write stored %d tuples at propsed and moved the state tuples from %d to %d", misspelled, before, after)
	}
	requireNodeState(t, rig.Handler, rig.Requirement, graphstore.StateLive)

	hidden := rig.Invoke(rig.Spec, "trade-off", "alice", map[string]any{"visibility": graphstore.VisibilityAuthor})
	nobody := graphstore.KindLens + "/" + uuid.NewString()
	apitest.RequireNobodysAnswer(t, "bob's write on alice's hidden lens",
		routes.WriteStateAs(t, rig.Handler, rig.Issue, graphstore.KindLens+"/"+hidden.ID, graphstore.StateProposed, "bob"),
		routes.WriteStateAs(t, rig.Handler, rig.Issue, nobody, graphstore.StateProposed, "bob"),
		graphstore.KindLens+"/"+hidden.ID, nobody)
}

// If this test fails because it is brittle, delete it.
func TestALensTakenGoneTakesItsFindingsAndRisksGone(t *testing.T) {
	t.Parallel()
	apitest.OnEachNodeRoutes(t, aLensTakenGoneTakesItsFindingsAndRisksGoneOn)
}

func aLensTakenGoneTakesItsFindingsAndRisksGoneOn(t *testing.T, routes apitest.NodeRoutes) {
	t.Parallel()
	rig := testserver.NewReasoningRig(t)
	rig.Routes = routes
	ctx := context.Background()
	const bobSession = "ses_bob_agent_00001"
	bobToken := testserver.PersonalTokenOwnedBy(t, rig.Database, "bob")
	asToken := func(token, session, method, path string, body map[string]any) *httptest.ResponseRecorder {
		t.Helper()
		body["actor"] = map[string]any{"kind": "session", "id": session}
		return apitest.AgentRequest(t, rig.Handler, method, path, body, token)
	}
	stateAsToken := func(token, session, address, state string) *httptest.ResponseRecorder {
		t.Helper()
		method, path, body := routes.State(rig.Issue, address, state)
		return asToken(token, session, method, path, body)
	}
	premortem := func(name string, response *httptest.ResponseRecorder) issues.LensInvokedForTest {
		t.Helper()
		if response.Code != http.StatusCreated {
			t.Fatalf("%s: status=%d body=%s", name, response.Code, response.Body.String())
		}
		lens := apitest.DecodeBody[issues.LensInvokedForTest](t, response)
		if len(lens.Findings) != 1 {
			t.Fatalf("%s holds %d findings, want 1", name, len(lens.Findings))
		}
		return lens
	}
	risk := func(lens string) issues.RiskWrittenForTest {
		t.Helper()
		response := rig.Post("/risks", map[string]any{
			"lens": lens, "heading": "The cache fills", "early_warning": "Evictions climb", "prevention": "A size bound",
		}, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("alice's risk under %s: status=%d body=%s", lens, response.Code, response.Body.String())
		}
		return apitest.DecodeBody[issues.RiskWrittenForTest](t, response)
	}
	settle := func(address string) {
		t.Helper()
		rig.WriteState(address, graphstore.StateProposed)
		if response := routes.SettleAs(t, rig.Handler, rig.Issue, address, "alice"); response.Code != http.StatusOK {
			t.Fatalf("alice settles %s: status=%d body=%s", address, response.Code, response.Body.String())
		}
	}
	stored := func(kind, id string) string {
		t.Helper()
		node, held, err := graphstore.ReadAnyNode(ctx, rig.Database.Pool, kind, id)
		if err != nil || !held {
			t.Fatalf("read %s %s: held %t, %v", kind, id, held, err)
		}
		return node.State
	}

	lens := premortem("alice's pre-mortem", rig.Post("/lenses", map[string]any{
		"on": rig.Spec, "kind": graphstore.LensKindPreMortem, "findings": []string{"The cache holds stale reads."},
	}, "alice"))
	finding := lens.Findings[0]
	held := risk(lens.Address)
	settle(held.Address)
	requireNodeState(t, rig.Handler, held.Address, graphstore.StateSettled)

	before := apitest.StateTupleCount(t, rig.Database)
	shared := stateAsToken("agent-token", "ses_shared_bearer_01", lens.Address, graphstore.StateGone)
	sharedRefusal := apitest.RequireRefusedNaming(t, "the shared bearer's gone on alice's lens", shared, http.StatusForbidden, apicode.StateNotPermitted.V1Name(), lens.Address)
	if after := apitest.StateTupleCount(t, rig.Database); after != before {
		t.Fatalf("the shared bearer's refused gone moved the state tuples from %d to %d", before, after)
	}
	requireNodeState(t, rig.Handler, lens.Address, graphstore.StateLive)
	requireNodeState(t, rig.Handler, finding.Address, graphstore.StateLive)
	requireNodeState(t, rig.Handler, held.Address, graphstore.StateSettled)

	own := premortem("bob's own pre-mortem", asToken(bobToken, bobSession, http.MethodPost, routes.Under(rig.Issue, "/lenses"), map[string]any{
		"on": rig.Spec, "kind": graphstore.LensKindPreMortem, "findings": []string{"The bill doubles."},
	}))
	before = apitest.StateTupleCount(t, rig.Database)
	refused := stateAsToken(bobToken, bobSession, own.Address, graphstore.StateGone)
	bobsRefusal := apitest.RequireRefusedNaming(t, "bob's gone on his own lens, holding only his own finding", refused, http.StatusForbidden, apicode.StateNotPermitted.V1Name(), own.Address)
	if bobs, sharedBearers := strings.ReplaceAll(bobsRefusal.Error, own.Address, "<lens>"), strings.ReplaceAll(sharedRefusal.Error, lens.Address, "<lens>"); bobs != sharedBearers {
		t.Fatalf("bob's gone on his own lens is refused %q, and the shared bearer's on alice's %q: want one body once the lens is substituted", bobs, sharedBearers)
	}
	if after := apitest.StateTupleCount(t, rig.Database); after != before {
		t.Fatalf("bob's refused gone moved the state tuples from %d to %d", before, after)
	}
	for _, node := range [][2]string{{graphstore.KindLens, own.ID}, {refs.BlockNodeKind, own.Findings[0].ID}} {
		if state := stored(node[0], node[1]); state != graphstore.StateLive {
			t.Fatalf("bob's refused gone on his own lens left %s %s at %s, want live", node[0], node[1], state)
		}
	}
	if moved := stateAsToken(bobToken, bobSession, own.Address, graphstore.StateOvertaken); moved.Code != http.StatusOK {
		t.Fatalf("bob marks his own lens overtaken: status=%d body=%s, want 200", moved.Code, moved.Body.String())
	}
	if state := stored(graphstore.KindLens, own.ID); state != graphstore.StateOvertaken {
		t.Fatalf("bob's own lens reads %s after he marked it overtaken", state)
	}

	hiding := premortem("alice's pre-mortem holding a risk she reserves for herself", rig.Post("/lenses", map[string]any{
		"on": rig.Spec, "kind": graphstore.LensKindPreMortem, "findings": []string{"The index drifts."},
	}, "alice"))
	reserved := rig.Post("/risks", map[string]any{
		"lens": hiding.Address, "heading": "A hidden risk", "early_warning": "Hidden", "prevention": "Hidden",
		"visibility": graphstore.VisibilityAuthor,
	}, "alice")
	if reserved.Code != http.StatusCreated {
		t.Fatalf("alice's risk reserved for her: status=%d body=%s", reserved.Code, reserved.Body.String())
	}
	aliceOwn := apitest.DecodeBody[issues.RiskWrittenForTest](t, reserved)
	if moved := routes.WriteStateAs(t, rig.Handler, rig.Issue, hiding.Address, graphstore.StateGone, "bob"); moved.Code != http.StatusOK {
		t.Fatalf("bob, a person, takes alice's lens gone: status=%d body=%s, want 200", moved.Code, moved.Body.String())
	}
	for _, node := range [][2]string{{graphstore.KindLens, hiding.ID}, {refs.BlockNodeKind, hiding.Findings[0].ID}, {graphstore.KindRisk, aliceOwn.ID}} {
		if state := stored(node[0], node[1]); state != graphstore.StateGone {
			t.Fatalf("bob's gone on alice's lens left %s %s at %s, want gone: the cascade takes a risk he may not see too", node[0], node[1], state)
		}
	}

	written := rig.WriteState(lens.Address, graphstore.StateGone)
	if written.Previous != graphstore.StateLive || written.Node.State != graphstore.StateGone {
		t.Fatalf("alice's gone on her lens answers %+v, want it moved from live to gone", written)
	}
	for _, node := range []struct{ name, kind, id, address string }{
		{"the lens", graphstore.KindLens, lens.ID, lens.Address},
		{"its finding", refs.BlockNodeKind, finding.ID, finding.Address},
		{"its risk", graphstore.KindRisk, held.ID, held.Address},
	} {
		if state := stored(node.kind, node.id); state != graphstore.StateGone {
			t.Fatalf("after alice's gone on the lens %s reads %s by its row, want gone", node.name, state)
		}
		if newest := newestStateTuple(t, rig.Database, node.kind, node.id); newest.ToID != graphstore.StateGone || newest.Who.ID != "alice" || newest.SourceEvent != graphstore.NoEvent {
			t.Fatalf("%s's newest state tuple is %+v, want gone written by alice at no event", node.name, newest)
		}
		if read := apitest.DispatchReferences(t, rig.Handler, node.address, "alice"); read.Code != http.StatusNotFound {
			t.Fatalf("%s read by its own address after its lens is gone: status=%d body=%s, want 404", node.name, read.Code, read.Body.String())
		}
	}
	targets := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, apitest.ReferenceTargetsOf(finding.Address, held.Address), nil, "alice")
	if targets.Code != http.StatusOK {
		t.Fatalf("the reference targets of the finding and the risk: status=%d body=%s", targets.Code, targets.Body.String())
	}
	for index, target := range apitest.DecodeBody[displaymodel.ReferenceTargets](t, targets).Targets {
		if !target.Gone || target.Name != "" {
			t.Fatalf("reference target %d after its lens is gone answers gone=%t name=%q, want gone and naming nothing", index, target.Gone, target.Name)
		}
	}
	if strings.Contains(targets.Body.String(), "stale reads") || strings.Contains(targets.Body.String(), "The cache fills") {
		t.Fatalf("the reference targets of the gone finding and risk answer their words: %s", targets.Body.String())
	}

	before = apitest.StateTupleCount(t, rig.Database)
	for _, asked := range []string{graphstore.StateLive, graphstore.StateProposed, graphstore.StateOvertaken} {
		apitest.RequireGoneRefused(t, asked+" on the gone lens", routes.WriteStateAs(t, rig.Handler, rig.Issue, lens.Address, asked, "alice"), lens.Address)
	}
	apitest.RequireGoneRefused(t, "proposed on the gone risk", routes.WriteStateAs(t, rig.Handler, rig.Issue, held.Address, graphstore.StateProposed, "alice"), held.Address)
	apitest.RequireGoneRefused(t, "the settle of the gone risk",
		routes.SettleAs(t, rig.Handler, rig.Issue, held.Address, "alice"), held.Address)
	if after := apitest.StateTupleCount(t, rig.Database); after != before {
		t.Fatalf("the refused writes on the gone nodes moved the state tuples from %d to %d", before, after)
	}
	lenses, lensTuples := rig.Counts(graphstore.KindLens, graphstore.TuplePartOf)
	apitest.RequireGoneRefused(t, "a finding added to the gone lens",
		rig.Post(apitest.NodePath(lens.Address, "findings"), map[string]any{"text": "One more."}, "alice"), lens.Address)
	apitest.RequireGoneRefused(t, "a risk written under the gone lens", rig.Post("/risks", map[string]any{
		"lens": lens.Address, "heading": "Late", "early_warning": "Late", "prevention": "Late",
	}, "alice"), lens.Address)
	apitest.RequireGoneRefused(t, "a pointer out of the gone lens", rig.Post(apitest.NodePath(lens.Address, "pointers"), map[string]any{
		"kind": graphstore.TupleTriggeredBy, "action": "append", "to": own.Address,
	}, "alice"), lens.Address)
	apitest.RequireGoneRefused(t, "a lens invoked on the gone risk",
		rig.Post("/lenses", map[string]any{"on": held.Address, "kind": "trade-off"}, "alice"), held.Address)
	apitest.RequireRefusedNaming(t, "a lens triggered by the gone lens", rig.Post("/lenses", map[string]any{
		"on": rig.Spec, "kind": "trade-off", "triggered_by": lens.Address,
	}, "alice"), http.StatusNotFound, "NOT_FOUND")
	if nodes, tuples := rig.Counts(graphstore.KindLens, graphstore.TuplePartOf); nodes != lenses || tuples != lensTuples {
		t.Fatalf("the refused writes on the gone nodes moved the lenses from %d to %d and the part_of tuples from %d to %d",
			lenses, nodes, lensTuples, tuples)
	}
	if state := stored(graphstore.KindLens, lens.ID); state != graphstore.StateGone {
		t.Fatalf("the lens reads %s after the refused writes, want gone", state)
	}

	hidden := rig.Invoke(rig.Spec, "trade-off", "alice", map[string]any{"visibility": graphstore.VisibilityAuthor})
	rig.WriteState(hidden.Address, graphstore.StateGone)
	nobody := graphstore.KindLens + "/" + uuid.NewString()
	apitest.RequireNobodysAnswer(t, "bob's write on alice's gone hidden lens",
		routes.WriteStateAs(t, rig.Handler, rig.Issue, graphstore.KindLens+"/"+hidden.ID, graphstore.StateLive, "bob"),
		routes.WriteStateAs(t, rig.Handler, rig.Issue, nobody, graphstore.StateLive, "bob"),
		graphstore.KindLens+"/"+hidden.ID, nobody)
}

const threeRequirements = ":::requirement{#r1}\nThe cache holds every read for a minute.\n:::\n\n" +
	":::requirement{#r2}\nA write evicts what it changed.\n:::\n\n" +
	":::requirement{#r3}\nThe cache is shared by every pod.\n:::\n"

// If this test fails because it is brittle, delete it.
func TestTheReadsAnswerEachNodeStateAndCountNoProposedNodeAsSettled(t *testing.T) {
	t.Parallel()
	apitest.OnEachNodeRoutes(t, theReadsAnswerEachNodeStateAndCountNoProposedNodeAsSettledOn)
}

func theReadsAnswerEachNodeStateAndCountNoProposedNodeAsSettledOn(t *testing.T, routes apitest.NodeRoutes) {
	t.Parallel()
	handler, _ := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "PRP", "Proposed requirements", threeRequirements)
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "plan.md", "The plan holds no task yet.\n")
	spec := "dispatch://" + issue.Key + "/spec"
	r1, r2, r3 := refs.BlockRef(spec, "r1"), refs.BlockRef(spec, "r2"), refs.BlockRef(spec, "r3")

	write := func(address, state string) {
		t.Helper()
		if response := routes.WriteStateAs(t, handler, issue.Key, address, state, "alice"); response.Code != http.StatusOK {
			t.Fatalf("write %s on %s: status=%d body=%s", state, address, response.Code, response.Body.String())
		}
	}
	settle := func(address string) {
		t.Helper()
		response := routes.SettleAs(t, handler, issue.Key, address, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("settle %s: status=%d body=%s", address, response.Code, response.Body.String())
		}
		if settled := apitest.DecodeBody[issues.NodeStateWrittenForTest](t, response); settled.Node.State != graphstore.StateSettled || settled.Previous != graphstore.StateProposed {
			t.Fatalf("the settle of %s answers %+v, want settled from proposed", address, settled)
		}
	}
	write(r1, graphstore.StateProposed)
	write(r2, graphstore.StateProposed)
	settle(r2)
	write(r3, graphstore.StateOvertaken)

	for address, want := range map[string]string{r1: graphstore.StateProposed, r2: graphstore.StateSettled, r3: graphstore.StateOvertaken} {
		requireNodeState(t, handler, address, want)
	}

	requireCounted := func(when string, counted []string, proposed string) {
		t.Helper()
		coverage := apitest.ReadCoverage(t, handler, issue.Key)
		if !coverage.HasPlan {
			t.Fatalf("%s: the coverage read holds no plan, so the no-plan-task gap is never raised: %+v", when, coverage)
		}
		if got := apitest.RequirementOf(t, coverage, proposed); len(got.Gaps) != 0 || got.State != graphstore.StateProposed {
			t.Errorf("%s: the coverage read raises %q for the proposed requirement %s (state %q), want no gap", when, got.Gaps, proposed, got.State)
		}
		for _, gap := range coverage.Gaps {
			if strings.HasPrefix(gap, proposed+" ") {
				t.Errorf("%s: the coverage read's gaps hold %q for the proposed requirement %s", when, gap, proposed)
			}
		}
		for _, blockID := range counted {
			got := apitest.RequirementOf(t, coverage, blockID)
			if want := []string{documentkit.NoCheckReasonForTest, documentkit.NoPlanTaskReasonForTest}; !slices.Equal(got.Gaps, want) {
				t.Errorf("%s: the coverage read raises %q for %s (state %q), want %q", when, got.Gaps, blockID, got.State, want)
			}
			for _, reason := range []string{documentkit.NoCheckReasonForTest, documentkit.NoPlanTaskReasonForTest} {
				if !slices.Contains(coverage.Gaps, blockID+" "+reason) {
					t.Errorf("%s: the coverage read's gaps %q lack %q", when, coverage.Gaps, blockID+" "+reason)
				}
			}
		}
		answer := apitest.RequestSpecApproval(t, handler, issue.PrimaryArtifactID)
		for _, gap := range answer.Coverage {
			if strings.HasPrefix(gap, proposed+" ") {
				t.Errorf("%s: the approval request's answer lists %q for the proposed requirement %s", when, gap, proposed)
			}
		}
		for _, blockID := range counted {
			if !slices.Contains(answer.Coverage, documents.NoCheckGapForTest(blockID)) {
				t.Errorf("%s: the approval request's answer %q lacks %q", when, answer.Coverage, documents.NoCheckGapForTest(blockID))
			}
		}
	}

	if got := testserver.ProposedRefs(proposedRead(t, routes, handler, issue.Key)); !slices.Equal(got, []string{r1}) {
		t.Fatalf("the proposed read answers %v, want %s alone", got, r1)
	}
	requireCounted("before the settle", []string{"r2"}, "r1")

	settle(r1)
	requireNodeState(t, handler, r1, graphstore.StateSettled)
	if got := proposedRead(t, routes, handler, issue.Key); len(got) != 0 {
		t.Fatalf("the proposed read answers %v after the settle, want none", testserver.ProposedRefs(got))
	}
	coverage := apitest.ReadCoverage(t, handler, issue.Key)
	for _, blockID := range []string{"r1", "r2"} {
		if got := apitest.RequirementOf(t, coverage, blockID); !slices.Equal(got.Gaps, []string{documentkit.NoCheckReasonForTest, documentkit.NoPlanTaskReasonForTest}) || got.State != graphstore.StateSettled {
			t.Errorf("after the settle the coverage read answers %s at %q with %q, want settled with both gaps", blockID, got.State, got.Gaps)
		}
	}
	answer := apitest.RequestSpecApproval(t, handler, issue.PrimaryArtifactID)
	for _, blockID := range []string{"r1", "r2"} {
		if !slices.Contains(answer.Coverage, documents.NoCheckGapForTest(blockID)) {
			t.Errorf("after the settle the approval request's answer %q lacks %q", answer.Coverage, documents.NoCheckGapForTest(blockID))
		}
	}

	verification := apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", apitest.CheckServing("k2", r2))
	planned := apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "plan.md", apitest.PlanTaskServing("t2", r2))
	check := refs.BlockRef("dispatch://"+issue.Key+"/artifact/"+verification.Artifact.Slug, "k2")
	task := refs.BlockRef("dispatch://"+issue.Key+"/artifact/"+planned.Artifact.Slug, "t2")
	requireServed := func(when string, served int, gaps []string) {
		t.Helper()
		got := apitest.RequirementOf(t, apitest.ReadCoverage(t, handler, issue.Key), "r2")
		if got.Checks != served || got.PlanTasks != served || !slices.Equal(got.Gaps, gaps) {
			t.Errorf("%s the coverage read answers r2 with %d checks, %d plan tasks and the gaps %q, want %d of each and %q",
				when, got.Checks, got.PlanTasks, got.Gaps, served, gaps)
		}
	}
	write(check, graphstore.StateProposed)
	write(task, graphstore.StateProposed)
	requireServed("with its check and its plan task proposed,", 0, []string{documentkit.NoCheckReasonForTest, documentkit.NoPlanTaskReasonForTest})
	if answer := apitest.RequestSpecApproval(t, handler, issue.PrimaryArtifactID); !slices.Contains(answer.Coverage, documents.NoCheckGapForTest("r2")) {
		t.Errorf("with r2's check proposed the approval request's answer %q lacks %q", answer.Coverage, documents.NoCheckGapForTest("r2"))
	}
	settle(check)
	settle(task)
	requireServed("with its check and its plan task settled,", 1, []string{})
	if answer := apitest.RequestSpecApproval(t, handler, issue.PrimaryArtifactID); slices.Contains(answer.Coverage, documents.NoCheckGapForTest("r2")) {
		t.Errorf("with r2's check settled the approval request's answer %q still names %q", answer.Coverage, documents.NoCheckGapForTest("r2"))
	}

	edited := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/edits", map[string]any{
		"ops":     []map[string]string{{"op": "replace", "find": "The cache is shared by every pod.", "with": "Each pod keeps a cache of its own."}},
		"summary": "Rewrite the overtaken requirement",
	}, "alice")
	if edited.Code != http.StatusOK {
		t.Fatalf("rewrite r3: status=%d body=%s", edited.Code, edited.Body.String())
	}
	reread := apitest.DecodeBody[model.GraphReferences](t, apitest.DispatchReferences(t, handler, r3, "alice"))
	if !strings.Contains(reread.Node.Text, "Each pod keeps a cache of its own.") {
		t.Fatalf("r3 reads %q after the new version, want its new text", reread.Node.Text)
	}
	if reread.Node.State != graphstore.StateOvertaken {
		t.Fatalf("r3 reads %q after a new version changed its text, want overtaken", reread.Node.State)
	}
}

func TestAStateWriteKeepsTheCauseOfTheBlockItMoves(t *testing.T) {
	t.Parallel()
	apitest.OnEachNodeRoutes(t, aStateWriteKeepsTheCauseOfTheBlockItMovesOn)
}

func aStateWriteKeepsTheCauseOfTheBlockItMovesOn(t *testing.T, routes apitest.NodeRoutes) {
	t.Parallel()
	rig := testserver.NewReasoningRig(t)
	rig.Routes = routes
	ctx := context.Background()
	cause := func() int64 {
		t.Helper()
		var event int64
		if err := rig.Database.Pool.QueryRow(ctx, `select source_event from graph_nodes where kind = $1 and id = $2`,
			refs.BlockNodeKind, rig.RequirementNode).Scan(&event); err != nil {
			t.Fatalf("read the cause of the requirement's row: %v", err)
		}
		return event
	}
	caused := cause()
	if caused == graphstore.NoEvent {
		t.Fatalf("the requirement's row is at the sentinel before any write of its state, so a cause kept reads as one lost")
	}

	moves := []string{graphstore.StateProposed, graphstore.StateLive, graphstore.StateProposed}
	for _, state := range moves {
		rig.WriteState(rig.Requirement, state)
		if got := cause(); got != caused {
			t.Fatalf("after the write of %s the requirement's row is caused by event %d, want %d, the event that caused it", state, got, caused)
		}
	}
	history := apitest.StateHistoryOfNode(t, rig.Database, refs.BlockNodeKind, rig.RequirementNode)
	if len(history) != 1+len(moves) {
		t.Fatalf("the requirement holds %d state tuples %+v, want the one its first write stated and one for each of %v", len(history), history, moves)
	}
	for index, state := range moves {
		if tuple := history[1+index]; tuple.ToID != state || tuple.SourceEvent != graphstore.NoEvent || tuple.Who.ID != "alice" {
			t.Errorf("state tuple %d of the requirement is %+v, want %s written by alice at no event", 1+index, tuple, state)
		}
	}

	var specID string
	if err := rig.Database.Pool.QueryRow(ctx, `select id::text from artifacts where issue_key = $1 and is_primary`, rig.Issue).Scan(&specID); err != nil {
		t.Fatalf("read the spec's id: %v", err)
	}
	edited := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/artifacts/"+specID+"/edits", map[string]any{
		"ops":     []map[string]string{{"op": "replace", "find": "An opening paragraph.", "with": "A rewritten opening paragraph."}},
		"summary": "Rewrite the opening paragraph",
	}, "alice")
	if edited.Code != http.StatusOK {
		t.Fatalf("rewrite the opening paragraph: status=%d body=%s", edited.Code, edited.Body.String())
	}
	var indexed bool
	if err := rig.Database.Pool.QueryRow(ctx, `
		select exists (select 1 from document_blocks where artifact_id = $1::uuid and excerpt like '%rewritten opening%')
	`, specID).Scan(&indexed); err != nil || !indexed {
		t.Fatalf("the block index holds no block of the rewritten paragraph (%v), so no index pass of the new version ran", err)
	}
	if got := cause(); got != caused {
		t.Fatalf("after a version that rewrote another block the requirement's row is caused by event %d, want %d", got, caused)
	}
	requireNodeState(t, rig.Handler, rig.Requirement, graphstore.StateProposed)
}

// If this test fails because it is brittle, delete it.
func TestTheStateRouteRefusesABlockOfACommentInWordsThatAreTrue(t *testing.T) {
	t.Parallel()
	apitest.OnEachNodeRoutes(t, theStateRouteRefusesABlockOfACommentInWordsThatAreTrueOn)
}

func theStateRouteRefusesABlockOfACommentInWordsThatAreTrueOn(t *testing.T, routes apitest.NodeRoutes) {
	t.Parallel()
	rig := testserver.NewReasoningRig(t)
	rig.Routes = routes
	ctx := context.Background()
	comment := apitest.CreateThreadComment(t, rig.Handler, rig.Issue, map[string]any{"body": "The first remark.\n\nThe second remark."}, "alice")
	node := "comment/" + comment.ID + "#b1"
	block := "dispatch://" + rig.Issue + "/comment/" + comment.ID + "#b-b1"
	stored := func() (rows, tuples int) {
		t.Helper()
		if err := rig.Database.Pool.QueryRow(ctx, `
			select (select count(*) from graph_nodes where id = $1), (select count(*) from graph_tuples where from_id = $1)
		`, node).Scan(&rows, &tuples); err != nil {
			t.Fatalf("count the rows and the tuples of the comment's block: %v", err)
		}
		return rows, tuples
	}
	rows, tuples := stored()
	if rows != 0 {
		t.Fatalf("the store holds %d rows of the comment's block %s, so the route has a node to write and this refusal is no longer true", rows, node)
	}

	for _, state := range []string{graphstore.StateProposed, graphstore.StateOvertaken, graphstore.StateLive} {
		apitest.RequireRefusedNaming(t, state+" on the comment's block", routes.WriteStateAs(t, rig.Handler, rig.Issue, block, state, "alice"),
			http.StatusConflict, apicode.NodeStateNotWritable.V1Name(), refs.BlockNodeKind, block, graphstore.StateLive, state, graphstore.KindComment)
	}
	if afterRows, afterTuples := stored(); afterRows != rows || afterTuples != tuples {
		t.Fatalf("the refused writes moved the comment's block from %d rows and %d tuples to %d and %d", rows, tuples, afterRows, afterTuples)
	}
	requireNodeState(t, rig.Handler, block, graphstore.StateLive)
	apitest.RequireRefusedNaming(t, "the settle of the comment's block",
		routes.SettleAs(t, rig.Handler, rig.Issue, block, "alice"),
		http.StatusConflict, apicode.NodeNotProposed.V1Name(), refs.BlockNodeKind, block, graphstore.StateLive)
}

// If this test fails because it is brittle, delete it.
func TestTheProposedReadTakesTheProposedIndex(t *testing.T) {
	t.Parallel()
	_, database := testserver.NewTestHandlerWithStore(t)
	plan := apitest.PlanWithoutSeqScans(t, database, issues.IssueProposedQueryForTest, "PRP-1", refs.VisibilityArg(model.Actor{Kind: "user", ID: "alice"}),
		access.VisibilityArgument(*model.ServerViewer))
	if explaintest.SeqScansRelation(t, plan, "graph_nodes") {
		t.Fatalf("the proposed read scans graph_nodes:\n%s", plan)
	}
	if !apitest.PlanReadsIndex(t, plan, "graph_nodes_proposed") {
		t.Fatalf("the proposed read does not read graph_nodes_proposed:\n%s", plan)
	}
}
