//go:build testhooks

package documents_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph/graphkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"

	"github.com/sjawhar/envoy/internal/dispatch/api/documents"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func sameMakerAndChange(a, b model.GraphNode) bool {
	madeAt := a.MadeAt == nil && b.MadeAt == nil || a.MadeAt != nil && b.MadeAt != nil && a.MadeAt.Equal(*b.MadeAt)
	return madeAt && reflect.DeepEqual(a.MadeBy, b.MadeBy) && reflect.DeepEqual(a.ChangedBy, b.ChangedBy)
}

func TestTheStateRouteWritesAnOwedSpecsDecisionAndRefusesItsOtherBlocks(t *testing.T) {
	t.Parallel()
	apitest.OnEachNodeRoutes(t, theStateRouteWritesAnOwedSpecsDecisionAndRefusesItsOtherBlocksOn)
}

func theStateRouteWritesAnOwedSpecsDecisionAndRefusesItsOtherBlocksOn(t *testing.T, routes apitest.NodeRoutes) {
	t.Parallel()
	rig := testserver.NewOwedSpecRig(t)
	rig.Routes = routes
	decided := apitest.WantStatus(t, "proposed on the owed version's decision d1",
		routes.WriteStateAs(t, rig.Handler, rig.Issue, rig.Address("d1"), graphstore.StateProposed, "alice"), http.StatusOK)
	before := apitest.DecodeBody[issues.NodeStateWrittenForTest](t, decided)
	rig.RequireOwed("proposed on the owed version's requirement r1", routes.WriteStateAs(t, rig.Handler, rig.Issue, rig.Address("r1"), graphstore.StateProposed, "alice"))
	rig.RequireOwed("proposed on the owed version's check k1", routes.WriteStateAs(t, rig.Handler, rig.Issue, rig.Address("k1"), graphstore.StateProposed, "alice"))

	rig.Reconcile()
	apitest.WantStatus(t, "proposed on r1 once indexed", routes.WriteStateAs(t, rig.Handler, rig.Issue, rig.Address("r1"), graphstore.StateProposed, "alice"), http.StatusOK)
	after := apitest.DecodeBody[issues.NodeStateWrittenForTest](t, apitest.WantStatus(t, "proposed on d2 once indexed",
		routes.WriteStateAs(t, rig.Handler, rig.Issue, rig.Address("d2"), graphstore.StateProposed, "alice"), http.StatusOK))
	if before.Node.Address != rig.Address("d1") || after.Node.Address != rig.Address("d2") ||
		before.Node.Kind != after.Node.Kind || before.Node.State != after.Node.State ||
		before.Node.Visibility != after.Node.Visibility || before.Previous != after.Previous {
		t.Fatalf("d1 while owed answers %+v, and d2 once indexed %+v: want the same answer but the address", before, after)
	}
}

func TestAWriteOnABlockTheOwedVersionDroppedIsRefused(t *testing.T) {
	t.Parallel()
	apitest.OnEachNodeRoutes(t, aWriteOnABlockTheOwedVersionDroppedIsRefusedOn)
}

func aWriteOnABlockTheOwedVersionDroppedIsRefusedOn(t *testing.T, routes apitest.NodeRoutes) {
	t.Parallel()
	rig := testserver.NewOwedSpecRig(t)
	rig.Routes = routes
	ctx := context.Background()
	node := rig.RefKey + "#r9"
	var rows int
	if err := rig.Database.Pool.QueryRow(ctx, `select count(*) from document_blocks where node_id = $1`, node).Scan(&rows); err != nil || rows != 1 {
		t.Fatalf("document_blocks holds %d rows of r9 (%v), want version 1's row standing", rows, err)
	}
	rig.RequireOwed("proposed on r9, which the owed version dropped", routes.WriteStateAs(t, rig.Handler, rig.Issue, rig.Address("r9"), graphstore.StateProposed, "alice"))
	var state string
	if err := rig.Database.Pool.QueryRow(ctx, `select state from graph_nodes where kind = $1 and id = $2`, refs.BlockNodeKind, node).Scan(&state); err != nil || state != graphstore.StateLive {
		t.Fatalf("r9's node is %q (%v) after the refused write, want live, as version 1 left it", state, err)
	}

	rig.Reconcile()
	apitest.RequireRefusedNaming(t, "proposed on r9 once indexed", routes.WriteStateAs(t, rig.Handler, rig.Issue, rig.Address("r9"), graphstore.StateProposed, "alice"),
		http.StatusConflict, "NODE_GONE")
}

func TestANewBlockOfASpecThatShrankAnswersOnceThePassRan(t *testing.T) {
	t.Parallel()
	rig := testserver.NewOwedSpecRig(t)
	upload := func(spec string) apitest.UploadedArtifact {
		return apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+rig.Issue, "spec.md", spec)
	}
	// An upload may delete as many as 4,000 blocks itself.
	rig.Owed = upload(strings.Repeat("- x\n", 2*apitest.ItemsOverTheBlockBound)).Version.Number
	rig.Reconcile()
	shrunk := upload(":::requirement{#r1}\nEvery write is idempotent.\n:::\n")
	apitest.WantStatus(t, "an edit of the spec that shrank",
		rig.InsertIn(rig.SpecID, "end", ":::requirement{#r8}\nEvery read names its version.\n:::\n"), http.StatusOK)
	rig.Owed = shrunk.Version.Number + 1
	propose := func() *httptest.ResponseRecorder {
		return apitest.WriteStateAs(t, rig.Handler, rig.Issue, rig.Address("r8"), graphstore.StateProposed, "alice")
	}
	rig.RequireOwed("proposed on the requirement that the edit added", propose())

	rig.Reconcile()
	apitest.WantStatus(t, "proposed on it once the pass ran", propose(), http.StatusOK)
}

func TestAnOwedSpecsBlockIsNotFoundForACallerWhoMayNotSeeIt(t *testing.T) {
	t.Parallel()
	apitest.OnEachNodeRoutes(t, anOwedSpecsBlockIsNotFoundForACallerWhoMayNotSeeItOn)
}

func anOwedSpecsBlockIsNotFoundForACallerWhoMayNotSeeItOn(t *testing.T, routes apitest.NodeRoutes) {
	t.Parallel()
	rig := testserver.NewOwedSpecRig(t)
	rig.Routes = routes
	other := testserver.CreateProjectIssue(t, rig.Handler, "OWED", "Another issue of the project", ":::requirement{#r7}\nAnother issue's requirement.\n:::\n")
	requireNodeNotFound := func(name, key string, response *httptest.ResponseRecorder) {
		t.Helper()
		if text := apitest.RequireRefusedNaming(t, name, response, http.StatusNotFound, "NOT_FOUND").Error; text != graphkit.NodeNotFoundForTest(key, rig.Address("r1")).Error() {
			t.Fatalf("%s: 404 %q, want the words of a node nobody holds, %q", name, text, graphkit.NodeNotFoundForTest(key, rig.Address("r1")).Error())
		}
	}
	apitest.WithHiddenDocument(t, rig.Database, rig.RefKey, func() {
		requireNodeNotFound("bob's proposed on r1 of the spec alice keeps to herself", rig.Issue,
			routes.WriteStateAs(t, rig.Handler, rig.Issue, rig.Address("r1"), graphstore.StateProposed, "bob"))
		rig.RequireOwed("alice's proposed on r1 of her own spec", routes.WriteStateAs(t, rig.Handler, rig.Issue, rig.Address("r1"), graphstore.StateProposed, "alice"))
	})
	requireNodeNotFound("proposed on r1 under another issue", other,
		routes.WriteStateAs(t, rig.Handler, other, rig.Address("r1"), graphstore.StateProposed, "alice"))
}

func TestAnOwedDecisionWhoseVersionCannotBeReadAsksForARetry(t *testing.T) {
	t.Parallel()
	rig := testserver.NewOwedSpecRig(t)
	if _, err := rig.Database.Pool.Exec(t.Context(), `update artifact_versions set markdown = $3 where artifact_id = $1 and number = $2`,
		rig.SpecID, rig.Owed, apitest.TourNewerContentVersion); err != nil {
		t.Fatalf("leave a version of a newer build: %v", err)
	}
	rig.RequireOwed("a read of the owed version's decision d1", apitest.ReferencesAt(t, rig.Handler, "to", rig.Address("d1"), "alice"))
}

func TestThePointerRouteReadsAnOwedSpecsDecisionAndRefusesItsOtherBlocks(t *testing.T) {
	t.Parallel()
	apitest.OnEachNodeRoutes(t, thePointerRouteReadsAnOwedSpecsDecisionAndRefusesItsOtherBlocksOn)
}

func thePointerRouteReadsAnOwedSpecsDecisionAndRefusesItsOtherBlocksOn(t *testing.T, routes apitest.NodeRoutes) {
	t.Parallel()
	rig := testserver.NewOwedSpecRig(t)
	rig.Routes = routes
	constraint := apitest.DecodeBody[issues.ConstraintReadForTest](t, apitest.WantStatus(t, "write a constraint", rig.Post("/constraints",
		map[string]any{"standard": "RFC 9110", "reference": "section 9.2.2"}, "alice"), http.StatusCreated))
	premortem := apitest.DecodeBody[issues.LensInvokedForTest](t, apitest.WantStatus(t, "invoke a pre-mortem on the issue", rig.Post("/lenses",
		map[string]any{"on": "dispatch://" + rig.Issue, "kind": graphstore.LensKindPreMortem}, "alice"), http.StatusCreated))
	risk := apitest.DecodeBody[issues.RiskWrittenForTest](t, apitest.WantStatus(t, "write a risk under it", rig.Post("/risks", map[string]any{
		"lens": premortem.Address, "heading": "A write runs twice.", "early_warning": "Rows double.", "prevention": "Key every write.",
	}, "alice"), http.StatusCreated))
	constrained := func(from string) *httptest.ResponseRecorder {
		return rig.Post(apitest.NodePath(from, "pointers"), map[string]any{
			"kind": graphstore.TupleConstrainedBy, "action": issuekit.PointerAppendForTest, "to": constraint.Address,
		}, "alice")
	}
	prevented := func(check string) *httptest.ResponseRecorder {
		return rig.Post(apitest.NodePath(risk.Address, "pointers"), map[string]any{
			"kind": graphstore.TuplePreventedBy, "action": issuekit.PointerAppendForTest, "to": check,
		}, "alice")
	}
	retargeted := func(from string) *httptest.ResponseRecorder {
		return rig.Post(apitest.NodePath(risk.Address, "pointers"), map[string]any{
			"kind": graphstore.TuplePreventedBy, "action": issuekit.PointerRetargetForTest, "from": from, "to": rig.Address("d0"),
		}, "alice")
	}
	apitest.RequireRefusedNaming(t, "a constrained_by out of the owed version's decision d1", constrained(rig.Address("d1")), http.StatusBadRequest, "INVALID_POINTER")
	rig.RequireOwed("a constrained_by out of the owed version's requirement r1", constrained(rig.Address("r1")))
	rig.RequireOwed("a prevented_by to the owed version's check k1", prevented(rig.Address("k1")))
	rig.RequireOwed("a retarget from the owed version's check k1", retargeted(rig.Address("k1")))

	rig.Reconcile()
	apitest.WantStatus(t, "a constrained_by out of r1 once indexed", constrained(rig.Address("r1")), http.StatusOK)
	written := apitest.DecodeBody[issues.PointerWrittenForTest](t, apitest.WantStatus(t, "a prevented_by to k1 once indexed", prevented(rig.Address("k1")), http.StatusOK))
	if written.To.Address != rig.Address("k1") {
		t.Fatalf("the prevented_by once indexed is at %+v, want k1 at %s", written.To, rig.Address("k1"))
	}
	apitest.RequireRefusedNaming(t, "a retarget from d2, to which the risk holds no prevented_by", retargeted(rig.Address("d2")),
		http.StatusNotFound, "NOT_FOUND", graphstore.ErrPointerNotHeld.Error())
	apitest.RequireRefusedNaming(t, "a constrained_by out of d2 once indexed", constrained(rig.Address("d2")), http.StatusBadRequest, "INVALID_POINTER")
}

func TestThePremortemConversionRefusesAnOwedSpecsCheck(t *testing.T) {
	t.Parallel()
	rig := testserver.NewOwedSpecRig(t)
	capture := apitest.ReadPremortemCapture(t)
	document := apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+rig.Issue, "graph-premortem.md", capture.Document.Markdown)
	convert := func(check string, dryRun bool) *httptest.ResponseRecorder {
		entries := make([]map[string]any, 0, 11)
		for risk := range 11 {
			checks := []string{}
			if risk == 0 {
				checks = []string{check}
			}
			entries = append(entries, map[string]any{"risk": risk, "checks": checks, "reason": fmt.Sprintf("Risk %d's checks.", risk)})
		}
		return rig.Post("/artifacts/"+document.Artifact.Slug+"/premortem-convert", map[string]any{"prevented_by": entries, "dry_run": dryRun}, "alice")
	}
	storeCounts := func() (counts [2]int) {
		t.Helper()
		if err := rig.Database.Pool.QueryRow(context.Background(),
			`select (select count(*) from graph_nodes), (select count(*) from graph_tuples)`).Scan(&counts[0], &counts[1]); err != nil {
			t.Fatalf("count the store's nodes and tuples: %v", err)
		}
		return counts
	}
	stored := storeCounts()
	for _, dryRun := range []bool{true, false} {
		name := fmt.Sprintf("a conversion with dry_run %t whose risk 0 names the owed version's check k1", dryRun)
		if text := rig.RequireOwed(name, convert(rig.Address("k1"), dryRun)).Error; !strings.HasPrefix(text, "prevented_by entry 1 (risk 0): ") {
			t.Fatalf("%s: the 409 reads %q, want it naming entry 1 and risk 0", name, text)
		}
		if after := storeCounts(); after != stored {
			t.Fatalf("%s left %v nodes and tuples, want the %v it found", name, after, stored)
		}
	}
	apitest.RequireRefusedNaming(t, "a conversion whose risk 0 names the owed version's decision d1", convert(rig.Address("d1"), true), http.StatusBadRequest, "ARTIFACT_INPUT")

	rig.Reconcile()
	report := apitest.DecodeBody[documents.PremortemReport](t, apitest.WantStatus(t, "a conversion naming k1 once indexed", convert(rig.Address("k1"), true), http.StatusOK))
	if len(report.Risks) == 0 || !slices.Equal(report.Risks[0].PreventedBy, []string{rig.Address("k1")}) {
		t.Fatalf("the dry run once indexed answers %+v, want risk 0 prevented by k1 at %s", report.Risks, rig.Address("k1"))
	}
	apitest.RequireRefusedNaming(t, "a conversion naming d2 once indexed", convert(rig.Address("d2"), true), http.StatusBadRequest, "ARTIFACT_INPUT")
}

func TestTheLensReadReadsAnOwedSpecsDecisionAndRefusesItsOtherBlocks(t *testing.T) {
	t.Parallel()
	rig := testserver.NewOwedSpecRig(t)
	read := func(on string) *httptest.ResponseRecorder {
		return apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/v2/lenses?on="+url.QueryEscape(on), nil, "alice")
	}
	invoke := func(on string) {
		t.Helper()
		apitest.WantStatus(t, "a lens on "+on, rig.Post("/lenses", map[string]any{"on": on, "kind": "trade-off"}, "alice"), http.StatusCreated)
	}
	invoke(rig.Address("d1"))
	before := apitest.DecodeBody[graph.NodeLensesForTest](t, apitest.WantStatus(t, "the lens read of the owed version's decision d1", read(rig.Address("d1")), http.StatusOK))
	rig.RequireOwed("the lens read of the owed version's requirement r1", read(rig.Address("r1")))
	rig.RequireOwed("a lens on r1", rig.Post("/lenses", map[string]any{"on": rig.Address("r1"), "kind": "trade-off"}, "alice"))
	rig.RequireOwed("a lens triggered by r1", rig.Post("/lenses", map[string]any{
		"on": "dispatch://" + rig.Issue, "kind": "trade-off", "triggered_by": rig.Address("r1"),
	}, "alice"))
	rig.RequireOwed("a finding under r1", rig.Post(apitest.NodePath(rig.Address("r1"), "findings"), map[string]any{"text": "A finding under a block."}, "alice"))
	rig.RequireOwed("a risk under r1", rig.Post("/risks", map[string]any{
		"lens": rig.Address("r1"), "heading": "A write runs twice.", "early_warning": "Rows double.", "prevention": "Key every write.",
	}, "alice"))

	rig.Reconcile()
	apitest.WantStatus(t, "the lens read of r1 once indexed", read(rig.Address("r1")), http.StatusOK)
	invoke(rig.Address("d2"))
	after := apitest.DecodeBody[graph.NodeLensesForTest](t, apitest.WantStatus(t, "the lens read of d2 once indexed", read(rig.Address("d2")), http.StatusOK))
	if before.On.Address != rig.Address("d1") || after.On.Address != rig.Address("d2") || before.On.Kind != after.On.Kind ||
		before.On.State != after.On.State || before.On.Visibility != after.On.Visibility ||
		len(before.Lenses) != 1 || len(after.Lenses) != 1 {
		t.Fatalf("the lens read of d1 while owed answers %+v with %d lenses, and of d2 once indexed %+v with %d: want the same but the address",
			before.On, len(before.Lenses), after.On, len(after.Lenses))
	}
}

// TestALensReadOfAnOwedBlockOfADeletedDocumentAnswersMissingUntilARestore: a lens read of a decision of a document whose block index is owed answers 404 while the document is deleted, as it answers a block of an indexed deleted document, and answers the decision again once the document is restored.
func TestALensReadOfAnOwedBlockOfADeletedDocumentAnswersMissingUntilARestore(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{
		Settle:               time.Hour,
		DocumentsTestOptions: apitest.DocumentsTestOptions{DocumentDeleteFile: apitest.DocumentDeleteOn(t)},
	})
	issue := apitest.CreateInteractionIssue(t, handler, "OWED", "Notes past the block bound", "The spec of the notes past the block bound.\n")
	owner := "/api/v1/issues/" + issue.Key
	owing := apitest.UploadDocument(t, handler, owner, "owed-notes.md",
		strings.Repeat("- x\n", apitest.ItemsOverTheBlockBound)+"\n:::decision{#d1}\nThe heavy notes decide once.\n:::\n").Artifact
	indexed := apitest.UploadDocument(t, handler, owner, "indexed-notes.md", ":::decision{#d1}\nThe light notes decide once.\n:::\n").Artifact
	apitest.RequireIndexedAt(t, database, indexed.ID, 1)
	blockOf := func(document model.Artifact) string {
		return refs.BlockRef("dispatch://"+issue.Key+"/artifact/"+document.Slug, "d1")
	}
	decision, control := blockOf(owing), blockOf(indexed)
	requireOwed := func(when string) {
		t.Helper()
		listed, err := refs.OwedDocuments(context.Background(), database.Pool, []string{owing.RefKey})
		if err != nil {
			t.Fatalf("%s, read whether the block index of %s is owed: %v", when, owing.RefKey, err)
		}
		if !slices.Equal(listed, []string{owing.RefKey}) {
			held := "no version"
			if version := apitest.BlockIndexVersion(t, database, owing.ID); version != nil {
				held = "version " + strconv.Itoa(*version)
			}
			t.Fatalf("%s, the block index of %s is no longer owed (its row holds %s): a lens read of its d1 takes the indexed read, not OwedBlockNode, so this test holds nothing",
				when, owing.RefKey, held)
		}
	}
	read := func(when, on string) *httptest.ResponseRecorder {
		t.Helper()
		requireOwed("before the lens read of " + on + " " + when)
		response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/lenses?on="+url.QueryEscape(on), nil, "alice")
		requireOwed("after the lens read of " + on + " " + when)
		return response
	}
	lens := apitest.DecodeBody[issues.LensInvokedForTest](t, apitest.WantStatus(t, "a lens on the owed notes' d1",
		apitest.DispatchRequest(t, handler, http.MethodPost, owner+"/lenses", map[string]any{"on": decision, "kind": "trade-off"}, "alice"), http.StatusCreated))
	live := apitest.DecodeBody[graph.NodeLensesForTest](t, apitest.WantStatus(t, "the lens read of the owed notes' d1 while they are live",
		read("while the notes are live", decision), http.StatusOK))
	if live.On.Address != decision || live.On.Kind != refs.BlockNodeKind || len(live.Lenses) != 1 || live.Lenses[0].Address != lens.Address {
		t.Fatalf("the lens read of d1 while the notes are live answers %+v with %d lenses, want d1 at %s with the lens %s",
			live.On, len(live.Lenses), decision, lens.Address)
	}
	apitest.WantStatus(t, "the lens read of the indexed notes' d1 while they are live", read("while the notes are live", control), http.StatusOK)

	for _, document := range []model.Artifact{owing, indexed} {
		apitest.RemovedDocument(t, handler, document.ID)
		requireDeletedBy(t, database, document.ID, "user", "alice")
	}
	missing := apitest.RequireRefusedNaming(t, "the lens read of the indexed notes' d1 while they are deleted",
		read("while the notes are deleted", control), http.StatusNotFound, "NOT_FOUND", control)
	owed := apitest.RequireRefusedNaming(t, "the lens read of the owed notes' d1 while they are deleted",
		read("while the notes are deleted", decision), http.StatusNotFound, "NOT_FOUND", decision)
	if got, want := strings.ReplaceAll(owed.Error, decision, "<d1>"), strings.ReplaceAll(missing.Error, control, "<d1>"); got != want {
		t.Fatalf("the lens read of the owed d1 of the deleted notes is refused %q, want the words of a block of indexed deleted notes, %q", got, want)
	}

	apitest.RestoredDocument(t, handler, owing.ID)
	restored := apitest.DecodeBody[graph.NodeLensesForTest](t, apitest.WantStatus(t, "the lens read of the owed notes' d1 once they are restored",
		read("once the notes are restored", decision), http.StatusOK))
	if restored.On != live.On || len(restored.Lenses) != 1 || restored.Lenses[0].Address != lens.Address {
		t.Fatalf("the lens read of d1 once the notes are restored answers %+v with %d lenses, want %+v with the lens %s, as while they were live",
			restored.On, len(restored.Lenses), live.On, lens.Address)
	}
}

func TestTheReferencesReadReadsAnOwedSpecsDecisionAndRefusesItsOtherBlocks(t *testing.T) {
	t.Parallel()
	rig := testserver.NewOwedSpecRig(t)
	type nodeRead struct {
		Node model.GraphNode `json:"node"`
	}
	v2 := func(address string) *httptest.ResponseRecorder {
		return apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/v2/references?to="+url.QueryEscape(address), nil, "alice")
	}
	before := apitest.DecodeBody[nodeRead](t, apitest.WantStatus(t, "?to= the owed version's decision d1",
		apitest.ReferencesAt(t, rig.Handler, "to", rig.Address("d1"), "alice"), http.StatusOK)).Node
	if before.Kind != refs.BlockNodeKind || before.ID != rig.RefKey+"#d1" || before.BlockID != "d1" || before.Ref != rig.Address("d1") ||
		before.Document != rig.Spec || before.ChangedVersion != rig.Owed || !strings.Contains(before.Text, "The heavy spec decides once.") ||
		len(before.MadeBy) == 0 || before.MadeAt == nil || len(before.ChangedBy) == 0 {
		t.Fatalf("?to= d1 while owed answers %+v, want the block d1 of %s at version %d with its words, its maker and its last change", before, rig.Spec, rig.Owed)
	}
	kept := apitest.DecodeBody[nodeRead](t, apitest.WantStatus(t, "?to= d0, which both versions hold",
		apitest.ReferencesAt(t, rig.Handler, "to", rig.Address("d0"), "alice"), http.StatusOK)).Node
	if kept.ID != rig.RefKey+"#d0" || !strings.Contains(kept.Text, "The spec keeps one decision.") ||
		kept.ChangedVersion != 1 || kept.ParentVersion == nil || *kept.ParentVersion != 1 {
		t.Fatalf("?to= d0 while owed answers %+v, want the block d0 with its words, last changed at version 1, which wrote them", kept)
	}
	if read := apitest.DecodeBody[nodeRead](t, apitest.WantStatus(t, "GET /api/v2/references?to= d1", v2(rig.Address("d1")), http.StatusOK)).Node; read.ID != before.ID {
		t.Fatalf("GET /api/v2/references?to= d1 while owed answers %+v, want the block d1", read)
	}
	rig.RequireOwed("?to= the owed version's requirement r1", apitest.ReferencesAt(t, rig.Handler, "to", rig.Address("r1"), "alice"))
	rig.RequireOwed("?to= r9, which the owed version dropped", apitest.ReferencesAt(t, rig.Handler, "to", rig.Address("r9"), "alice"))
	rig.RequireOwed("GET /api/v2/references?to= r1", v2(rig.Address("r1")))

	rig.Reconcile()
	after := apitest.DecodeBody[nodeRead](t, apitest.WantStatus(t, "?to= d1 once indexed",
		apitest.ReferencesAt(t, rig.Handler, "to", rig.Address("d1"), "alice"), http.StatusOK)).Node
	same := before.Kind == after.Kind && before.ID == after.ID && before.BlockID == after.BlockID && before.Ref == after.Ref &&
		before.Document == after.Document && before.Project == after.Project && before.State == after.State &&
		before.Visibility == after.Visibility && before.ChangedVersion == after.ChangedVersion && before.Text == after.Text &&
		before.IssueKey != nil && after.IssueKey != nil && *before.IssueKey == *after.IssueKey &&
		before.Parent != nil && after.Parent != nil && *before.Parent == *after.Parent &&
		before.ParentVersion != nil && after.ParentVersion != nil && *before.ParentVersion == *after.ParentVersion &&
		sameMakerAndChange(before, after)
	if !same {
		t.Fatalf("?to= d1 while owed answers %+v, and once indexed %+v: want the same node", before, after)
	}
	if after.ChangedVersion != rig.Owed {
		t.Fatalf("?to= d1 once indexed answers changed_version %d, want %d, the version that wrote it", after.ChangedVersion, rig.Owed)
	}
	keptAfter := apitest.DecodeBody[nodeRead](t, apitest.WantStatus(t, "?to= d0 once indexed",
		apitest.ReferencesAt(t, rig.Handler, "to", rig.Address("d0"), "alice"), http.StatusOK)).Node
	if keptAfter.ChangedVersion != kept.ChangedVersion || keptAfter.ParentVersion == nil || *keptAfter.ParentVersion != *kept.ParentVersion ||
		kept.ChangedAt == nil || keptAfter.ChangedAt == nil || !keptAfter.ChangedAt.Equal(*kept.ChangedAt) ||
		len(kept.MadeBy) == 0 || !sameMakerAndChange(kept, keptAfter) {
		t.Fatalf("?to= d0 while owed answers %+v, and once indexed %+v: want the same maker and the same last change",
			kept, keptAfter)
	}
	if read := apitest.DecodeBody[nodeRead](t, apitest.WantStatus(t, "?to= r1 once indexed",
		apitest.ReferencesAt(t, rig.Handler, "to", rig.Address("r1"), "alice"), http.StatusOK)).Node; read.ID != rig.RefKey+"#r1" {
		t.Fatalf("?to= r1 once indexed answers %+v, want the block r1", read)
	}
	apitest.WantStatus(t, "?to= r9 once indexed", apitest.ReferencesAt(t, rig.Handler, "to", rig.Address("r9"), "alice"), http.StatusNotFound)
}

func TestTheReferencesReadOfAnOwedDecisionAnswersTheOwedVersionsWordsNotAnEditsAfterIt(t *testing.T) {
	t.Parallel()
	rig := testserver.NewOwedSpecRigOn(t, testserver.TestServerOptions{Settle: time.Hour, DocumentSocket: true})
	ctx := context.Background()
	const owedWords, editedWords = "The heavy spec decides once.", "The served spec decides otherwise."
	documentService := rig.Deps.Docs.(*docs.Service)
	peer := apitest.ConnectBrowserPeer(t, documentService, rig.SpecID)
	testcleanup.Add(t, peer.Close)
	peer.Edit(t, func(tree *pmdoc.Node) error {
		edited := false
		pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
			if node.Type == "text" && node.Text == owedWords {
				node.Text, edited = editedWords, true
			}
			return !edited
		})
		if !edited {
			return fmt.Errorf("the spec holds no text run %q", owedWords)
		}
		return nil
	})
	apitest.WaitForLiveText(t, documentService, rig.SpecID, editedWords)
	served, _, err := rig.Deps.Docs.TextWithBlocks(ctx, rig.SpecID)
	if err != nil {
		t.Fatalf("read the spec the server serves after the edit: %v", err)
	}
	if strings.Contains(served, owedWords) {
		t.Fatalf("the spec the server serves after the edit still holds %q, want the edit's words %q alone", owedWords, editedWords)
	}
	var newest int
	if err := rig.Database.Pool.QueryRow(ctx, `select max(number) from artifact_versions where artifact_id = $1::uuid`,
		rig.SpecID).Scan(&newest); err != nil || newest != rig.Owed {
		t.Fatalf("the spec's newest version after the edit is %d (%v), want %d, the owed one: the server holds the edit's settlement",
			newest, err, rig.Owed)
	}
	if indexed := apitest.BlockIndexVersion(t, rig.Database, rig.SpecID); indexed != nil {
		t.Fatalf("the edit left the spec indexed at version %d, want its block index still owed", *indexed)
	}
	read := rig.ReadNode("?to= d1 while the served spec holds an edit of it", "d1", "alice")
	if !strings.Contains(read.Text, owedWords) || strings.Contains(read.Text, editedWords) {
		t.Fatalf("?to= d1 while the served spec holds an edit of it answers the text %q, want version %d's words %q and not the edit's %q",
			read.Text, rig.Owed, owedWords, editedWords)
	}
}

func TestAReferencesReadOfADecisionTheOwedVersionDroppedIsRefused(t *testing.T) {
	t.Parallel()
	rig := testserver.NewOwedSpecRig(t)
	dropped := rig.Owed + 1
	if _, err := rig.Database.Pool.Exec(context.Background(), `
		insert into artifact_versions (artifact_id, number, markdown, authors)
		select artifact_id, $2::integer, $3::text, authors from artifact_versions where artifact_id = $1::uuid and number = $4::integer
	`, rig.SpecID, dropped, rig.SecondVersion("d1"), rig.Owed); err != nil {
		t.Fatalf("write version %d of the spec, without d1, as an older build would: %v", dropped, err)
	}
	version := strconv.Itoa(dropped)
	apitest.RequireRefusedNaming(t, "?to= d1, which version "+version+" dropped", apitest.ReferencesAt(t, rig.Handler, "to", rig.Address("d1"), "alice"),
		http.StatusConflict, "BLOCK_INDEX_OWED", rig.Spec, version)
	if kept := rig.ReadNode("?to= d0, which version "+version+" holds", "d0", "alice"); !strings.Contains(kept.Text, "The spec keeps one decision.") {
		t.Fatalf("?to= d0 answers the text %q, want its words as version %s holds them", kept.Text, version)
	}
	apitest.WantStatus(t, "proposed on d1, whose node stands", apitest.WriteStateAs(t, rig.Handler, rig.Issue, rig.Address("d1"), graphstore.StateProposed, "alice"),
		http.StatusOK)
}

func TestAnOwedSpecsBlockACallerMayNotSeeAnswersAsABlockTheSpecDoesNotHold(t *testing.T) {
	t.Parallel()
	apitest.OnEachNodeRoutes(t, anOwedSpecsBlockACallerMayNotSeeAnswersAsABlockTheSpecDoesNotHoldOn)
}

func anOwedSpecsBlockACallerMayNotSeeAnswersAsABlockTheSpecDoesNotHoldOn(t *testing.T, routes apitest.NodeRoutes) {
	t.Parallel()
	rig := testserver.NewOwedSpecRig(t)
	rig.Routes = routes
	requireAsNobodys := func(what string, hidden, nobody *httptest.ResponseRecorder, status int, code string, names ...string) {
		t.Helper()
		got := apitest.RequireRefusedNaming(t, "bob's "+what+" d1, which alice keeps to herself", hidden, status, code, names...)
		want := apitest.RequireRefusedNaming(t, "bob's "+what+" d404, which the spec does not hold", nobody, status, code, names...)
		if spelled := strings.ReplaceAll(want.Error, "d404", "d1"); got.Error != spelled {
			t.Fatalf("bob's %s d1 is refused %q and d404 %q: want the same words but for the block's id", what, got.Error, want.Error)
		}
		if got, want := hidden.Header().Get("Retry-After"), nobody.Header().Get("Retry-After"); got != want {
			t.Fatalf("bob's %s d1 carries Retry-After %q and d404 %q: want the same", what, got, want)
		}
	}
	phase := func(name string, status int, code string, names ...string) {
		t.Helper()
		withHiddenBlock(t, rig.Database, rig.RefKey+"#d1", func() {
			requireAsNobodys(name+", ?to=", apitest.ReferencesAt(t, rig.Handler, "to", rig.Address("d1"), "bob"),
				apitest.ReferencesAt(t, rig.Handler, "to", rig.Address("d404"), "bob"), status, code, names...)
			requireAsNobodys(name+", proposed on", routes.WriteStateAs(t, rig.Handler, rig.Issue, rig.Address("d1"), graphstore.StateProposed, "bob"),
				routes.WriteStateAs(t, rig.Handler, rig.Issue, rig.Address("d404"), graphstore.StateProposed, "bob"), status, code, names...)
			apitest.WantStatus(t, "alice's ?to= her own d1 "+name, apitest.ReferencesAt(t, rig.Handler, "to", rig.Address("d1"), "alice"), http.StatusOK)
		})
	}
	phase("while owed", http.StatusConflict, "BLOCK_INDEX_OWED", rig.Spec, strconv.Itoa(rig.Owed))
	rig.Reconcile()
	phase("once indexed", http.StatusNotFound, "NOT_FOUND")
}

func withHiddenBlock(t *testing.T, database *store.Store, nodeID string, fn func()) {
	t.Helper()
	setVisibility := func(visibility string) {
		t.Helper()
		written, err := database.Pool.Exec(context.Background(),
			`update graph_nodes set visibility = $3 where kind = $1 and id = $2`, refs.BlockNodeKind, nodeID, visibility)
		if err != nil || written.RowsAffected() != 1 {
			t.Fatalf("set visibility %q on block %s: %v, %d rows, want its one row", visibility, nodeID, err, written.RowsAffected())
		}
	}
	setVisibility(graphstore.VisibilityAuthor)
	defer setVisibility(graphstore.VisibilityProject)
	fn()
}

func TestAnOwedSpecsCheckIsNotFoundAsARisksPreventedByForACallerWhoMayNotSeeIt(t *testing.T) {
	t.Parallel()
	apitest.OnEachNodeRoutes(t, anOwedSpecsCheckIsNotFoundAsARisksPreventedByForACallerWhoMayNotSeeItOn)
}

func anOwedSpecsCheckIsNotFoundAsARisksPreventedByForACallerWhoMayNotSeeItOn(t *testing.T, routes apitest.NodeRoutes) {
	t.Parallel()
	rig := testserver.NewOwedSpecRig(t)
	rig.Routes = routes
	premortem := apitest.DecodeBody[issues.LensInvokedForTest](t, apitest.WantStatus(t, "invoke a pre-mortem on the issue", rig.Post("/lenses",
		map[string]any{"on": "dispatch://" + rig.Issue, "kind": graphstore.LensKindPreMortem}, "alice"), http.StatusCreated))
	risk := func(login string) *httptest.ResponseRecorder {
		return rig.Post("/risks", map[string]any{
			"lens": premortem.Address, "heading": "A write runs twice.", "early_warning": "Rows double.",
			"prevention": "Key every write.", "prevented_by": rig.Address("k1"),
		}, login)
	}
	apitest.WithHiddenDocument(t, rig.Database, rig.RefKey, func() {
		want := graphkit.NodeNotFoundForTest(rig.Issue, rig.Address("k1")).Error()
		if text := apitest.RequireRefusedNaming(t, "bob's risk prevented by k1 of the spec alice keeps to herself", risk("bob"),
			http.StatusNotFound, "NOT_FOUND").Error; text != want {
			t.Fatalf("bob's risk prevented by k1 is 404 %q, want the words of a check nobody holds, %q", text, want)
		}
		rig.RequireOwed("alice's risk prevented by k1 of her own spec", risk("alice"))
	})
}

func TestARequirementOfASpecRebuildRefsMarkedAnswersFromItsIndex(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour})
	issue := apitest.CreateInteractionIssue(t, handler, "OWED", "A spec rebuild-refs marks owed", apitest.OwedSpecFirstVersion)
	if indexed := apitest.BlockIndexVersion(t, database, issue.PrimaryArtifactID); indexed == nil || *indexed != 1 {
		t.Fatalf("the spec's first version is indexed at %v, want version 1, which its own write indexes", indexed)
	}
	if _, err := refs.RebuildAll(context.Background(), database.Pool, apitest.TestOrigins); err != nil {
		t.Fatalf("rebuild-refs: %v", err)
	}
	if indexed := apitest.BlockIndexVersion(t, database, issue.PrimaryArtifactID); indexed != nil {
		t.Fatalf("rebuild-refs left the spec's block index at version %d, want it marked owed, its row holding no version", *indexed)
	}
	requirement := refs.BlockRef("dispatch://"+issue.Key+"/spec", "r9")
	apitest.WantStatus(t, "proposed on the requirement r9 after rebuild-refs",
		apitest.WriteStateAs(t, handler, issue.Key, requirement, graphstore.StateProposed, "alice"), http.StatusOK)
	type nodeRead struct {
		Node model.GraphNode `json:"node"`
	}
	read := apitest.DecodeBody[nodeRead](t, apitest.WantStatus(t, "?to= r9 after rebuild-refs",
		apitest.ReferencesAt(t, handler, "to", requirement, "alice"), http.StatusOK)).Node
	if read.Ref != requirement || read.ChangedVersion != 1 || !strings.Contains(read.Text, "The first version's requirement.") {
		t.Fatalf("?to= r9 after rebuild-refs answers %+v, want the block r9 at version 1 with its words", read)
	}
}

func requireNoDocumentHolds(t *testing.T, name string, response *httptest.ResponseRecorder, code, address string) {
	t.Helper()
	apitest.ExpectRefusal(t, name, response, http.StatusBadRequest, code, `"serves"`, address+", which no document holds")
	if retry := response.Header().Get("Retry-After"); retry != "" {
		t.Fatalf("%s: Retry-After %q, want none: a retry of a wrong pointer is refused again", name, retry)
	}
}

func TestAPointerAtANewBlockOfAnOwedDocumentAsksForARetry(t *testing.T) {
	t.Parallel()
	rig := testserver.NewOwedSpecRig(t)
	notes := apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+rig.Issue, "notes.md", "Notes.\n").Artifact.ID
	serving := apitest.CheckServing("c1", rig.Address("r1"))
	upload := func() *httptest.ResponseRecorder { return rig.UploadChecks(serving) }
	edit := func() *httptest.ResponseRecorder { return rig.InsertIn(notes, "end", serving) }
	create := func() *httptest.ResponseRecorder {
		return apitest.CreateIssueRequest(t, rig.Handler, map[string]any{
			"project": "OWED", "title": "A child that serves the owed spec", "parent": rig.Issue, "force": true,
			"spec": apitest.PlanTaskServing("t1", rig.Address("r1")),
		})
	}
	countIssues := func() (issues int) {
		t.Helper()
		if err := rig.Database.Pool.QueryRow(context.Background(), `select count(*) from issues`).Scan(&issues); err != nil {
			t.Fatalf("count the issues: %v", err)
		}
		return issues
	}
	words, issues := testserver.DocumentMarkdown(t, rig.Handler, notes), countIssues()

	rig.RequireOwed("an upload whose check serves the owed version's requirement r1", upload())
	if id := rig.ChecksID(); id != "" {
		t.Fatalf("the refused upload left checks.md %s, want no document", id)
	}
	rig.RequireOwed("an edit that inserts a check serving r1", edit())
	if after := testserver.DocumentMarkdown(t, rig.Handler, notes); after != words {
		t.Fatalf("notes.md after the refused edit reads %q, want %q unchanged", after, words)
	}
	rig.RequireOwed("a child issue whose spec serves r1", create())
	if after := countIssues(); after != issues {
		t.Fatalf("the refused create left %d issues, want %d", after, issues)
	}

	rig.Reconcile()
	apitest.WantStatus(t, "the same upload once indexed", upload(), http.StatusCreated)
	apitest.WantStatus(t, "the same edit once indexed", edit(), http.StatusOK)
	apitest.WantStatus(t, "the same create once indexed", create(), http.StatusCreated)
}

func TestAPointerAtABlockThatNoIndexedDocumentHoldsIsRefusedAsBefore(t *testing.T) {
	t.Parallel()
	rig := testserver.NewOwedSpecRig(t)
	notes := apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+rig.Issue, "notes.md", ":::requirement{#r7}\nThe notes hold one requirement.\n:::\n").Artifact.ID
	if indexed := apitest.BlockIndexVersion(t, rig.Database, notes); indexed == nil {
		t.Fatal("notes.md is owed its block index, want it indexed by its own write")
	}
	document := "dispatch://" + rig.Issue + "/artifact/"
	for name, address := range map[string]string{
		"a block that the indexed notes.md does not hold": refs.BlockRef(document+"notes-md", "nowhere"),
		"a block of a document that does not exist":       refs.BlockRef(document+"absent-md", "r1"),
	} {
		requireNoDocumentHolds(t, "an upload serving "+name, rig.UploadChecks(apitest.CheckServing("c1", address)), "INVALID_MARKDOWN", address)
	}
	if id := rig.ChecksID(); id != "" {
		t.Fatalf("the refused uploads left checks.md %s, want no document", id)
	}

	rig.Reconcile()
	address := rig.Address("nowhere")
	requireNoDocumentHolds(t, "an upload serving a block that the spec does not hold once indexed",
		rig.UploadChecks(apitest.CheckServing("c1", address)), "INVALID_MARKDOWN", address)
}

func TestAPointerIntoAnOwedDocumentTheCallerMayNotSeeIsRefusedAsBefore(t *testing.T) {
	t.Parallel()
	rig := testserver.NewOwedSpecRig(t)
	upload := func(login string) *httptest.ResponseRecorder {
		return rig.Post("/artifacts", map[string]any{"name": "checks.md", "content": apitest.CheckServing("c1", rig.Address("r1"))}, login)
	}
	apitest.WithHiddenDocument(t, rig.Database, rig.RefKey, func() {
		requireNoDocumentHolds(t, "bob's upload serving r1 of the spec alice keeps to herself", upload("bob"), "INVALID_MARKDOWN", rig.Address("r1"))
		rig.RequireOwed("alice's upload serving r1 of her own spec", upload("alice"))
	})
}

func TestAnEditBesideAStandingPointerIntoAnOwedDocumentLands(t *testing.T) {
	t.Parallel()
	rig := testserver.NewOwedSpecRig(t)
	apitest.WantStatus(t, "an upload serving r9, whose row version 1 left", rig.UploadChecks(apitest.CheckServing("c1", rig.Address("r9"))), http.StatusCreated)
	checks := rig.ChecksID()
	rig.Reconcile()
	rig.Owed = apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+rig.Issue, "spec.md", rig.SecondVersion("k2")).Version.Number
	if indexed := apitest.BlockIndexVersion(t, rig.Database, rig.SpecID); indexed != nil {
		t.Fatalf("version %d of the spec is indexed at %d, want its block index owed", rig.Owed, *indexed)
	}

	apitest.WantStatus(t, "a paragraph inserted beside the standing pointer at r9", rig.InsertIn(checks, "end", "A note beside the check."), http.StatusOK)
	rig.RequireOwed("a new pointer at r9, whose row is gone", rig.InsertIn(checks, "end", apitest.CheckServing("c2", rig.Address("r9"))))
}

func TestAWrongPointerInsideTheOwedDocumentItselfIsRefusedAsBefore(t *testing.T) {
	t.Parallel()
	rig := testserver.NewOwedSpecRig(t)
	address := rig.Address("nowhere")
	requireNoDocumentHolds(t, "an edit of the owed spec that inserts a check serving a block that the spec does not hold",
		rig.InsertIn(rig.SpecID, "end", apitest.CheckServing("k3", address)), "INVALID_OP", address)
	decision := rig.Address("d1")
	requireNoRetry(t, "an edit of the owed spec that inserts a check serving its own decision",
		rig.InsertIn(rig.SpecID, "end", apitest.CheckServing("k3", decision)), "INVALID_OP", `"serves"`, decision, `"decision"`)
}

func TestAnInsertThatDoesNotFitIsRefusedAsBeforeWhileItsPointersDocumentIsOwed(t *testing.T) {
	t.Parallel()
	rig := testserver.NewOwedSpecRig(t)
	notes := apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+rig.Issue, "notes.md", ":::requirement{#r7}\nThe notes hold one requirement.\n:::\n").Artifact.ID
	insert := func() *httptest.ResponseRecorder {
		return rig.InsertIn(notes, "The notes hold one requirement.", apitest.CheckServing("c1", rig.Address("r1")))
	}
	apitest.ExpectRefusal(t, "a check inserted in a requirement while its target's document is owed", insert(), http.StatusBadRequest, "INSERT_DOES_NOT_FIT", `"r7"`)

	rig.Reconcile()
	apitest.ExpectRefusal(t, "the same insert once indexed", insert(), http.StatusBadRequest, "INSERT_DOES_NOT_FIT", `after: "block:r7"`)
}

// A document a project holds points only at a block of itself, so no owed index can defer a write
// of one.
func TestEachRouteThatWritesADocumentNamesTheOwedBlockIndex(t *testing.T) {
	t.Parallel()
	_, v1 := testserver.ReadOpenAPI(t, core.ApiV1ForTest)
	for path, promised := range map[string]bool{
		"/api/v1/artifacts/{id}/edits":                  true,
		"/api/v1/artifacts/{id}/rebuild":                true,
		"/api/v1/comments/{id}/accept":                  true,
		"/api/v1/issues":                                true,
		"/api/v1/issues/{key}/artifacts":                true,
		"/api/v1/issues/{key}/artifacts/{slug}/edits":   true,
		"/api/v1/projects/{key}/artifacts":              false,
		"/api/v1/projects/{key}/artifacts/{slug}/edits": false,
	} {
		operation, described := v1.Paths[path]["post"]
		if !described {
			t.Errorf("POST %s is not described", path)
		} else if says := strings.Contains(operation.Description, "BLOCK_INDEX_OWED"); says != promised {
			t.Errorf("the description of POST %s names 409 BLOCK_INDEX_OWED: %t, want %t", path, says, promised)
		}
	}
	_, v2 := testserver.ReadOpenAPI(t, core.ApiV2ForTest)
	for _, route := range []struct {
		method, path string
		promised     bool
	}{
		{"post", "/api/v2/artifacts/{id}/edits", true},
		{"post", "/api/v2/artifacts/{id}/rebuilds", true},
		{"put", "/api/v2/comments/{id}/state", true},
		{"post", "/api/v2/issues", true},
		{"post", "/api/v2/issues/{key}/artifacts", true},
		{"post", "/api/v2/projects/{key}/artifacts", false},
	} {
		operation, described := v2.Paths[route.path][route.method]
		if !described {
			t.Errorf("%s %s is not described", route.method, route.path)
		} else if _, listed := operation.RefusalCodes["BLOCK_INDEX_OWED"]; listed != route.promised {
			t.Errorf("the x-refusal-codes of %s %s list BLOCK_INDEX_OWED: %t, want %t", route.method, route.path, listed, route.promised)
		}
	}
}
