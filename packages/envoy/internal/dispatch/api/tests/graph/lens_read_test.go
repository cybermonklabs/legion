//go:build testhooks

package graph_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues/issuekit"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/graph"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore/graphstoretest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
)

func invokedAddresses(lenses []issues.LensInvokedForTest) []string {
	addresses := make([]string, len(lenses))
	for index, lens := range lenses {
		addresses[index] = lens.Address
	}
	return addresses
}

func TestTheLensReadAnswersEveryLensInInvocationOrder(t *testing.T) {
	t.Parallel()
	rig := testserver.NewReasoningRig(t)
	ctx := context.Background()
	tradeOff := rig.Invoke(rig.Spec, "trade-off", "alice", nil)
	premortem := rig.Invoke(rig.Spec, graphstore.LensKindPreMortem, "bob", map[string]any{"triggered_by": tradeOff.Address})
	rig.WriteState(graphstore.KindLens+"/"+tradeOff.ID, graphstore.StateProposed)
	rig.WriteState(graphstore.KindLens+"/"+tradeOff.ID, graphstore.StateLive)

	var placedFirst, placedSecond, rewritten int64
	if err := rig.Database.Pool.QueryRow(ctx, `
		select (select max(seq) from graph_tuples where from_kind = $1 and from_id = $2 and kind = $4),
		       (select max(seq) from graph_tuples where from_kind = $1 and from_id = $3 and kind = $4),
		       (select max(seq) from graph_tuples where from_kind = $1 and from_id = $2 and kind = $5)
	`, graphstore.KindLens, tradeOff.ID, premortem.ID, graphstore.TuplePartOf, graphstore.AttributeState).Scan(
		&placedFirst, &placedSecond, &rewritten); err != nil {
		t.Fatalf("read the seq of the two lenses' part_of tuples and of the trade-off's state: %v", err)
	}
	if placedFirst >= placedSecond || rewritten <= placedSecond {
		t.Fatalf("the trade-off's part_of is at %d, the pre-mortem's at %d and the trade-off's newest state at %d: "+
			"want the trade-off placed first and its row written last", placedFirst, placedSecond, rewritten)
	}

	read := rig.Lenses(rig.Spec, "alice")
	t.Logf("the read of the spec: %+v", read)
	if got, want := testserver.ReadAddresses(read.Lenses), []string{tradeOff.Address, premortem.Address}; !slices.Equal(got, want) {
		t.Fatalf("the read answers the lenses on the spec as %v; they were invoked %s (the trade-off analysis, part_of seq %d) "+
			"and then %s (the pre-mortem, part_of seq %d), and the read answers them in that order",
			got, tradeOff.Address, placedFirst, premortem.Address, placedSecond)
	}
	if read.On.Address != rig.Spec || read.On.Kind != graphstore.KindArtifact || read.Lens != nil {
		t.Fatalf("the read answers the node %+v and the lens %+v, want the spec and no lens", read.On, read.Lens)
	}
	for index, want := range []struct {
		invoked      issues.LensInvokedForTest
		kind, author string
	}{
		{tradeOff, "trade-off", "alice"},
		{premortem, graphstore.LensKindPreMortem, "bob"},
	} {
		lens := read.Lenses[index]
		if got := rig.Current(graphstore.KindLens, want.invoked.ID, graphstore.TuplePartOf); !slices.Equal(got, []string{"artifact/" + rig.Issue + "/spec"}) {
			t.Errorf("%s stands on %v, want one part_of tuple to the spec", lens.Address, got)
		}
		if lens.On == nil || *lens.On != rig.Spec {
			t.Errorf("%s answers it stands on %v, want %s", lens.Address, lens.On, rig.Spec)
		}
		if got := rig.Current(graphstore.KindLens, want.invoked.ID, graphstore.TupleHasKind); !slices.Equal(got, []string{"lens_kind/" + want.kind}) {
			t.Errorf("%s holds has_kind %v, want one to lens_kind/%s", lens.Address, got, want.kind)
		}
		if words := testserver.LensKindWords(t, rig, want.kind); lens.Kind == nil || lens.Kind.ID != want.kind || lens.Kind.Words != words {
			t.Errorf("%s answers the kind %+v, want %s with the words %q", lens.Address, lens.Kind, want.kind, words)
		}
		if got := rig.Current(graphstore.KindLens, want.invoked.ID, graphstore.TupleAuthoredBy); !slices.Equal(got, []string{"person/" + want.author}) {
			t.Errorf("%s holds authored_by %v, want person/%s", lens.Address, got, want.author)
		}
		if lens.Author == nil || lens.Author.Kind != graphstore.KindPerson || lens.Author.ID != want.author {
			t.Errorf("%s answers the author %+v, want the person %s", lens.Address, lens.Author, want.author)
		}
		if lens.State != graphstore.StateLive || lens.Visibility != graphstore.VisibilityProject {
			t.Errorf("%s answers state %q and visibility %q, want live and project", lens.Address, lens.State, lens.Visibility)
		}
	}

	if got := rig.Current(graphstore.KindLens, premortem.ID, graphstore.TupleTriggeredBy); !slices.Equal(got, []string{"lens/" + tradeOff.ID}) {
		t.Fatalf("the pre-mortem holds triggered_by %v, want the trade-off analysis", got)
	}
	first, second := read.Lenses[0], read.Lenses[1]
	if !slices.Equal(second.TriggeredBy, []string{tradeOff.Address}) || len(second.Triggered) != 0 {
		t.Errorf("the pre-mortem answers triggered by %v and triggering %v, want triggered by %s alone", second.TriggeredBy, second.Triggered, tradeOff.Address)
	}
	if !slices.Equal(first.Triggered, []string{premortem.Address}) || len(first.TriggeredBy) != 0 {
		t.Errorf("the trade-off analysis answers triggering %v and triggered by %v, want triggering %s alone", first.Triggered, first.TriggeredBy, premortem.Address)
	}
	if len(read.Chains) != 1 {
		t.Fatalf("the read answers %d chains, want the one the two lenses make", len(read.Chains))
	}
	chain := read.Chains[0]
	if got := testserver.ReadAddresses(chain.Lenses); !slices.Equal(got, []string{tradeOff.Address, premortem.Address}) || chain.StoppedAt != nil {
		t.Fatalf("the chain answers %v stopped at %v, want the trade-off analysis and then the pre-mortem, whole", got, chain.StoppedAt)
	}
	if !slices.Equal(chain.Lenses[1].TriggeredBy, []string{tradeOff.Address}) || !slices.Equal(chain.Lenses[0].Triggered, []string{premortem.Address}) {
		t.Errorf("the chain answers the pre-mortem triggered by %v and the trade-off triggering %v", chain.Lenses[1].TriggeredBy, chain.Lenses[0].Triggered)
	}
	requireEveryLensOn(t, "the read of the spec", read)
}

func requireEveryLensOn(t *testing.T, what string, read graph.NodeLensesForTest) {
	t.Helper()
	lenses := slices.Clone(read.Lenses)
	if read.Lens != nil {
		lenses = append(lenses, *read.Lens)
	}
	for _, chain := range read.Chains {
		lenses = append(lenses, chain.Lenses...)
	}
	for _, lens := range lenses {
		if lens.On == nil {
			t.Errorf("%s answers the lens %s with on null: no read answers a lens with on or parent null", what, lens.Address)
		}
	}
}

func TestTheLensReadAnswersEachLensWithItsFindingsAndRisks(t *testing.T) {
	t.Parallel()
	rig := testserver.NewReasoningRig(t)
	lens := rig.Invoke(rig.Spec, "trade-off", "alice", map[string]any{
		"verdict": "Keep one region.", "findings": []string{"A second region doubles the cost.", "Failover takes minutes."},
	})
	private := rig.Post(apitest.NodePath("lens/"+lens.ID, "findings"), map[string]any{"text": "Mine alone.", "visibility": graphstore.VisibilityAuthor}, "alice")
	if private.Code != http.StatusCreated {
		t.Fatalf("add alice's finding: status=%d body=%s", private.Code, private.Body.String())
	}
	hiddenFinding := apitest.DecodeBody[issues.LensFindingForTest](t, private)
	premortem := rig.Invoke(rig.Spec, graphstore.LensKindPreMortem, "alice", nil)
	risk := func(heading string, extra map[string]any) issues.RiskWrittenForTest {
		t.Helper()
		body := map[string]any{"lens": premortem.Address, "heading": heading, "early_warning": "Writes queue.", "prevention": "Build it concurrently."}
		for key, value := range extra {
			body[key] = value
		}
		response := rig.Post("/risks", body, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("write the risk %q: status=%d body=%s", heading, response.Code, response.Body.String())
		}
		return apitest.DecodeBody[issues.RiskWrittenForTest](t, response)
	}
	prevented := risk("The migration locks the table.", map[string]any{"prevented_by": rig.Check})
	unprevented := risk("The cache goes cold.", nil)
	hiddenRisk := risk("A risk she keeps.", map[string]any{"visibility": graphstore.VisibilityAuthor})

	response := rig.LensesResponse(rig.Spec, "bob")
	if response.Code != http.StatusOK {
		t.Fatalf("bob's read: status=%d body=%s", response.Code, response.Body.String())
	}
	for _, hidden := range []string{hiddenFinding.Address, hiddenRisk.Address} {
		if strings.Contains(response.Body.String(), hidden) {
			t.Errorf("bob's read names %s, which is alice's alone: %s", hidden, response.Body.String())
		}
	}
	bobs := apitest.DecodeBody[graph.NodeLensesForTest](t, response)
	if got := testserver.ReadAddresses(bobs.Lenses); !slices.Equal(got, []string{lens.Address, premortem.Address}) {
		t.Fatalf("bob reads the lenses %v, want %s and then %s", got, lens.Address, premortem.Address)
	}
	read := bobs.Lenses[0]
	if read.Verdict == nil || *read.Verdict != "Keep one region." {
		t.Errorf("the lens answers the verdict %v", read.Verdict)
	}
	if len(read.Findings) != 2 {
		t.Fatalf("bob reads the findings %+v, want the two he may see", read.Findings)
	}
	for index, finding := range read.Findings {
		want := lens.Findings[index]
		if finding.Address != want.Address || finding.Text != want.Text || finding.State != graphstore.StateLive ||
			finding.Visibility != graphstore.VisibilityProject {
			t.Errorf("finding %d answers %+v, want %s %q", index, finding, want.Address, want.Text)
		}
	}
	if read.Findings[0].Rank >= read.Findings[1].Rank {
		t.Errorf("the findings rank %d and %d, want the first written first", read.Findings[0].Rank, read.Findings[1].Rank)
	}
	if len(read.Risks) != 0 {
		t.Errorf("the trade-off analysis answers the risks %+v, want none", read.Risks)
	}
	risks := bobs.Lenses[1].Risks
	if len(risks) != 2 {
		t.Fatalf("bob reads the risks %+v, want the two he may see", risks)
	}
	if risks[0].Address != prevented.Address || risks[0].Heading != "The migration locks the table." || risks[0].EarlyWarning != "Writes queue." ||
		risks[0].Prevention != "Build it concurrently." || !slices.Equal(risks[0].PreventedBy, []string{rig.Check}) {
		t.Errorf("the first risk answers %+v, want %s prevented by %s", risks[0], prevented.Address, rig.Check)
	}
	if risks[1].Address != unprevented.Address || risks[1].PreventedBy == nil || len(risks[1].PreventedBy) != 0 {
		t.Errorf("the second risk answers %+v, want %s prevented by an empty list", risks[1], unprevented.Address)
	}
	if !strings.Contains(response.Body.String(), `"prevented_by":[]`) {
		t.Errorf("bob's read answers no empty prevented_by list: %s", response.Body.String())
	}

	alices := rig.Lenses(rig.Spec, "alice")
	if findings := alices.Lenses[0].Findings; len(findings) != 3 || findings[2].Address != hiddenFinding.Address ||
		findings[2].Visibility != graphstore.VisibilityAuthor || findings[2].Text != "Mine alone." {
		t.Errorf("alice reads the findings %+v, want her own third at author", findings)
	}
	if risks := alices.Lenses[1].Risks; len(risks) != 3 || risks[2].Address != hiddenRisk.Address || risks[2].Visibility != graphstore.VisibilityAuthor {
		t.Errorf("alice reads the risks %+v, want her own third at author", risks)
	}
}

func TestALensReadSkipsALensTheReaderMayNotSee(t *testing.T) {
	t.Parallel()
	rig := testserver.NewReasoningRig(t)
	a := rig.Invoke(rig.Spec, "trade-off", "alice", nil)
	hidden := rig.Invoke(rig.Spec, "inversion", "alice", map[string]any{"triggered_by": a.Address, "visibility": graphstore.VisibilityAuthor})
	c := rig.Invoke(rig.Spec, "botec", "alice", map[string]any{"triggered_by": hidden.Address})
	d := rig.Invoke(rig.Requirement, "second-order", "alice", map[string]any{"triggered_by": hidden.Address})
	e := rig.Invoke(rig.Spec, "conway", "alice", map[string]any{"triggered_by": c.Address})

	response := rig.LensesResponse(rig.Spec, "bob")
	if response.Code != http.StatusOK {
		t.Fatalf("bob's read: status=%d body=%s", response.Code, response.Body.String())
	}
	t.Logf("bob's read: %s", response.Body.String())
	for _, absent := range []string{hidden.ID, d.ID} {
		if strings.Contains(response.Body.String(), absent) {
			t.Errorf("bob's read names %s, which he may reach only through alice's own lens", absent)
		}
	}
	bobs := apitest.DecodeBody[graph.NodeLensesForTest](t, response)
	if got := testserver.ReadAddresses(bobs.Lenses); !slices.Equal(got, []string{a.Address, c.Address, e.Address}) {
		t.Fatalf("bob reads the lenses %v, want A, C and E", got)
	}
	if lens := bobs.Lenses[0]; len(lens.Triggered) != 0 || len(lens.TriggeredBy) != 0 {
		t.Errorf("bob reads A triggering %v and triggered by %v, want neither: H is alice's", lens.Triggered, lens.TriggeredBy)
	}
	if lens := bobs.Lenses[1]; len(lens.TriggeredBy) != 0 || !slices.Equal(lens.Triggered, []string{e.Address}) {
		t.Errorf("bob reads C triggered by %v and triggering %v, want triggering E alone", lens.TriggeredBy, lens.Triggered)
	}
	if len(bobs.Chains) != 1 || !slices.Equal(testserver.ReadAddresses(bobs.Chains[0].Lenses), []string{c.Address, e.Address}) {
		t.Fatalf("bob reads the chains %+v, want C and E alone", bobs.Chains)
	}

	alices := rig.Lenses(rig.Spec, "alice")
	if got := testserver.ReadAddresses(alices.Lenses); !slices.Equal(got, []string{a.Address, hidden.Address, c.Address, e.Address}) {
		t.Fatalf("alice reads the lenses %v, want A, H, C and E", got)
	}
	if lens := alices.Lenses[1]; lens.Visibility != graphstore.VisibilityAuthor || !slices.Equal(lens.TriggeredBy, []string{a.Address}) ||
		!slices.Equal(lens.Triggered, []string{c.Address, d.Address}) {
		t.Errorf("alice reads H as %+v, want hers alone, triggered by A and triggering C and D", lens)
	}
	if len(alices.Chains) != 1 {
		t.Fatalf("alice reads %d chains, want one", len(alices.Chains))
	}
	chain := alices.Chains[0]
	if got, want := testserver.ReadAddresses(chain.Lenses), []string{a.Address, hidden.Address, c.Address, d.Address, e.Address}; !slices.Equal(got, want) || chain.StoppedAt != nil {
		t.Fatalf("alice reads the chain %v stopped at %v, want %v whole", got, chain.StoppedAt, want)
	}
	if on := testserver.LensNamed(t, chain.Lenses, d.Address).On; on == nil || *on != rig.Requirement {
		t.Errorf("D answers it stands on %v, want the requirement %s", on, rig.Requirement)
	}

	for _, read := range []struct {
		login string
		want  []string
	}{{"bob", nil}, {"alice", []string{hidden.Address}}} {
		onC := rig.Lenses(c.Address, read.login)
		if onC.Lens == nil || onC.Lens.Address != c.Address || onC.On.Kind != graphstore.KindLens {
			t.Fatalf("%s's read on C answers the node %+v and the lens %+v", read.login, onC.On, onC.Lens)
		}
		if !slices.Equal(onC.Lens.TriggeredBy, read.want) {
			t.Errorf("%s reads C triggered by %v, want %v", read.login, onC.Lens.TriggeredBy, read.want)
		}
		if !slices.Equal(onC.Lens.Triggered, []string{e.Address}) {
			t.Errorf("%s reads C triggering %v, want E", read.login, onC.Lens.Triggered)
		}
		if onC.Lens.On == nil || *onC.Lens.On != rig.Spec || len(onC.Lenses) != 0 {
			t.Errorf("%s's read on C answers it stands on %v with the lenses %v on it, want the spec and none", read.login, onC.Lens.On, testserver.ReadAddresses(onC.Lenses))
		}
	}
}

func TestALensOnAFindingGoesGoneWithTheFinding(t *testing.T) {
	t.Parallel()
	rig := testserver.NewReasoningRig(t)
	parent := rig.Invoke(rig.Spec, "trade-off", "alice", map[string]any{"findings": []string{"A finding a lens looks at."}})
	finding := parent.Findings[0].Address
	onFinding := rig.Invoke(finding, "botec", "alice", nil)
	if read := rig.Lenses(onFinding.Address, "alice"); read.Lens == nil || read.Lens.On == nil || *read.Lens.On != finding {
		t.Fatalf("the lens on the finding reads %+v before the finding's lens is gone, want it on %s", read.Lens, finding)
	}

	rig.WriteState(parent.Address, graphstore.StateGone)
	if state := testserver.StoredNodeOf(t, rig.Database, onFinding.Address).State; state != graphstore.StateGone {
		t.Errorf("the lens on the finding %s is %s once the finding's lens is gone, want gone with the finding", onFinding.Address, state)
	}
	testserver.RequireReadsAsALensNobodyWrote(t, func(read, status, login string) string {
		return fmt.Sprintf("%s's %s once the finding's lens is gone answers %s, want 404 NOT_FOUND as for a lens nobody wrote", login, read, status)
	}, testserver.LensReader{Login: "alice", As: rig.As(), Lens: onFinding})
	apitest.RequireGoneRefused(t, "overtaken on the lens on the gone finding",
		apitest.WriteStateAs(t, rig.Handler, rig.Issue, onFinding.Address, graphstore.StateOvertaken, "alice"), onFinding.Address)
}

func TestATriggerPointsOnlyAtALensInvokedBefore(t *testing.T) {
	t.Parallel()
	rig := testserver.NewReasoningRig(t)
	ctx := context.Background()
	a := rig.Invoke(rig.Spec, "trade-off", "alice", nil)
	b := rig.Invoke(rig.Spec, graphstore.LensKindPreMortem, "alice", map[string]any{"triggered_by": a.Address})
	c := rig.Invoke(rig.Spec, "botec", "alice", nil)
	pointer := func(lens issues.LensInvokedForTest, body map[string]any) *httptest.ResponseRecorder {
		body["kind"] = graphstore.TupleTriggeredBy
		return rig.Post(apitest.NodePath("lens/"+lens.ID, "pointers"), body, "alice")
	}
	_, triggers := rig.Counts(graphstore.KindLens, graphstore.TupleTriggeredBy)
	refusals := func(when string) {
		t.Helper()
		for _, refused := range []struct {
			name      string
			response  *httptest.ResponseRecorder
			near, far string
		}{
			{"a trigger of B by A", pointer(a, map[string]any{"action": issuekit.PointerAppendForTest, "to": b.Address}), a.Address, b.Address},
			{"a retarget of B's trigger from A to C", pointer(b, map[string]any{"action": issuekit.PointerRetargetForTest, "from": a.Address, "to": c.Address}),
				b.Address, c.Address},
			{"a trigger of B by itself", pointer(b, map[string]any{"action": issuekit.PointerAppendForTest, "to": b.Address}), b.Address, b.Address},
		} {
			answer := apitest.RequireRefusedNaming(t, refused.name+" "+when, refused.response, http.StatusBadRequest, "INVALID_POINTER",
				graphstore.TupleTriggeredBy)
			if !graphstoretest.NamesInOrder(answer.Error, refused.near, refused.far) {
				t.Errorf("%s %s is refused %q, want it to name %s and then %s", refused.name, when, answer.Error, refused.near, refused.far)
			}
		}
		if _, after := rig.Counts(graphstore.KindLens, graphstore.TupleTriggeredBy); after != triggers {
			t.Errorf("the store holds %d triggered_by tuples %s, and held %d before", after, when, triggers)
		}
		if got := rig.Current(graphstore.KindLens, a.ID, graphstore.TupleTriggeredBy); len(got) != 0 {
			t.Errorf("A holds triggered_by %v %s, want none", got, when)
		}
		if got := rig.Current(graphstore.KindLens, b.ID, graphstore.TupleTriggeredBy); !slices.Equal(got, []string{"lens/" + a.ID}) {
			t.Errorf("B holds triggered_by %v %s, want A alone", got, when)
		}
	}
	refusals("before A moves")

	place := rig.Current(graphstore.KindLens, a.ID, graphstore.TuplePartOf)
	if len(place) != 1 || !strings.HasPrefix(place[0], graphstore.KindArtifact+"/") {
		t.Fatalf("A stands on %v, want the spec", place)
	}
	spec := strings.TrimPrefix(place[0], graphstore.KindArtifact+"/")
	apitest.MovePartOf(t, rig.Database, rig.Issue, graphstore.KindLens, a.ID, refs.BlockNodeKind, rig.RequirementNode, false)
	apitest.MovePartOf(t, rig.Database, rig.Issue, graphstore.KindLens, a.ID, graphstore.KindArtifact, spec, false)
	var first, newest, placedC int64
	if err := rig.Database.Pool.QueryRow(ctx, `
		select (select min(seq) from graph_tuples where from_kind = $1 and from_id = $2 and kind = $4),
		       (select max(seq) from graph_tuples where from_kind = $1 and from_id = $2 and kind = $4),
		       (select max(seq) from graph_tuples where from_kind = $1 and from_id = $3 and kind = $4)
	`, graphstore.KindLens, a.ID, c.ID, graphstore.TuplePartOf).Scan(&first, &newest, &placedC); err != nil {
		t.Fatalf("read the seq of A's part_of tuples and of C's: %v", err)
	}
	if first >= placedC || newest <= placedC {
		t.Fatalf("A's first part_of is at %d, its newest at %d, and C's at %d: want A invoked first and placed last", first, newest, placedC)
	}
	read := rig.Lenses(rig.Spec, "alice")
	if got, want := testserver.ReadAddresses(read.Lenses), []string{a.Address, b.Address, c.Address}; !slices.Equal(got, want) {
		t.Fatalf("after A's move the spec answers the lenses %v, want %v in the order invoked", got, want)
	}
	refusals("after A moved to the requirement and back")

	if taken := pointer(c, map[string]any{"action": issuekit.PointerAppendForTest, "to": b.Address}); taken.Code != http.StatusOK {
		t.Fatalf("a trigger of C by B: status=%d body=%s", taken.Code, taken.Body.String())
	}
	read = rig.Lenses(rig.Spec, "alice")
	if len(read.Chains) != 1 {
		t.Fatalf("the spec answers %d chains, want one", len(read.Chains))
	}
	if got, want := testserver.ReadAddresses(read.Chains[0].Lenses), []string{a.Address, b.Address, c.Address}; !slices.Equal(got, want) || read.Chains[0].StoppedAt != nil {
		t.Fatalf("the spec answers the chain %v stopped at %v, want %v whole", got, read.Chains[0].StoppedAt, want)
	}
}

func TestALensChainOfSixtyIsCutAtFifty(t *testing.T) {
	t.Parallel()
	rig := testserver.NewReasoningRig(t)
	stacked := rig.InvokeChain(rig.Requirement, 60, true)
	read := rig.Lenses(rig.Requirement, "alice")
	if got := testserver.ReadAddresses(read.Lenses); !slices.Equal(got, []string{stacked[0].Address}) {
		t.Fatalf("the requirement holds the lenses %v, want the first of the chain alone", got)
	}
	if len(read.Chains) != 1 {
		t.Fatalf("the requirement's read answers %d chains, want one", len(read.Chains))
	}
	chain := read.Chains[0]
	t.Logf("the stacked chain lists %d lenses and stops at %v", len(chain.Lenses), chain.StoppedAt)
	if got, want := testserver.ReadAddresses(chain.Lenses), invokedAddresses(stacked[:graph.LensChainDepthForTest]); !slices.Equal(got, want) {
		t.Fatalf("the stacked chain lists %d lenses %v, want the first %d in the order invoked", len(got), got, graph.LensChainDepthForTest)
	}
	if chain.StoppedAt == nil || *chain.StoppedAt != stacked[graph.LensChainDepthForTest].Address {
		t.Fatalf("the stacked chain stops at %v, want the fifty-first lens %s", chain.StoppedAt, stacked[graph.LensChainDepthForTest].Address)
	}
	for index, lens := range chain.Lenses {
		want := rig.Requirement
		if index > 0 {
			want = stacked[index-1].Address
		}
		if lens.On == nil || *lens.On != want {
			t.Fatalf("lens %d of the stacked chain answers it stands on %v, want %s", index+1, lens.On, want)
		}
	}

	flat := rig.InvokeChain(rig.Paragraph, 60, false)
	read = rig.Lenses(rig.Paragraph, "alice")
	if got := testserver.ReadAddresses(read.Lenses); !slices.Equal(got, invokedAddresses(flat)) {
		t.Fatalf("the paragraph holds %d lenses, want the sixty in the order invoked", len(got))
	}
	listed, past := 0, invokedAddresses(flat[graph.LensChainDepthForTest:])
	for index, chain := range read.Chains {
		listed += len(chain.Lenses)
		for _, lens := range chain.Lenses {
			if at := slices.Index(past, lens.Address); at >= 0 {
				t.Errorf("chain %d of the paragraph's read, of %d lenses, holds %s, lens %d of the chain of sixty, past the cut at %d",
					index+1, len(chain.Lenses), lens.Address, graph.LensChainDepthForTest+at+1, graph.LensChainDepthForTest)
			}
		}
	}
	if listed != graph.LensChainDepthForTest || len(read.Chains) != 1 {
		t.Fatalf("the paragraph's read lists %d lenses across %d chains, want %d in one chain: a lens past the cut begins no chain of its own",
			listed, len(read.Chains), graph.LensChainDepthForTest)
	}
	if got := testserver.ReadAddresses(read.Chains[0].Lenses); !slices.Equal(got, invokedAddresses(flat[:graph.LensChainDepthForTest])) ||
		read.Chains[0].StoppedAt == nil || *read.Chains[0].StoppedAt != flat[graph.LensChainDepthForTest].Address {
		t.Fatalf("the flat chain lists %d lenses stopped at %v, want the first fifty stopped at %s", len(got), read.Chains[0].StoppedAt, flat[graph.LensChainDepthForTest].Address)
	}
}

func TestABackwardLensChainOfAHundredAndTwentyAnswersFiftyInAll(t *testing.T) {
	t.Parallel()
	rig := testserver.NewReasoningRig(t)
	invoked := make([]issues.LensInvokedForTest, 0, 120)
	for range cap(invoked) {
		invoked = append(invoked, rig.Invoke(rig.Paragraph, "botec", "alice", nil))
	}
	from, to := make([]string, 0, len(invoked)-1), make([]string, 0, len(invoked)-1)
	for index, lens := range invoked[:len(invoked)-1] {
		from, to = append(from, lens.ID), append(to, invoked[index+1].ID)
	}
	if _, err := rig.Database.Pool.Exec(context.Background(), `
		insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
		select $1, pair.from_id, $2, $1, pair.to_id, now(), '{"kind":"user","id":"alice"}', $5, true
		from unnest($3::text[], $4::text[]) with ordinality as pair(from_id, to_id, position)
		order by pair.position
	`, graphstore.KindLens, graphstore.TupleTriggeredBy, from, to, graphstore.NoEvent); err != nil {
		t.Fatalf("point each lens but the last at the one invoked after it: %v", err)
	}
	read := rig.Lenses(rig.Paragraph, "alice")
	addresses := invokedAddresses(invoked)
	if got := testserver.ReadAddresses(read.Lenses); !slices.Equal(got, addresses) {
		t.Fatalf("the paragraph holds %d lenses, want the %d in the order invoked", len(got), len(invoked))
	}
	numbered := func(address *string) int {
		if address == nil {
			return 0
		}
		return slices.Index(addresses, *address) + 1
	}
	listed := 0
	for index, chain := range read.Chains {
		listed += len(chain.Lenses)
		t.Logf("chain %d lists %d lenses, lens %d to lens %d, and stops at lens %d (0: none)", index+1, len(chain.Lenses),
			numbered(&chain.Lenses[0].Address), numbered(&chain.Lenses[len(chain.Lenses)-1].Address), numbered(chain.StoppedAt))
	}
	if listed != graph.LensChainDepthForTest || len(read.Chains) != 1 {
		t.Fatalf("the paragraph's read lists %d lenses across %d chains, want %d in one chain: a lens past the cut begins no chain of its own",
			listed, len(read.Chains), graph.LensChainDepthForTest)
	}
	cut := len(invoked) - graph.LensChainDepthForTest
	chain := read.Chains[0]
	if got := testserver.ReadAddresses(chain.Lenses); !slices.Equal(got, addresses[cut:]) || numbered(chain.StoppedAt) != cut {
		t.Fatalf("the chain lists %d lenses and stops at lens %d, want lens %d to lens %d stopped at lens %d",
			len(got), numbered(chain.StoppedAt), cut+1, len(invoked), cut)
	}
}

func TestALensChainOfExactlyFiftyIsListedWhole(t *testing.T) {
	t.Parallel()
	rig := testserver.NewReasoningRig(t)
	for _, shape := range []struct {
		name, on string
		stacked  bool
	}{{"flat", rig.Spec, false}, {"stacked", rig.Requirement, true}} {
		invoked := rig.InvokeChain(shape.on, graph.LensChainDepthForTest, shape.stacked)
		read := rig.Lenses(shape.on, "alice")
		if len(read.Chains) != 1 {
			t.Fatalf("the %s chain's read answers %d chains, want one", shape.name, len(read.Chains))
		}
		chain := read.Chains[0]
		t.Logf("the %s chain lists %d lenses and stops at %v", shape.name, len(chain.Lenses), chain.StoppedAt)
		if got := testserver.ReadAddresses(chain.Lenses); !slices.Equal(got, invokedAddresses(invoked)) || chain.StoppedAt != nil {
			t.Fatalf("the %s chain lists %d lenses stopped at %v, want all %d with no stop", shape.name, len(got), chain.StoppedAt, graph.LensChainDepthForTest)
		}
	}
}

func TestALensReadOfANodeNobodyMaySeeAnswersNotFound(t *testing.T) {
	t.Parallel()
	rig := testserver.NewReasoningRig(t)
	hidden := rig.Invoke(rig.Spec, "trade-off", "alice", map[string]any{"visibility": graphstore.VisibilityAuthor})
	written := rig.Post("/constraints", map[string]any{"standard": "A rule she keeps", "reference": "her notes", "visibility": graphstore.VisibilityAuthor}, "alice")
	if written.Code != http.StatusCreated {
		t.Fatalf("write alice's constraint: status=%d body=%s", written.Code, written.Body.String())
	}
	constraint := apitest.DecodeBody[issues.ConstraintReadForTest](t, written)
	nobodys := "dispatch://lens/" + uuid.NewString()

	bodies := map[string]string{}
	for _, address := range []string{
		hidden.Address, nobodys, constraint.Address, "dispatch://constraint/" + uuid.NewString(),
		"dispatch://NOPE-404/spec", "no address at all",
	} {
		response := rig.LensesResponse(address, "bob")
		apitest.RequireRefusedNaming(t, "bob's read on "+address, response, http.StatusNotFound, "NOT_FOUND", address)
		bodies[address] = strings.ReplaceAll(response.Body.String(), address, "<on>")
	}
	for address, body := range bodies {
		if body != bodies[nobodys] {
			t.Errorf("bob's read on %s answers %s, and one on a lens nobody holds %s: want the same words but the address", address, body, bodies[nobodys])
		}
	}

	own := rig.Lenses(hidden.Address, "alice")
	if own.Lens == nil || own.Lens.Address != hidden.Address || own.Lens.Visibility != graphstore.VisibilityAuthor ||
		own.On.Visibility != graphstore.VisibilityAuthor {
		t.Fatalf("alice's read of her own lens answers the node %+v and the lens %+v", own.On, own.Lens)
	}
	if bobs := rig.Lenses(rig.Spec, "bob"); len(bobs.Lenses) != 0 || len(bobs.Chains) != 0 || bobs.Lenses == nil || bobs.Chains == nil {
		t.Errorf("bob reads the spec's lenses %v and chains %v, want two empty lists", testserver.ReadAddresses(bobs.Lenses), bobs.Chains)
	}
	apitest.RequireRefusedNaming(t, "a read on nothing", rig.LensesResponse("", "bob"), http.StatusBadRequest, "INVALID_QUERY", "on")
}

func TestAPrivateProjectsLensesAnswerAsOnAMissingNode(t *testing.T) {
	t.Parallel()
	rig := testserver.NewReasoningRig(t)
	const verdict, finding, heading = "Keep the cobaltlantern.", "The cobaltlantern costs twice.", "The cobaltlantern goes out."
	lens := rig.Invoke(rig.Spec, "trade-off", "alice", map[string]any{"verdict": verdict, "findings": []string{finding}})
	premortem := rig.Invoke(rig.Spec, graphstore.LensKindPreMortem, "alice", map[string]any{"triggered_by": lens.Address})
	if risk := rig.Post("/risks", map[string]any{
		"lens": premortem.Address, "heading": heading, "early_warning": "It flickers.", "prevention": "Fill it.", "prevented_by": rig.Check,
	}, "alice"); risk.Code != http.StatusCreated {
		t.Fatalf("write the risk: status=%d body=%s", risk.Code, risk.Body.String())
	}
	testserver.SeedMember(t, rig.Database, rig.Deps, "bob", "full", "")
	testserver.SeedMember(t, rig.Database, rig.Deps, "carol@example.com", "full", "RSN")
	testserver.MakeProjectPrivate(t, rig.Database, rig.Deps, "RSN")

	on := func(address, login string) *httptest.ResponseRecorder {
		return rig.LensesV2Response(url.Values{"on": {address}}, login)
	}
	chain := func(address, login string) *httptest.ResponseRecorder {
		return rig.LensesV2Response(url.Values{"chain": {address}}, login)
	}
	noLens := "dispatch://lens/" + uuid.NewString()
	for name, read := range map[string]struct {
		send            func(address, login string) *httptest.ResponseRecorder
		hidden, missing string
	}{
		"v1 on the spec": {rig.LensesResponse, rig.Spec, "dispatch://NOPE-404/spec"},
		"v2 on the spec": {on, rig.Spec, "dispatch://NOPE-404/spec"},
		"v2 of a chain":  {chain, premortem.Address, noLens},
	} {
		member := read.send(read.hidden, "carol@example.com")
		for _, held := range []string{verdict, finding, heading, rig.Check} {
			if member.Code != http.StatusOK || !strings.Contains(member.Body.String(), held) {
				t.Errorf("%s, a member of the project: status=%d, want %q in %s", name, member.Code, held, member.Body.String())
			}
		}
		outsider, absent := read.send(read.hidden, "bob"), read.send(read.missing, "bob")
		if absent.Code != http.StatusNotFound {
			t.Errorf("%s, of a node nobody holds: status=%d, want 404: %s", name, absent.Code, absent.Body.String())
		}
		for _, difference := range apitest.AnswerDifferences(outsider, absent, strings.NewReplacer(read.missing, read.hidden)) {
			t.Errorf("%s, a full member off its list: %s", name, difference)
		}
	}
	for _, address := range []string{lens.Address, premortem.Address} {
		if member := rig.LensesResponse(address, "carol@example.com"); member.Code != http.StatusOK {
			t.Errorf("a member's read on %s: status=%d body=%s", address, member.Code, member.Body.String())
		}
		for _, difference := range apitest.AnswerDifferences(rig.LensesResponse(address, "bob"), rig.LensesResponse(noLens, "bob"), strings.NewReplacer(noLens, address)) {
			t.Errorf("v1 on %s, a full member off its list: %s", address, difference)
		}
	}
}
