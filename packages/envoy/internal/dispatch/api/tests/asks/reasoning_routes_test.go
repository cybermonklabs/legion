//go:build testhooks

package asks_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"

	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore/graphstoretest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// If this test fails because it is brittle, delete it.
func TestTheReasoningRoutesWriteEachNodeAndAnswerItsShape(t *testing.T) {
	t.Parallel()
	apitest.OnEachNodeRoutes(t, theReasoningRoutesWriteEachNodeAndAnswerItsShapeOn)
}

func theReasoningRoutesWriteEachNodeAndAnswerItsShapeOn(t *testing.T, routes apitest.NodeRoutes) {
	t.Parallel()
	rig := testserver.NewReasoningRig(t)
	rig.Routes = routes

	lens := rig.Invoke(rig.Spec, "trade-off", "alice", map[string]any{
		"verdict": "Keep one region.", "findings": []string{"A second region doubles the cost.", "Failover takes minutes."},
	})
	t.Logf("the lens: %+v", lens)
	if lens.Address != "dispatch://lens/"+lens.ID || lens.Kind != "trade-off" || lens.On != rig.Spec ||
		lens.Verdict == nil || *lens.Verdict != "Keep one region." || lens.TriggeredBy != nil {
		t.Fatalf("the lens answers %+v", lens)
	}
	if lens.Author == nil || lens.Author.Kind != graphstore.KindPerson || lens.Author.ID != "alice" ||
		lens.State != graphstore.StateLive || lens.Visibility != graphstore.VisibilityProject {
		t.Fatalf("the lens answers author %+v, state %q and visibility %q", lens.Author, lens.State, lens.Visibility)
	}
	if len(lens.Findings) != 2 {
		t.Fatalf("the lens answers %d findings, want 2", len(lens.Findings))
	}
	for index, finding := range lens.Findings {
		if _, err := uuid.Parse(finding.BlockID); err != nil {
			t.Errorf("finding %d's block id %q is no random block id: %v", index, finding.BlockID, err)
		}
		if finding.Address != lens.Address+"#b-"+finding.BlockID || finding.ID != "lens/"+lens.ID+"#"+finding.BlockID ||
			finding.Lens != lens.Address || finding.Visibility != graphstore.VisibilityProject {
			t.Errorf("finding %d answers %+v", index, finding)
		}
	}
	if got := rig.Current(graphstore.KindLens, lens.ID, graphstore.TupleHasKind); !slices.Equal(got, []string{"lens_kind/trade-off"}) {
		t.Errorf("the lens holds has_kind %v, want lens_kind/trade-off", got)
	}
	if got := rig.Current(graphstore.KindLens, lens.ID, graphstore.TuplePartOf); !slices.Equal(got, []string{"artifact/" + rig.Issue + "/spec"}) {
		t.Errorf("the lens stands on %v, want the spec by its ref_key", got)
	}
	ranked, err := apitest.ReadStrings(context.Background(), rig.Database.Pool, `
		select from_id from graph_tuples where kind = $1 and to_kind = $2 and to_id = $3 and from_kind = 'block' order by seq
	`, graphstore.TuplePartOf, graphstore.KindLens, lens.ID)
	if err != nil {
		t.Fatalf("read the findings' part_of tuples: %v", err)
	}
	if want := []string{lens.Findings[0].ID, lens.Findings[1].ID}; !slices.Equal(ranked, want) {
		t.Errorf("the findings rank %v, want %v", ranked, want)
	}

	added := rig.Post(apitest.NodePath("lens/"+lens.ID, "findings"), map[string]any{"text": "The bill doubles too."}, "alice")
	if added.Code != http.StatusCreated {
		t.Fatalf("add a finding: status=%d body=%s", added.Code, added.Body.String())
	}
	finding := apitest.DecodeBody[issues.LensFindingForTest](t, added)
	if finding.Lens != lens.Address || finding.Text != "The bill doubles too." || finding.Visibility != graphstore.VisibilityProject ||
		finding.Author == nil || finding.Author.ID != "alice" || !strings.HasPrefix(finding.Address, lens.Address+"#b-") {
		t.Fatalf("the added finding answers %+v", finding)
	}
	if again := rig.Post(apitest.NodePath(lens.Address, "findings"), map[string]any{"text": "And the on-call load."}, "alice"); again.Code != http.StatusCreated {
		t.Fatalf("add a finding by the lens's address: status=%d body=%s", again.Code, again.Body.String())
	}

	premortem := rig.Invoke(rig.Requirement, graphstore.LensKindPreMortem, "alice", nil)
	risked := rig.Post("/risks", map[string]any{
		"lens": premortem.Address, "heading": "The migration locks the table.",
		"early_warning": "Writes queue.", "prevention": "Build the index concurrently.", "prevented_by": rig.Check,
	}, "alice")
	if risked.Code != http.StatusCreated {
		t.Fatalf("write a risk: status=%d body=%s", risked.Code, risked.Body.String())
	}
	risk := apitest.DecodeBody[issues.RiskWrittenForTest](t, risked)
	if risk.Address != "dispatch://risk/"+risk.ID || risk.Lens != premortem.Address || risk.Heading != "The migration locks the table." ||
		risk.EarlyWarning != "Writes queue." || risk.Prevention != "Build the index concurrently." ||
		!slices.Equal(risk.PreventedBy, []string{rig.Check}) || risk.Visibility != graphstore.VisibilityProject {
		t.Fatalf("the risk answers %+v", risk)
	}
	node, found, err := graphstore.ReadNode[graphstore.RiskAttributes](context.Background(), rig.Database.Pool, graphstore.KindRisk, risk.ID)
	if err != nil || !found || node.Attributes.(graphstore.RiskAttributes).EarlyWarning != "Writes queue." ||
		node.Attributes.(graphstore.RiskAttributes).Prevention != "Build the index concurrently." {
		t.Fatalf("the risk's row is %+v (found %t, %v), want its early warning and prevention", node, found, err)
	}

	written := rig.Post("/constraints", map[string]any{"standard": "RFC 9110", "reference": "section 9.2.2"}, "alice")
	if written.Code != http.StatusCreated {
		t.Fatalf("write a constraint: status=%d body=%s", written.Code, written.Body.String())
	}
	constraint := apitest.DecodeBody[issues.ConstraintReadForTest](t, written)
	if constraint.Address != "dispatch://constraint/"+constraint.ID || constraint.Standard == nil || *constraint.Standard != "RFC 9110" ||
		constraint.Reference == nil || *constraint.Reference != "section 9.2.2" || constraint.Measurement != nil ||
		constraint.Author == nil || constraint.Author.ID != "alice" {
		t.Fatalf("the constraint answers %+v", constraint)
	}
	pointed := rig.Post(apitest.NodePath(rig.RequirementNode, "pointers"), map[string]any{
		"kind": graphstore.TupleConstrainedBy, "action": issuekit.PointerAppendForTest, "to": constraint.Address,
	}, "alice")
	if pointed.Code != http.StatusOK {
		t.Fatalf("point the requirement at the constraint: status=%d body=%s", pointed.Code, pointed.Body.String())
	}
	pointer := apitest.DecodeBody[issues.PointerWrittenForTest](t, pointed)
	if pointer.Node.Address != rig.Requirement || pointer.To.Address != constraint.Address || pointer.From != nil ||
		pointer.Kind != graphstore.TupleConstrainedBy || pointer.Action != issuekit.PointerAppendForTest {
		t.Fatalf("the pointer answers %+v", pointer)
	}
	if got := rig.Current(refs.BlockNodeKind, rig.RequirementNode, graphstore.TupleConstrainedBy); !slices.Equal(got, []string{"constraint/" + constraint.ID}) {
		t.Errorf("the requirement holds constrained_by %v, want the constraint", got)
	}
	undeclared := rig.Post(apitest.NodePath(rig.RequirementNode, "pointers"), map[string]any{
		"kind": "covers", "action": issuekit.PointerAppendForTest, "to": constraint.Address,
	}, "alice")
	apitest.RequireRefusedNaming(t, "a pointer of a kind that nothing declares", undeclared, http.StatusBadRequest, "POINTER_INPUT", "covers")
	measured := rig.Post("/constraints", map[string]any{"measurement": "p99 write latency", "value": "41 ms", "taken_where": "staging, 2026-11-15"}, "alice")
	if measured.Code != http.StatusCreated {
		t.Fatalf("write a measurement: status=%d body=%s", measured.Code, measured.Body.String())
	}

	listed := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, routes.Constraints(rig.Issue), nil, "bob")
	t.Logf("bob's list: %s", listed.Body.String())
	list := testserver.ConstraintsOf(t, routes, rig.Issue, listed)
	if len(list) != 2 || list[0].ID != constraint.ID {
		t.Fatalf("the list answers %+v, want the standard and then the measurement", list)
	}
	second := list[1]
	if second.Measurement == nil || *second.Measurement != "p99 write latency" || second.Value == nil || *second.Value != "41 ms" ||
		second.TakenWhere == nil || second.Standard != nil || second.Author == nil || second.Author.ID != "alice" ||
		second.State != graphstore.StateLive || second.Visibility != graphstore.VisibilityProject {
		t.Fatalf("the measurement lists as %+v", second)
	}
}

func TestTheReasoningRoutesRefuseAndStoreNothing(t *testing.T) {
	t.Parallel()
	apitest.OnEachNodeRoutes(t, theReasoningRoutesRefuseAndStoreNothingOn)
}

func theReasoningRoutesRefuseAndStoreNothingOn(t *testing.T, routes apitest.NodeRoutes) {
	t.Parallel()
	rig := testserver.NewReasoningRig(t)
	rig.Routes = routes

	before, _ := rig.Counts(graphstore.KindLens, graphstore.TupleHasKind)
	apitest.RequireRefusedNaming(t, "a lens with no kind", rig.Post("/lenses", map[string]any{"on": rig.Spec}, "alice"),
		http.StatusBadRequest, "LENS_KIND_REQUIRED", "kind")
	apitest.RequireRefusedNaming(t, "a lens of a kind nobody holds", rig.Post("/lenses", map[string]any{"on": rig.Spec, "kind": "astrology"}, "alice"),
		http.StatusBadRequest, "INVALID_POINTER", "astrology")
	apitest.RequireRefusedNaming(t, "a lens with a blank finding", rig.Post("/lenses", map[string]any{"on": rig.Spec, "kind": "trade-off", "findings": []any{"A finding.", "   "}}, "alice"),
		http.StatusBadRequest, "LENS_INPUT", "finding 2")
	apitest.RequireRefusedNaming(t, "author on the shared bearer", apitest.SessionRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues/"+rig.Issue+"/lenses",
		map[string]any{"on": rig.Spec, "kind": "trade-off", "visibility": graphstore.VisibilityAuthor, "actor": apitest.SessionActor()}),
		http.StatusForbidden, "AUTHOR_NAMES_NOBODY")
	if after, _ := rig.Counts(graphstore.KindLens, graphstore.TupleHasKind); after != before {
		t.Fatalf("the store holds %d lenses after the refusals, and held %d before", after, before)
	}

	shared := apitest.SessionRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues/"+rig.Issue+"/lenses",
		map[string]any{"on": rig.Spec, "kind": "inversion", "actor": apitest.SessionActor()})
	if shared.Code != http.StatusCreated {
		t.Fatalf("a lens on the shared bearer: status=%d body=%s", shared.Code, shared.Body.String())
	}
	inversion := apitest.DecodeBody[issues.LensInvokedForTest](t, shared)
	if inversion.Author == nil || inversion.Author.Kind != graphstore.KindSession || inversion.Author.ID != apitest.SessionActor()["id"] ||
		inversion.Visibility != graphstore.VisibilityProject {
		t.Fatalf("the shared bearer's lens answers author %+v and visibility %q, want the session its body names and project", inversion.Author, inversion.Visibility)
	}

	_, hasKinds := rig.Counts(graphstore.KindLens, graphstore.TupleHasKind)
	if refusal := apitest.RequireRefusedNaming(t, "a second has_kind", rig.Post(apitest.NodePath("lens/"+inversion.ID, "pointers"),
		map[string]any{"kind": graphstore.TupleHasKind, "action": issuekit.PointerAppendForTest, "to": "botec"}, "alice"),
		http.StatusConflict, "POINTER_ALREADY_ASSERTED", graphstore.TupleHasKind); graphstoretest.NamesAsAWord(refusal.Error, graphstore.LensKindPreMortem) {
		t.Errorf("a second has_kind is refused %q, which names %s as a pre-mortem's kept kind does", refusal.Error, graphstore.LensKindPreMortem)
	}
	if _, after := rig.Counts(graphstore.KindLens, graphstore.TupleHasKind); after != hasKinds {
		t.Errorf("the store holds %d has_kind tuples after the refusal, and held %d before", after, hasKinds)
	}
	if got := rig.Current(graphstore.KindLens, inversion.ID, graphstore.TupleHasKind); !slices.Equal(got, []string{"lens_kind/inversion"}) {
		t.Errorf("the lens holds has_kind %v after the refusal", got)
	}

	risks, _ := rig.Counts(graphstore.KindRisk, graphstore.TuplePreventedBy)
	apitest.RequireRefusedNaming(t, "a risk under an inversion", rig.Post("/risks", map[string]any{
		"lens": inversion.Address, "heading": "A failure.", "early_warning": "A sign.", "prevention": "A guard.",
	}, "alice"), http.StatusBadRequest, "INVALID_POINTER", graphstore.TuplePartOf, graphstore.KindRisk, "inversion", graphstore.LensKindPreMortem)
	if after, _ := rig.Counts(graphstore.KindRisk, graphstore.TuplePreventedBy); after != risks {
		t.Errorf("the store holds %d risks after the refusal, and held %d before", after, risks)
	}

	_, constrained := rig.Counts(graphstore.KindConstraint, graphstore.TupleConstrainedBy)
	apitest.RequireRefusedNaming(t, "a constrained_by at a paragraph", rig.Post(apitest.NodePath(rig.RequirementNode, "pointers"),
		map[string]any{"kind": graphstore.TupleConstrainedBy, "action": issuekit.PointerAppendForTest, "to": rig.Paragraph}, "alice"),
		http.StatusBadRequest, "INVALID_POINTER", "constrained_by")
	if _, after := rig.Counts(graphstore.KindConstraint, graphstore.TupleConstrainedBy); after != constrained {
		t.Errorf("the store holds %d constrained_by tuples after the refusal, and held %d before", after, constrained)
	}

	bothShapes := map[string]any{"standard": "RFC 9110", "value": "41 ms"}
	apitest.RequireRefusedNaming(t, "a constraint of neither shape", rig.Post("/constraints", bothShapes, "alice"),
		http.StatusBadRequest, "CONSTRAINT_INPUT")
	apitest.RequireRefusedNaming(t, "a part_of through the pointer route", rig.Post(apitest.NodePath("lens/"+inversion.ID, "pointers"),
		map[string]any{"kind": graphstore.TuplePartOf, "action": issuekit.PointerRetargetForTest, "from": rig.Spec, "to": rig.Requirement}, "alice"),
		http.StatusBadRequest, "POINTER_INPUT", "part_of")
	apitest.RequireRefusedNaming(t, "a finding under a block", rig.Post(apitest.NodePath(rig.RequirementNode, "findings"), map[string]any{"text": "Misplaced."}, "alice"),
		http.StatusBadRequest, "INVALID_POINTER", graphstore.KindLens, rig.Requirement, refs.BlockNodeKind)
}

func TestAPointerRetargetMovesTheKindAndKeepsThePlace(t *testing.T) {
	t.Parallel()
	apitest.OnEachNodeRoutes(t, aPointerRetargetMovesTheKindAndKeepsThePlaceOn)
}

func aPointerRetargetMovesTheKindAndKeepsThePlaceOn(t *testing.T, routes apitest.NodeRoutes) {
	t.Parallel()
	rig := testserver.NewReasoningRig(t)
	rig.Routes = routes
	lens := rig.Invoke(rig.Spec, "trade-off", "alice", nil)
	place := rig.Current(graphstore.KindLens, lens.ID, graphstore.TuplePartOf)

	moved := rig.Post(apitest.NodePath("lens/"+lens.ID, "pointers"), map[string]any{
		"kind": graphstore.TupleHasKind, "action": issuekit.PointerRetargetForTest, "from": "trade-off", "to": "botec",
	}, "alice")
	if moved.Code != http.StatusOK {
		t.Fatalf("retarget the lens's kind: status=%d body=%s", moved.Code, moved.Body.String())
	}
	answer := apitest.DecodeBody[issues.PointerWrittenForTest](t, moved)
	if answer.From == nil || answer.From.Address != "dispatch://lens_kind/trade-off" || answer.To.Address != "dispatch://lens_kind/botec" {
		t.Fatalf("the retarget answers %+v", answer)
	}
	if got := rig.Current(graphstore.KindLens, lens.ID, graphstore.TupleHasKind); !slices.Equal(got, []string{"lens_kind/botec"}) {
		t.Errorf("the lens holds has_kind %v after the retarget, want botec alone", got)
	}
	if got := rig.Current(graphstore.KindLens, lens.ID, graphstore.TuplePartOf); !slices.Equal(got, place) {
		t.Errorf("the lens stands on %v after the retarget, and stood on %v before", got, place)
	}

	held := rig.Invoke(rig.Spec, graphstore.LensKindPreMortem, "alice", nil)
	if risked := rig.Post("/risks", map[string]any{
		"lens": held.Address, "heading": "A failure.", "early_warning": "A sign.", "prevention": "A guard.",
	}, "alice"); risked.Code != http.StatusCreated {
		t.Fatalf("write a risk under the pre-mortem: status=%d body=%s", risked.Code, risked.Body.String())
	}
	empty := rig.Invoke(rig.Spec, graphstore.LensKindPreMortem, "alice", nil)
	var bodies []string
	for _, premortem := range []issues.LensInvokedForTest{held, empty} {
		refused := rig.Post(apitest.NodePath("lens/"+premortem.ID, "pointers"), map[string]any{
			"kind": graphstore.TupleHasKind, "action": issuekit.PointerRetargetForTest, "from": graphstore.LensKindPreMortem, "to": "trade-off",
		}, "alice")
		apitest.RequireRefusedNaming(t, "a pre-mortem's kind retargeted away", refused, http.StatusConflict, "POINTER_ALREADY_ASSERTED", "pre-mortem")
		bodies = append(bodies, refused.Body.String())
		if got := rig.Current(graphstore.KindLens, premortem.ID, graphstore.TupleHasKind); !slices.Equal(got, []string{"lens_kind/" + graphstore.LensKindPreMortem}) {
			t.Errorf("the pre-mortem holds has_kind %v after the refusal", got)
		}
	}
	if bodies[0] != bodies[1] {
		t.Errorf("the refusal reads %s for the pre-mortem holding a risk and %s for the empty one", bodies[0], bodies[1])
	}
}

func TestAFarEndTheCallerMayNotSeeAnswersAsNoNode(t *testing.T) {
	t.Parallel()
	apitest.OnEachNodeRoutes(t, aFarEndTheCallerMayNotSeeAnswersAsNoNodeOn)
}

func aFarEndTheCallerMayNotSeeAnswersAsNoNodeOn(t *testing.T, routes apitest.NodeRoutes) {
	t.Parallel()
	rig := testserver.NewReasoningRig(t)
	rig.Routes = routes
	hidden := rig.Invoke(rig.Spec, "trade-off", "alice", map[string]any{"visibility": graphstore.VisibilityAuthor})
	if hidden.Visibility != graphstore.VisibilityAuthor {
		t.Fatalf("alice's lens answers visibility %q, want author", hidden.Visibility)
	}
	private := rig.Post("/constraints", map[string]any{"standard": "A rule she keeps", "reference": "her notes", "visibility": graphstore.VisibilityAuthor}, "alice")
	if private.Code != http.StatusCreated {
		t.Fatalf("write alice's constraint: status=%d body=%s", private.Code, private.Body.String())
	}
	constraint := apitest.DecodeBody[issues.ConstraintReadForTest](t, private)
	if constraint.Visibility != graphstore.VisibilityAuthor {
		t.Fatalf("alice's constraint answers visibility %q, want author", constraint.Visibility)
	}
	public := rig.Post("/constraints", map[string]any{"standard": "RFC 9110", "reference": "section 9.2.2"}, "bob")
	if public.Code != http.StatusCreated {
		t.Fatalf("write bob's constraint: status=%d body=%s", public.Code, public.Body.String())
	}
	nobodys := "dispatch://lens/" + uuid.NewString()
	answered := map[string][]string{}
	refused := func(what, named string, response *httptest.ResponseRecorder) {
		t.Helper()
		refusal := apitest.RequireRefusedNaming(t, what+" "+named, response, http.StatusNotFound, "NOT_FOUND", named, rig.Issue)
		answered[what] = append(answered[what], strings.ReplaceAll(refusal.Error, named, "<address>"))
	}

	lenses, _ := rig.Counts(graphstore.KindLens, graphstore.TupleHasKind)
	for _, address := range []string{hidden.Address, nobodys} {
		segment := strings.TrimPrefix(address, "dispatch://")
		refused("bob's lens on", address, rig.Post("/lenses", map[string]any{"on": address, "kind": "botec"}, "bob"))
		refused("bob's finding under", segment, rig.Post(apitest.NodePath(segment, "findings"), map[string]any{"text": "Mine."}, "bob"))
		refused("bob's trigger by", address, rig.Post("/lenses", map[string]any{"on": rig.Spec, "kind": "botec", "triggered_by": address}, "bob"))
	}
	if after, _ := rig.Counts(graphstore.KindLens, graphstore.TupleHasKind); after != lenses {
		t.Fatalf("the store holds %d lenses after bob's refusals, and held %d before", after, lenses)
	}
	nobodysConstraint := "dispatch://constraint/" + uuid.NewString()
	for _, address := range []string{constraint.Address, nobodysConstraint} {
		refused("bob's pointer at", address, rig.Post(apitest.NodePath(rig.RequirementNode, "pointers"),
			map[string]any{"kind": graphstore.TupleConstrainedBy, "action": issuekit.PointerAppendForTest, "to": address}, "bob"))
	}
	for what, words := range answered {
		if words[0] != words[1] {
			t.Errorf("%s alice's node is refused %q, and %s a node nobody holds %q: want the same words but the address", what, words[0], what, words[1])
		}
	}
	if got := rig.Current(refs.BlockNodeKind, rig.RequirementNode, graphstore.TupleConstrainedBy); len(got) != 0 {
		t.Errorf("the requirement holds constrained_by %v after bob's refusals", got)
	}

	ids := func(login string) map[string]string {
		t.Helper()
		listed := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, routes.Constraints(rig.Issue), nil, login)
		visibility := map[string]string{}
		for _, row := range testserver.ConstraintsOf(t, routes, rig.Issue, listed) {
			visibility[row.ID] = row.Visibility
		}
		return visibility
	}
	bobsList, alicesList := ids("bob"), ids("alice")
	if _, listed := bobsList[constraint.ID]; listed || len(bobsList) != 1 {
		t.Errorf("bob's list is %v, want bob's constraint alone and not alice's %s", bobsList, constraint.ID)
	}
	if alicesList[constraint.ID] != graphstore.VisibilityAuthor || len(alicesList) != 2 {
		t.Errorf("alice's list is %v, want her constraint at author beside bob's", alicesList)
	}
}

func TestARisksPreventedByIsACheckOfAnyIssueOfItsProject(t *testing.T) {
	t.Parallel()
	apitest.OnEachNodeRoutes(t, aRisksPreventedByIsACheckOfAnyIssueOfItsProjectOn)
}

func aRisksPreventedByIsACheckOfAnyIssueOfItsProjectOn(t *testing.T, routes apitest.NodeRoutes) {
	t.Parallel()
	rig := testserver.NewPremortemRig(t)
	rig.Routes = routes
	foreign, foreignNode := rig.OtherProjectCheck()
	premortem := rig.Invoke(rig.Requirement, graphstore.LensKindPreMortem, "alice", nil)
	riskBody := func(preventedBy string) map[string]any {
		return map[string]any{
			"lens": premortem.Address, "heading": "A check of the project covers it.",
			"early_warning": "A sign.", "prevention": "A guard.", "prevented_by": preventedBy,
		}
	}
	pointer := func(action, to string, from *string) map[string]any {
		body := map[string]any{"kind": graphstore.TuplePreventedBy, "action": action, "to": to}
		if from != nil {
			body["from"] = *from
		}
		return body
	}

	risked := rig.Post("/risks", riskBody(rig.OtherIssueCheck), "alice")
	if risked.Code != http.StatusCreated {
		t.Fatalf("a risk prevented by the second issue's check: status=%d body=%s", risked.Code, risked.Body.String())
	}
	risk := apitest.DecodeBody[issues.RiskWrittenForTest](t, risked)
	held := []string{"block/" + rig.OtherIssueCheckNode}
	if !slices.Equal(risk.PreventedBy, []string{rig.OtherIssueCheck}) {
		t.Errorf("the risk answers prevented_by %v, want the second issue's check %s", risk.PreventedBy, rig.OtherIssueCheck)
	}
	if got := rig.Current(graphstore.KindRisk, risk.ID, graphstore.TuplePreventedBy); !slices.Equal(got, held) {
		t.Errorf("the risk is prevented by %v, want %v", got, held)
	}

	risks, preventions := rig.Counts(graphstore.KindRisk, graphstore.TuplePreventedBy)
	riskPointers := apitest.NodePath("risk/"+risk.ID, "pointers")
	for _, refused := range []struct {
		name     string
		response *httptest.ResponseRecorder
	}{
		{"a risk prevented by a check of another project", rig.Post("/risks", riskBody(foreign), "alice")},
		{"an append at a check of another project", rig.Post(riskPointers, pointer(issuekit.PointerAppendForTest, foreign, nil), "alice")},
		{"a retarget to a check of another project", rig.Post(riskPointers, pointer(issuekit.PointerRetargetForTest, foreign, &rig.OtherIssueCheck), "alice")},
	} {
		apitest.RequireRefusedNaming(t, refused.name, refused.response, http.StatusBadRequest, "INVALID_POINTER", graphstore.TuplePreventedBy, foreign, "RSN", "FAR")
	}
	if afterRisks, afterPreventions := rig.Counts(graphstore.KindRisk, graphstore.TuplePreventedBy); afterRisks != risks || afterPreventions != preventions {
		t.Errorf("the store holds %d risks and %d prevented_by tuples after the refusals, and held %d and %d before",
			afterRisks, afterPreventions, risks, preventions)
	}
	if got := rig.Current(graphstore.KindRisk, risk.ID, graphstore.TuplePreventedBy); !slices.Equal(got, held) {
		t.Errorf("the risk is prevented by %v after the refusals, want %v", got, held)
	}

	if _, err := rig.Database.Pool.Exec(context.Background(), `update graph_nodes set visibility = $1 where kind = $2 and id = $3`,
		graphstore.VisibilityAuthor, refs.BlockNodeKind, foreignNode); err != nil {
		t.Fatalf("keep the other project's check to its author: %v", err)
	}
	nobodys := strings.TrimSuffix(foreign, "k7") + "k404"
	answered := map[string][]string{}
	for _, address := range []string{foreign, nobodys} {
		for _, refused := range []struct {
			what     string
			response *httptest.ResponseRecorder
		}{
			{"bob's append at", rig.Post(riskPointers, pointer(issuekit.PointerAppendForTest, address, nil), "bob")},
			{"bob's risk prevented by", rig.Post("/risks", riskBody(address), "bob")},
		} {
			answer := apitest.RequireRefusedNaming(t, refused.what+" "+address, refused.response, http.StatusNotFound, "NOT_FOUND", address, rig.Issue)
			answered[refused.what] = append(answered[refused.what], strings.ReplaceAll(answer.Error, address, "<address>"))
		}
	}
	for what, words := range answered {
		if words[0] != words[1] {
			t.Errorf("%s the hidden check %s is refused %q, and %s an address nobody holds %q: want the same words but the address",
				what, foreign, words[0], what, words[1])
		}
	}
	if afterRisks, afterPreventions := rig.Counts(graphstore.KindRisk, graphstore.TuplePreventedBy); afterRisks != risks || afterPreventions != preventions {
		t.Errorf("the store holds %d risks and %d prevented_by tuples after bob's refusals, and held %d and %d before",
			afterRisks, afterPreventions, risks, preventions)
	}
}

// If this test fails because it is brittle, delete it.
func TestARetiredDocumentsChecksPreventNoRisk(t *testing.T) {
	t.Parallel()
	apitest.OnEachNodeRoutes(t, aRetiredDocumentsChecksPreventNoRiskOn)
}

func aRetiredDocumentsChecksPreventNoRiskOn(t *testing.T, routes apitest.NodeRoutes) {
	t.Parallel()
	rig := testserver.NewPremortemRig(t)
	rig.Routes = routes
	ctx := context.Background()
	premortem := rig.Invoke(rig.Requirement, graphstore.LensKindPreMortem, "alice", nil)
	riskBody := func(heading, check string) map[string]any {
		return map[string]any{
			"lens": premortem.Address, "heading": heading, "early_warning": "A sign.", "prevention": "A guard.", "prevented_by": check,
		}
	}
	risk := func(heading, check string) issues.RiskWrittenForTest {
		t.Helper()
		response := rig.Post("/risks", riskBody(heading, check), "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("write the risk %q prevented by %s: status=%d body=%s", heading, check, response.Code, response.Body.String())
		}
		return apitest.DecodeBody[issues.RiskWrittenForTest](t, response)
	}
	retiring := risk("A check of a document that is then retired covers it.", rig.OtherIssueCheck)
	kept := risk("A check of a document that stands covers it.", rig.SecondCheck)
	preventing := func(when string) []string {
		t.Helper()
		response := apitest.DispatchReferences(t, rig.Handler, rig.OtherIssueCheck, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("read the backlinks of %s %s: status=%d body=%s", rig.OtherIssueCheck, when, response.Code, response.Body.String())
		}
		risks := []string{}
		for _, edge := range apitest.DecodeBody[model.GraphReferences](t, response).Edges {
			if edge.Node.Kind == graphstore.KindRisk {
				risks = append(risks, edge.Kind+" "+edge.Node.Ref)
			}
		}
		return risks
	}
	prevented := func() map[string][]string {
		t.Helper()
		read := rig.Lenses(premortem.Address, "alice")
		if read.Lens == nil {
			t.Fatalf("the read of %s answers no lens", premortem.Address)
		}
		risks := map[string][]string{}
		for _, risk := range read.Lens.Risks {
			risks[risk.Address] = risk.PreventedBy
		}
		return risks
	}
	if got := preventing("before the retirement"); !slices.Equal(got, []string{graphstore.TuplePreventedBy + " " + retiring.Address}) {
		t.Fatalf("before the retirement %s is in the backlinks of %s as %v, want its prevented_by", retiring.Address, rig.OtherIssueCheck, got)
	}
	if got := prevented(); !slices.Equal(got[retiring.Address], []string{rig.OtherIssueCheck}) || !slices.Equal(got[kept.Address], []string{rig.SecondCheck}) {
		t.Fatalf("before the retirement the lens read answers the risks prevented by %v", got)
	}

	retirement := apitest.RetireTestDocument(t, rig.Database, rig.OtherIssueDocumentID)

	if got := rig.Current(graphstore.KindRisk, retiring.ID, graphstore.TuplePreventedBy); len(got) != 0 {
		t.Errorf("after the retirement %s is prevented by %v, want nothing", retiring.Address, got)
	}
	if got := rig.Current(graphstore.KindRisk, kept.ID, graphstore.TuplePreventedBy); !slices.Equal(got, []string{"block/" + rig.SecondCheckNode}) {
		t.Errorf("after the retirement %s is prevented by %v, want the check of the document that stands", kept.Address, got)
	}
	history, err := graphstore.History(ctx, rig.Database.Pool, graphstore.KindRisk, retiring.ID, graphstore.TuplePreventedBy)
	if err != nil {
		t.Fatalf("read the prevented_by history of %s: %v", retiring.Address, err)
	}
	if last := len(history) - 1; len(history) != 2 || history[last].Asserted || history[last].ToID != rig.OtherIssueCheckNode ||
		history[last].Who.Kind != "user" || history[last].Who.ID != "alice" || history[last].SourceEvent != retirement.Event.ID {
		t.Errorf("the prevented_by history of %s is %+v, want its assertion and then its retraction by alice under the document.retired event %d",
			retiring.Address, history, retirement.Event.ID)
	}
	if got := prevented(); len(got[retiring.Address]) != 0 || got[retiring.Address] == nil || !slices.Equal(got[kept.Address], []string{rig.SecondCheck}) {
		t.Errorf("after the retirement the lens read answers the risks prevented by %v, want %s by nothing and %s by %s",
			got, retiring.Address, kept.Address, rig.SecondCheck)
	}
	if got := preventing("after the retirement"); len(got) != 0 {
		t.Errorf("after the retirement the backlinks of %s hold the risks %v, want none", rig.OtherIssueCheck, got)
	}

	names := []string{graphstore.TuplePreventedBy, rig.OtherIssueCheck, "retired"}
	entryNames := append(slices.Clone(names), "9", "8")
	risks, preventions := rig.Counts(graphstore.KindRisk, graphstore.TuplePreventedBy)
	stored := rig.StoreCounts()
	pointers := apitest.NodePath("risk/"+kept.ID, "pointers")
	path := "/api/v1/issues/" + rig.Issue + "/artifacts/" + rig.Slug + "/premortem-convert"
	for _, refused := range []struct {
		name     string
		response *httptest.ResponseRecorder
		names    []string
	}{
		{"a risk prevented by the retired document's check", rig.Post("/risks", riskBody("Its check is retired.", rig.OtherIssueCheck), "alice"), names},
		{"an append at the retired document's check", rig.Post(pointers,
			map[string]any{"kind": graphstore.TuplePreventedBy, "action": issuekit.PointerAppendForTest, "to": rig.OtherIssueCheck}, "alice"), names},
		{"a retarget to the retired document's check", rig.Post(pointers, map[string]any{
			"kind": graphstore.TuplePreventedBy, "action": issuekit.PointerRetargetForTest, "from": rig.SecondCheck, "to": rig.OtherIssueCheck,
		}, "alice"), names},
		{"a conversion whose map names the retired document's check, in a dry run", apitest.DispatchRequest(t, rig.Handler, http.MethodPost, path,
			map[string]any{"prevented_by": rig.PremortemMap(), "dry_run": true}, "alice"), entryNames},
		{"a conversion whose map names the retired document's check", apitest.DispatchRequest(t, rig.Handler, http.MethodPost, path,
			map[string]any{"prevented_by": rig.PremortemMap()}, "alice"), entryNames},
	} {
		apitest.RequireRefusedNaming(t, refused.name, refused.response, http.StatusBadRequest, "INVALID_POINTER", refused.names...)
	}
	if afterRisks, afterPreventions := rig.Counts(graphstore.KindRisk, graphstore.TuplePreventedBy); afterRisks != risks || afterPreventions != preventions {
		t.Errorf("the store holds %d risks and %d prevented_by tuples after the refusals, and held %d and %d before",
			afterRisks, afterPreventions, risks, preventions)
	}
	if after := rig.StoreCounts(); after != stored {
		t.Errorf("the refusals left %v nodes and tuples, want the %v they found", after, stored)
	}
	if retirements := rig.Retirements(rig.DocumentID); len(retirements) != 0 {
		t.Errorf("after the refused conversions the pre-mortem document holds the document.retired events %v, want none", retirements)
	}
	if got := rig.Current(graphstore.KindRisk, kept.ID, graphstore.TuplePreventedBy); !slices.Equal(got, []string{"block/" + rig.SecondCheckNode}) {
		t.Errorf("after the refusals %s is prevented by %v, want the check of the document that stands alone", kept.Address, got)
	}
	if _, err := rig.Convert(rig.PremortemMap(), false); !errors.Is(err, graphstore.ErrInvalidPointer) || !strings.Contains(err.Error(), rig.OtherIssueCheck) {
		t.Errorf("the conversion through ConvertPremortem answers %v, want the store's refusal naming %s", err, rig.OtherIssueCheck)
	}
}

func TestARepeatedLensWriteUnderItsKeyWritesOnce(t *testing.T) {
	t.Parallel()
	rig := testserver.NewReasoningRig(t)
	before, _ := rig.Counts(graphstore.KindLens, graphstore.TupleHasKind)
	key := uuid.NewString()
	body := map[string]any{"on": rig.Spec, "kind": "botec", "findings": []string{"A thousand writes a second."}}
	first := apitest.KeyedRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues/"+rig.Issue+"/lenses", body, "alice", key)
	second := apitest.KeyedRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues/"+rig.Issue+"/lenses", body, "alice", key)
	if first.Code != http.StatusCreated || second.Code != http.StatusCreated || first.Body.String() != second.Body.String() {
		t.Fatalf("the two writes under one key answer %d %s and %d %s", first.Code, first.Body.String(), second.Code, second.Body.String())
	}
	if after, _ := rig.Counts(graphstore.KindLens, graphstore.TupleHasKind); after != before+1 {
		t.Fatalf("the store holds %d lenses after two writes under one key, and held %d before", after, before)
	}
}

func TestALensOnABlockOfACommentStandsOnItWhereEveryReaderKeysIt(t *testing.T) {
	t.Parallel()
	rig := testserver.NewReasoningRig(t)
	comment := apitest.CreateThreadComment(t, rig.Handler, rig.Issue, map[string]any{"body": "The first remark.\n\nThe second remark."}, "alice")
	node := "comment/" + comment.ID + "#b1"
	block := "dispatch://" + rig.Issue + "/comment/" + comment.ID + "#b-b1"
	lens := rig.Invoke(block, "botec", "alice", nil)
	hidden := rig.Invoke(block, "botec", "alice", map[string]any{"visibility": graphstore.VisibilityAuthor})
	for _, invoked := range []issues.LensInvokedForTest{lens, hidden} {
		if invoked.On != block {
			t.Errorf("the lens %s answers it stands on %q, want the comment's block %s", invoked.Address, invoked.On, block)
		}
		if got, want := rig.Current(graphstore.KindLens, invoked.ID, graphstore.TuplePartOf), []string{refs.ItemComment.BlockKind() + "/" + node}; !slices.Equal(got, want) {
			t.Errorf("the lens %s stands on %v, want %v", invoked.Address, got, want)
		}
	}

	for login, want := range map[string][]string{"alice": {lens.Address, hidden.Address}, "bob": {lens.Address}} {
		counts, err := refs.BacklinkCounts(t.Context(), rig.Database.Pool, model.Actor{Kind: "user", ID: login},
			refs.ItemComment.BlockKind(), []string{node}, nil)
		if err != nil {
			t.Fatalf("count the comment block's backlinks as %s: %v", login, err)
		}
		response := apitest.ReferencesAt(t, rig.Handler, "to", block, login)
		if response.Code != http.StatusOK {
			t.Fatalf("%s's ?to= of the comment's block answers %d %s, want 200", login, response.Code, response.Body.String())
		}
		listed := apitest.EdgeEnds(apitest.DecodeBody[model.GraphReferences](t, response).Edges)
		wantListed := make([]string, len(want))
		for index, address := range want {
			wantListed[index] = "in part_of " + address
		}
		slices.Sort(wantListed)
		if counts[node] != len(want) || !slices.Equal(listed, wantListed) {
			t.Errorf("%s counts %d backlinks of the comment's block and lists %v, want %d and %v", login, counts[node], listed, len(want), wantListed)
		}
		read := rig.Lenses(block, login)
		if got, wanted := slices.Sorted(slices.Values(testserver.ReadAddresses(read.Lenses))), slices.Sorted(slices.Values(want)); !slices.Equal(got, wanted) {
			t.Errorf("%s's lens read of the comment's block answers %v, want %v", login, got, wanted)
		}
		for _, onBlock := range read.Lenses {
			if onBlock.On == nil || *onBlock.On != block {
				t.Errorf("%s's lens read answers the lens %s on %v, want the comment's block %s", login, onBlock.Address, onBlock.On, block)
			}
		}
	}
}

func TestAChildIsNeverWiderThanItsParent(t *testing.T) {
	t.Parallel()
	apitest.OnEachNodeRoutes(t, aChildIsNeverWiderThanItsParentOn)
}

func aChildIsNeverWiderThanItsParentOn(t *testing.T, routes apitest.NodeRoutes) {
	t.Parallel()
	rig := testserver.NewReasoningRig(t)
	rig.Routes = routes
	hidden := rig.Invoke(rig.Spec, graphstore.LensKindPreMortem, "alice", map[string]any{
		"visibility": graphstore.VisibilityAuthor, "findings": []string{"Her own finding."},
	})
	if hidden.Visibility != graphstore.VisibilityAuthor || len(hidden.Findings) != 1 || hidden.Findings[0].Visibility != graphstore.VisibilityAuthor {
		t.Fatalf("alice's pre-mortem answers %+v, want it and its finding at author", hidden)
	}
	finding := hidden.Findings[0].Address
	private := rig.Post("/constraints", map[string]any{"standard": "A rule she keeps", "reference": "her notes", "visibility": graphstore.VisibilityAuthor}, "alice")
	if private.Code != http.StatusCreated {
		t.Fatalf("write alice's constraint: status=%d body=%s", private.Code, private.Body.String())
	}
	constraint := apitest.DecodeBody[issues.ConstraintReadForTest](t, private)
	risk := map[string]any{"lens": hidden.Address, "heading": "A failure.", "early_warning": "A sign.", "prevention": "A guard."}
	stored := func(kind, id string) string {
		t.Helper()
		node, held, err := graphstore.ReadAnyNode(context.Background(), rig.Database.Pool, kind, id)
		if err != nil || !held {
			t.Fatalf("read the stored visibility of %s %s: held %t, %v", kind, id, held, err)
		}
		return node.Visibility
	}

	defaulted := rig.Post("/risks", risk, "alice")
	if defaulted.Code != http.StatusCreated {
		t.Fatalf("write a risk with no visibility under alice's pre-mortem: status=%d body=%s", defaulted.Code, defaulted.Body.String())
	}
	written := apitest.DecodeBody[issues.RiskWrittenForTest](t, defaulted)
	t.Logf("a risk with no visibility under %s: %s at %s", hidden.Address, written.Address, written.Visibility)
	if written.Visibility != graphstore.VisibilityAuthor || stored(graphstore.KindRisk, written.ID) != graphstore.VisibilityAuthor {
		t.Errorf("the risk with no visibility under alice's pre-mortem answers %q and is stored %q, want author",
			written.Visibility, stored(graphstore.KindRisk, written.ID))
	}
	for _, on := range []string{constraint.Address, finding} {
		lens := rig.Invoke(on, "botec", "alice", nil)
		t.Logf("a lens with no visibility on %s: %s at %s", on, lens.Address, lens.Visibility)
		if lens.Visibility != graphstore.VisibilityAuthor || stored(graphstore.KindLens, lens.ID) != graphstore.VisibilityAuthor {
			t.Errorf("the lens with no visibility on %s answers %q and is stored %q, want author", on, lens.Visibility, stored(graphstore.KindLens, lens.ID))
		}
	}

	project := map[string]any{"visibility": graphstore.VisibilityProject}
	for _, refused := range []struct {
		name, path string
		body       map[string]any
		child      string
		parent     string
	}{
		{"a project risk under alice's pre-mortem", "/risks", apitest.WithFields(risk, project), "dispatch://risk/", hidden.Address},
		{"a project lens on alice's constraint", "/lenses", apitest.WithFields(map[string]any{"on": constraint.Address, "kind": "botec"}, project), "dispatch://lens/", constraint.Address},
		{"a project lens on alice's pre-mortem", "/lenses", apitest.WithFields(map[string]any{"on": hidden.Address, "kind": "botec"}, project), "dispatch://lens/", hidden.Address},
		{"a project lens on the finding of alice's pre-mortem", "/lenses", apitest.WithFields(map[string]any{"on": finding, "kind": "botec"}, project), "dispatch://lens/", finding},
	} {
		risks, places := rig.Counts(graphstore.KindRisk, graphstore.TuplePartOf)
		lenses, _ := rig.Counts(graphstore.KindLens, graphstore.TuplePartOf)
		answer := apitest.RequireRefusedNaming(t, refused.name, rig.Post(refused.path, refused.body, "alice"),
			http.StatusBadRequest, apicode.VisibilityWiderThanParent.V1Name(), refused.parent)
		if !strings.HasPrefix(answer.Error, refused.child) {
			t.Errorf("%s is refused %q, want it to name the node it drew, %s<uuid>, first", refused.name, answer.Error, refused.child)
		}
		risksAfter, placesAfter := rig.Counts(graphstore.KindRisk, graphstore.TuplePartOf)
		lensesAfter, _ := rig.Counts(graphstore.KindLens, graphstore.TuplePartOf)
		if risksAfter != risks || lensesAfter != lenses || placesAfter != places {
			t.Errorf("after %s the store holds %d risks, %d lenses and %d part_of tuples, and held %d, %d and %d before",
				refused.name, risksAfter, lensesAfter, placesAfter, risks, lenses, places)
		}
	}
}
