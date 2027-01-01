//go:build testhooks

package graph_test

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues/issuekit"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
)

// If this test fails because it is brittle, delete it.
func TestTheReferencesReadAnswersEachNewKindAtItsAddress(t *testing.T) {
	t.Parallel()
	rig := testserver.NewReasoningRig(t)
	created := func(name string, response *httptest.ResponseRecorder) *httptest.ResponseRecorder {
		t.Helper()
		if response.Code != http.StatusCreated {
			t.Fatalf("%s: status=%d body=%s", name, response.Code, response.Body.String())
		}
		return response
	}

	lens := rig.Invoke(rig.Spec, "trade-off", "alice", map[string]any{"findings": []string{"A second region doubles the cost."}})
	finding := lens.Findings[0]
	hiddenFinding := apitest.DecodeBody[issues.LensFindingForTest](t, created("add alice's own finding", rig.Post(apitest.NodePath("lens/"+lens.ID, "findings"),
		map[string]any{"text": "A note she keeps.", "visibility": graphstore.VisibilityAuthor}, "alice")))
	if hiddenFinding.Visibility != graphstore.VisibilityAuthor {
		t.Fatalf("alice's own finding answers visibility %q, want author", hiddenFinding.Visibility)
	}
	premortem := rig.Invoke(rig.Requirement, graphstore.LensKindPreMortem, "alice", nil)
	risk := apitest.DecodeBody[issues.RiskWrittenForTest](t, created("write a risk", rig.Post("/risks", map[string]any{
		"lens": premortem.Address, "heading": "The migration locks the table.", "early_warning": "Writes queue.", "prevention": "Build the index concurrently.",
	}, "alice")))
	hiddenRisk := apitest.DecodeBody[issues.RiskWrittenForTest](t, created("write alice's own risk", rig.Post("/risks", map[string]any{
		"lens": premortem.Address, "heading": "She doubts the rollback.", "early_warning": "None yet.", "prevention": "Rehearse it.",
		"visibility": graphstore.VisibilityAuthor,
	}, "alice")))
	constraint := apitest.DecodeBody[issues.ConstraintReadForTest](t, created("write a constraint", rig.Post("/constraints",
		map[string]any{"standard": "RFC 9110", "reference": "section 9.2.2"}, "alice")))
	hiddenConstraint := apitest.DecodeBody[issues.ConstraintReadForTest](t, created("write alice's own constraint", rig.Post("/constraints",
		map[string]any{"standard": "A rule she keeps", "reference": "her notes", "visibility": graphstore.VisibilityAuthor}, "alice")))
	if pointed := rig.Post(apitest.NodePath(rig.RequirementNode, "pointers"), map[string]any{
		"kind": graphstore.TupleConstrainedBy, "action": issuekit.PointerAppendForTest, "to": constraint.Address,
	}, "alice"); pointed.Code != http.StatusOK {
		t.Fatalf("point the requirement at the constraint: status=%d body=%s", pointed.Code, pointed.Body.String())
	}
	onFinding := rig.Invoke(finding.Address, "botec", "alice", nil)
	onRisk := rig.Invoke(risk.Address, "botec", "alice", nil)
	hiddenLens := rig.Invoke(finding.Address, "botec", "alice", map[string]any{"visibility": graphstore.VisibilityAuthor})
	const tradeOff = "dispatch://lens_kind/trade-off"
	alice := "person/alice"

	for _, read := range []struct {
		name, address, kind, visibility string
		to, from                        []string
	}{
		{
			name: "the lens", address: lens.Address, kind: graphstore.KindLens, visibility: graphstore.VisibilityProject,
			to: []string{"in part_of " + finding.Address, "in part_of " + hiddenFinding.Address},
			from: []string{
				"out authored_by " + alice, "out has_kind " + tradeOff, "out part_of " + rig.Spec,
			},
		},
		{
			name: "the finding", address: finding.Address, kind: graphstore.KindLensBlock, visibility: graphstore.VisibilityProject,
			to:   []string{"in part_of " + onFinding.Address, "in part_of " + hiddenLens.Address},
			from: []string{"out authored_by " + alice, "out part_of " + lens.Address},
		},
		{
			name: "alice's own finding", address: hiddenFinding.Address, kind: graphstore.KindLensBlock, visibility: graphstore.VisibilityAuthor,
			to:   []string{},
			from: []string{"out authored_by " + alice, "out part_of " + lens.Address},
		},
		{
			name: "the lens on the finding", address: onFinding.Address, kind: graphstore.KindLens, visibility: graphstore.VisibilityProject,
			to:   []string{},
			from: []string{"out authored_by " + alice, "out has_kind dispatch://lens_kind/botec", "out part_of " + finding.Address},
		},
		{
			name: "the risk", address: risk.Address, kind: graphstore.KindRisk, visibility: graphstore.VisibilityProject,
			to:   []string{"in part_of " + onRisk.Address},
			from: []string{"out authored_by " + alice, "out part_of " + premortem.Address},
		},
		{
			name: "the constraint", address: constraint.Address, kind: graphstore.KindConstraint, visibility: graphstore.VisibilityProject,
			to:   []string{"in constrained_by " + rig.Requirement},
			from: []string{"out authored_by " + alice, "out part_of dispatch://" + rig.Issue},
		},
	} {
		for _, direction := range []struct {
			name string
			want []string
		}{{"to", read.to}, {"from", read.from}} {
			response := apitest.ReferencesAt(t, rig.Handler, direction.name, read.address, "alice")
			t.Logf("alice's ?%s=%s: status=%d body=%s", direction.name, read.address, response.Code, response.Body.String())
			if response.Code != http.StatusOK {
				t.Errorf("alice's ?%s= of %s answers %d %s, want 200", direction.name, read.name, response.Code, response.Body.String())
				continue
			}
			answer := apitest.DecodeBody[model.GraphReferences](t, response)
			if answer.Node.Kind != read.kind || answer.Node.Ref != read.address || answer.Node.Visibility != read.visibility ||
				answer.Node.State != graphstore.StateLive {
				t.Errorf("alice's ?%s= of %s answers the node %+v, want kind %s at %s, live at %s",
					direction.name, read.name, answer.Node, read.kind, read.address, read.visibility)
			}
			if got, want := apitest.EdgeEnds(answer.Edges), slices.Sorted(slices.Values(direction.want)); !slices.Equal(got, want) {
				t.Errorf("alice's ?%s= of %s answers the edges %v, want %v", direction.name, read.name, got, want)
			}
		}
	}

	kindRead := apitest.ReferencesAt(t, rig.Handler, "to", tradeOff, "alice")
	t.Logf("alice's ?to=%s: status=%d body=%s", tradeOff, kindRead.Code, kindRead.Body.String())
	if kindRead.Code != http.StatusOK {
		t.Fatalf("alice's ?to= of the lens kind answers %d %s, want 200", kindRead.Code, kindRead.Body.String())
	}
	kindAnswer := apitest.DecodeBody[model.GraphReferences](t, kindRead)
	if kindAnswer.Node.Kind != graphstore.KindLensKind || kindAnswer.Node.Ref != tradeOff || kindAnswer.Node.Visibility != graphstore.VisibilityProject {
		t.Errorf("the lens kind answers the node %+v, want a project lens_kind at %s", kindAnswer.Node, tradeOff)
	}
	if got := apitest.EdgeEnds(kindAnswer.Edges); !slices.Contains(got, "in has_kind "+lens.Address) {
		t.Errorf("the lens kind answers the edges %v, want the has_kind of %s among them", got, lens.Address)
	}
	kindFrom := apitest.ReferencesAt(t, rig.Handler, "from", tradeOff, "alice")
	t.Logf("alice's ?from=%s: status=%d body=%s", tradeOff, kindFrom.Code, kindFrom.Body.String())
	if kindFrom.Code != http.StatusOK {
		t.Errorf("alice's ?from= of the lens kind answers %d %s, want 200", kindFrom.Code, kindFrom.Body.String())
	} else if node := apitest.DecodeBody[model.GraphReferences](t, kindFrom).Node; node.Kind != graphstore.KindLensKind || node.Ref != tradeOff {
		t.Errorf("alice's ?from= of the lens kind answers the node %+v", node)
	}

	bobsLens := apitest.ReferencesAt(t, rig.Handler, "to", lens.Address, "bob")
	if bobsLens.Code != http.StatusOK {
		t.Fatalf("bob's ?to= of the lens answers %d %s", bobsLens.Code, bobsLens.Body.String())
	}
	if got, want := apitest.EdgeEnds(apitest.DecodeBody[model.GraphReferences](t, bobsLens).Edges), []string{"in part_of " + finding.Address}; !slices.Equal(got, want) {
		t.Errorf("bob's ?to= of the lens answers the edges %v, want %v", got, want)
	}
	bobsPremortem := apitest.ReferencesAt(t, rig.Handler, "to", premortem.Address, "bob")
	if got := apitest.EdgeEnds(apitest.DecodeBody[model.GraphReferences](t, bobsPremortem).Edges); !slices.Equal(got, []string{"in part_of " + risk.Address}) {
		t.Errorf("bob's ?to= of the pre-mortem answers the edges %v, want the project risk alone", got)
	}
	bobsFinding := apitest.ReferencesAt(t, rig.Handler, "to", finding.Address, "bob")
	if bobsFinding.Code != http.StatusOK {
		t.Fatalf("bob's ?to= of the project finding answers %d %s, want 200", bobsFinding.Code, bobsFinding.Body.String())
	}
	if got, want := apitest.EdgeEnds(apitest.DecodeBody[model.GraphReferences](t, bobsFinding).Edges), []string{"in part_of " + onFinding.Address}; !slices.Equal(got, want) {
		t.Errorf("bob's ?to= of the project finding answers the edges %v, want %v", got, want)
	}
	if bobsFrom := apitest.ReferencesAt(t, rig.Handler, "from", finding.Address, "bob"); bobsFrom.Code != http.StatusOK {
		t.Errorf("bob's ?from= of the project finding answers %d %s, want 200", bobsFrom.Code, bobsFrom.Body.String())
	}

	if got := rig.Current(graphstore.KindLens, onFinding.ID, graphstore.TuplePartOf); !slices.Equal(got, []string{graphstore.KindLensBlock + "/" + finding.ID}) {
		t.Errorf("the lens on the finding stands on %v, want the finding as a lens_block", got)
	}
	for login, want := range map[string][]string{"alice": {onFinding.Address, hiddenLens.Address}, "bob": {onFinding.Address}} {
		counts, err := refs.BacklinkCounts(t.Context(), rig.Database.Pool, model.Actor{Kind: "user", ID: login},
			graphstore.KindLensBlock, []string{finding.ID}, nil)
		if err != nil {
			t.Fatalf("count the finding's backlinks as %s: %v", login, err)
		}
		listed := apitest.EdgeEnds(apitest.DecodeBody[model.GraphReferences](t, apitest.ReferencesAt(t, rig.Handler, "to", finding.Address, login)).Edges)
		if counts[finding.ID] != len(want) || len(listed) != len(want) {
			t.Errorf("%s counts %d backlinks of the finding and lists %v, want the lenses %v", login, counts[finding.ID], listed, want)
		}
		if got, wanted := slices.Sorted(slices.Values(testserver.ReadAddresses(rig.Lenses(finding.Address, login).Lenses))), slices.Sorted(slices.Values(want)); !slices.Equal(got, wanted) {
			t.Errorf("%s's lens read of the finding answers %v, want %v", login, got, wanted)
		}
	}
	risks, preventions := rig.Counts(graphstore.KindRisk, graphstore.TuplePreventedBy)
	apitest.RequireRefusedNaming(t, "a prevented_by at the finding", rig.Post(apitest.NodePath("risk/"+risk.ID, "pointers"), map[string]any{
		"kind": graphstore.TuplePreventedBy, "action": issuekit.PointerAppendForTest, "to": finding.Address,
	}, "alice"), http.StatusBadRequest, "INVALID_POINTER", graphstore.TuplePreventedBy, graphstore.KindRisk, graphstore.KindLensBlock)
	apitest.RequireRefusedNaming(t, "a risk under the finding", rig.Post("/risks", map[string]any{
		"lens": finding.Address, "heading": "No lens.", "early_warning": "None.", "prevention": "None.",
	}, "alice"), http.StatusBadRequest, "INVALID_POINTER", graphstore.TuplePartOf, graphstore.KindRisk, graphstore.KindLensBlock)
	if afterRisks, afterPreventions := rig.Counts(graphstore.KindRisk, graphstore.TuplePreventedBy); afterRisks != risks || afterPreventions != preventions {
		t.Errorf("the store holds %d risks and %d prevented_by tuples after the refusals, and held %d and %d before",
			afterRisks, afterPreventions, risks, preventions)
	}

	nobodysBlock := uuid.NewString()
	for _, hidden := range []struct{ name, address, id, nobodys, nobodysID string }{
		{
			name: "alice's own finding", address: hiddenFinding.Address, id: hiddenFinding.BlockID,
			nobodys: lens.Address + "#b-" + nobodysBlock, nobodysID: nobodysBlock,
		},
		{name: "alice's own lens", address: hiddenLens.Address, id: hiddenLens.ID},
		{name: "alice's own risk", address: hiddenRisk.Address, id: hiddenRisk.ID},
		{name: "alice's own constraint", address: hiddenConstraint.Address, id: hiddenConstraint.ID},
	} {
		if hidden.nobodys == "" {
			hidden.nobodysID = uuid.NewString()
			hidden.nobodys = strings.ReplaceAll(hidden.address, hidden.id, hidden.nobodysID)
		}
		for _, direction := range []string{"to", "from"} {
			apitest.RequireNobodysAnswer(t, "bob's ?"+direction+"= of "+hidden.name,
				apitest.ReferencesAt(t, rig.Handler, direction, hidden.address, "bob"),
				apitest.ReferencesAt(t, rig.Handler, direction, hidden.nobodys, "bob"), hidden.id, hidden.nobodysID)
		}
	}

	for _, address := range []string{
		"dispatch://lens/" + uuid.NewString(),
		"dispatch://lens/" + uuid.NewString() + "#b-" + uuid.NewString(),
		lens.Address + "#b-" + uuid.NewString(),
		"dispatch://risk/" + uuid.NewString(),
		"dispatch://constraint/" + uuid.NewString(),
		"dispatch://lens_kind/no-such-kind",
	} {
		for _, direction := range []string{"to", "from"} {
			if response := apitest.ReferencesAt(t, rig.Handler, direction, address, "alice"); response.Code != http.StatusNotFound {
				t.Errorf("alice's ?%s=%s answers %d %s, want 404", direction, address, response.Code, response.Body.String())
			}
		}
	}
}
