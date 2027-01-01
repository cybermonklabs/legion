//go:build testhooks

package asks_test

import (
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/documents"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
)

// If this test fails because it is brittle, delete it.
func TestARisksTextsCarryTheirTreesOnlyUnderTheHeader(t *testing.T) {
	t.Parallel()
	apitest.OnEachNodeRoutes(t, aRisksTextsCarryTheirTreesOnlyUnderTheHeaderOn)
}

func aRisksTextsCarryTheirTreesOnlyUnderTheHeaderOn(t *testing.T, routes apitest.NodeRoutes) {
	t.Parallel()
	rig := testserver.NewReasoningRig(t)
	rig.Routes = routes
	linked := "dispatch://" + rig.Issue
	asked := []apitest.WrittenText{
		{Field: "heading", Markdown: "The **migration** locks the table."},
		{Field: "early_warning", Markdown: "Writes queue, as in [the spec](" + linked + "/spec)."},
		{Field: "prevention", Markdown: "Build the index *concurrently*, as " + linked + " asks."},
	}
	unasked := []apitest.WrittenText{
		{Field: "heading", Markdown: "The *cache* goes cold."},
		{Field: "early_warning", Markdown: "Reads take **twice** as long."},
		{Field: "prevention", Markdown: "Warm it first, as [the spec](" + linked + "/spec) says."},
	}
	premortem := rig.Invoke(rig.Spec, graphstore.LensKindPreMortem, "alice", nil)
	lens := map[string]any{"lens": premortem.Address}
	riskRoute := routes.Under(rig.Issue, "/risks")

	written := apitest.PostTrees(t, rig.Handler, riskRoute, bodyOf(lens, asked), true, http.StatusCreated)
	apitest.RequireTextTrees(t, "the risk's 201 answer", written, "", asked, nil)
	apitest.RequireNoTrees(t, "the risk's 201 answer", apitest.PostTrees(t, rig.Handler, riskRoute, bodyOf(lens, unasked), false, http.StatusCreated))
	for _, text := range slices.Concat(asked, unasked) {
		testserver.RequireStoredTree(t, rig.Database, "a risk's "+text.Field, text.Markdown)
	}
	rig.Invoke(rig.Spec, "botec", "alice", map[string]any{"triggered_by": premortem.Address})

	risks := [][]apitest.WrittenText{asked, unasked}
	for _, read := range []struct {
		on    string
		lists []string
	}{
		{rig.Spec, []string{"lenses.0.risks.", "chains.0.lenses.0.risks."}},
		{premortem.Address, []string{"lens.risks."}},
	} {
		target := "/api/v1/lenses?on=" + url.QueryEscape(read.on)
		carrying := apitest.TreesRequest(t, rig.Handler, target, true)
		for _, at := range read.lists {
			requireListTrees(t, "GET "+target, carrying, at, risks)
		}
		apitest.RequireNoTrees(t, "GET "+target, apitest.TreesRequest(t, rig.Handler, target, false))
	}

	node, _ := testserver.ReadOpenAPITree(t)
	document, _ := node.(map[string]any)
	for _, text := range asked {
		apitest.RequireTreeInAnswerSchema(t, document, "/api/v1/lenses", "lenses.0.risks.0."+text.Field+"_tree")
	}
}

// If this test fails because it is brittle, delete it.
func TestALensesTextsCarryTheirTreesOnlyUnderTheHeader(t *testing.T) {
	t.Parallel()
	apitest.OnEachNodeRoutes(t, aLensesTextsCarryTheirTreesOnlyUnderTheHeaderOn)
}

func aLensesTextsCarryTheirTreesOnlyUnderTheHeaderOn(t *testing.T, routes apitest.NodeRoutes) {
	t.Parallel()
	rig := testserver.NewReasoningRig(t)
	rig.Routes = routes
	linked := "dispatch://" + rig.Issue
	verdict := "Keep **one** region, as [the spec](" + linked + "/spec) says."
	findings := []string{"A second region *doubles* the cost.", "Failover takes minutes, as " + linked + " found."}
	lensRoute := "/api/v1/issues/" + rig.Issue + "/lenses"

	invoked := apitest.PostTrees(t, rig.Handler, lensRoute, map[string]any{
		"on": rig.Spec, "kind": "trade-off", "verdict": verdict, "findings": findings,
	}, true, http.StatusCreated)
	apitest.RequireTextTrees(t, "the lens's 201 answer", invoked, "", []apitest.WrittenText{{Field: "verdict", Markdown: verdict}}, nil)
	requireListTrees(t, "the lens's 201 answer", invoked, "findings.", findingTexts(findings...))
	lens := apitest.DecodeBody[issues.LensInvokedForTest](t, invoked)
	unaskedVerdict := "Measure *first*."
	apitest.RequireNoTrees(t, "the second lens's 201 answer", apitest.PostTrees(t, rig.Handler, lensRoute, map[string]any{
		"on": rig.Spec, "kind": "botec", "verdict": unaskedVerdict, "findings": []string{"The **p99** is unknown."},
	}, false, http.StatusCreated))

	findingRoute := routes.Under(rig.Issue, apitest.NodePath("lens/"+lens.ID, "findings"))
	added := []string{"The bill **doubles** too.", "And the *on-call* load, as " + linked + " says."}
	apitest.RequireTextTrees(t, "the finding's 201 answer", apitest.PostTrees(t, rig.Handler, findingRoute, map[string]any{"text": added[0]}, true, http.StatusCreated),
		"", []apitest.WrittenText{{Field: "text", Markdown: added[0]}}, nil)
	apitest.RequireNoTrees(t, "the finding's 201 answer", apitest.PostTrees(t, rig.Handler, findingRoute, map[string]any{"text": added[1]}, false, http.StatusCreated))
	for _, text := range slices.Concat([]string{verdict, unaskedVerdict, "The **p99** is unknown."}, findings, added) {
		testserver.RequireStoredTree(t, rig.Database, "a lens's text", text)
	}

	target := "/api/v1/lenses?on=" + url.QueryEscape(rig.Spec)
	read := apitest.TreesRequest(t, rig.Handler, target, true)
	apitest.RequireTextTrees(t, "GET "+target, read, "lenses.0.", []apitest.WrittenText{{Field: "verdict", Markdown: verdict}}, nil)
	apitest.RequireTextTrees(t, "GET "+target, read, "lenses.0.kind.", []apitest.WrittenText{{Field: "words", Markdown: testserver.LensKindWords(t, rig, "trade-off")}}, nil)
	requireListTrees(t, "GET "+target, read, "lenses.0.findings.", findingTexts(slices.Concat(findings, added)...))
	apitest.RequireNoTrees(t, "GET "+target, apitest.TreesRequest(t, rig.Handler, target, false))

	node, _ := testserver.ReadOpenAPITree(t)
	document, _ := node.(map[string]any)
	for _, path := range []string{"lenses.0.verdict_tree", "lenses.0.kind.words_tree", "lenses.0.findings.0.text_tree"} {
		apitest.RequireTreeInAnswerSchema(t, document, "/api/v1/lenses", path)
	}
}

func findingTexts(texts ...string) [][]apitest.WrittenText {
	findings := make([][]apitest.WrittenText, len(texts))
	for index, text := range texts {
		findings[index] = []apitest.WrittenText{{Field: "text", Markdown: text}}
	}
	return findings
}

// If this test fails because it is brittle, delete it.
func TestAConversionsLensAndRisksCarryTheirTreesOnlyUnderTheHeader(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPremortemRig(t)
	parsed, err := documents.ParsePremortemForTest(rig.Capture.Document.Markdown)
	if err != nil {
		t.Fatalf("parse the captured pre-mortem: %v", err)
	}
	verdict := []apitest.WrittenText{{Field: "verdict", Markdown: documents.PremortemLensVerdictForTest(parsed)}}
	risks := make([][]apitest.WrittenText, len(documents.PremortemRisksForTest(&parsed)))
	for index, risk := range documents.PremortemRisksForTest(&parsed) {
		risks[index] = []apitest.WrittenText{{Field: "heading", Markdown: documents.PremortemRiskHeadingForTest(&risk)}, {Field: "early_warning", Markdown: documents.PremortemRiskEarlyWarningForTest(&risk)}, {Field: "prevention", Markdown: documents.PremortemRiskPreventionForTest(&risk)}}
	}
	written := slices.Concat(verdict, slices.Concat(risks...))
	unasked := apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+rig.Issue, "graph-premortem-unasked.md", rig.Capture.Document.Markdown)
	convert := func(slug string, dryRun, trees bool) *httptest.ResponseRecorder {
		t.Helper()
		return apitest.PostTrees(t, rig.Handler, "/api/v1/issues/"+rig.Issue+"/artifacts/"+slug+"/premortem-convert",
			map[string]any{"prevented_by": rig.PremortemMap(), "dry_run": dryRun}, trees, http.StatusOK)
	}

	previewed := convert(rig.Slug, true, true)
	apitest.RequireTextTrees(t, "the dry run's report", previewed, "lens.", verdict, nil)
	requireListTrees(t, "the dry run's report", previewed, "risks.", risks)
	apitest.RequireNoTrees(t, "the dry run's report", convert(rig.Slug, true, false))
	for _, text := range written {
		if _, held := testserver.StoredTreeOf(t, rig.Database, text.Markdown); held {
			t.Errorf("the dry run stored the tree of a %s %q, which it wrote nothing of", text.Field, text.Markdown)
		}
	}

	apitest.RequireNoTrees(t, "the conversion's report", convert(unasked.Artifact.Slug, false, false))
	for _, text := range written {
		testserver.RequireStoredTree(t, rig.Database, "a converted "+text.Field, text.Markdown)
	}

	converted := convert(rig.Slug, false, true)
	apitest.RequireTextTrees(t, "the conversion's report", converted, "lens.", verdict, nil)
	requireListTrees(t, "the conversion's report", converted, "risks.", risks)
	lens := apitest.DecodeBody[documents.PremortemReport](t, converted).Lens.Address
	if lens == nil {
		t.Fatalf("the conversion names no lens: %s", converted.Body.String())
	}
	target := "/api/v1/lenses?on=" + url.QueryEscape(*lens)
	read := apitest.TreesRequest(t, rig.Handler, target, true)
	apitest.RequireTextTrees(t, "GET "+target, read, "lens.", verdict, nil)
	requireListTrees(t, "GET "+target, read, "lens.risks.", risks)
	apitest.RequireNoTrees(t, "GET "+target, apitest.TreesRequest(t, rig.Handler, target, false))
}

// If this test fails because it is brittle, delete it.
func TestAConstraintsTextsCarryTheirTreesOnlyUnderTheHeader(t *testing.T) {
	t.Parallel()
	apitest.OnEachNodeRoutes(t, aConstraintsTextsCarryTheirTreesOnlyUnderTheHeaderOn)
}

func aConstraintsTextsCarryTheirTreesOnlyUnderTheHeaderOn(t *testing.T, routes apitest.NodeRoutes) {
	t.Parallel()
	rig := testserver.NewReasoningRig(t)
	rig.Routes = routes
	linked := "dispatch://" + rig.Issue
	standard := []apitest.WrittenText{
		{Field: "standard", Markdown: "RFC **9110**"},
		{Field: "reference", Markdown: "section 9.2.2, as [the spec](" + linked + "/spec) cites it"},
	}
	measurement := []apitest.WrittenText{
		{Field: "measurement", Markdown: "p99 *write* latency"},
		{Field: "value", Markdown: "**41** ms"},
		{Field: "taken_where", Markdown: "staging, in the run " + linked + " names"},
	}
	target := routes.Constraints(rig.Issue)

	written := apitest.PostTrees(t, rig.Handler, target, bodyOf(nil, standard), true, http.StatusCreated)
	apitest.RequireTextTrees(t, "the standard's 201 answer", written, "", standard, fieldsOf(measurement))
	apitest.RequireNoTrees(t, "the measurement's 201 answer", apitest.PostTrees(t, rig.Handler, target, bodyOf(nil, measurement), false, http.StatusCreated))
	for _, text := range slices.Concat(standard, measurement) {
		testserver.RequireStoredTree(t, rig.Database, "a constraint's "+text.Field, text.Markdown)
	}

	version, items := core.ApiV1ForTest, "constraints."
	if routes.Version == "v2" {
		version, items = core.ApiV2ForTest, "items."
	}
	listed := apitest.TreesRequest(t, rig.Handler, target, true)
	apitest.RequireTextTrees(t, "GET "+target, listed, items+"0.", standard, fieldsOf(measurement))
	apitest.RequireTextTrees(t, "GET "+target, listed, items+"1.", measurement, fieldsOf(standard))
	apitest.RequireNoTrees(t, "GET "+target, apitest.TreesRequest(t, rig.Handler, target, false))

	node, _ := testserver.ReadOpenAPITreeOf(t, version)
	document, _ := node.(map[string]any)
	for _, text := range slices.Concat(standard, measurement) {
		apitest.RequireTreeInAnswerSchema(t, document, routes.Constraints("{key}"), items+"0."+text.Field+"_tree")
	}
}

func fieldsOf(texts []apitest.WrittenText) []string {
	fields := make([]string, len(texts))
	for index, text := range texts {
		fields[index] = text.Field
	}
	return fields
}

func bodyOf(fixed map[string]any, texts []apitest.WrittenText) map[string]any {
	body := make(map[string]any, len(fixed)+len(texts))
	maps.Copy(body, fixed)
	for _, text := range texts {
		body[text.Field] = text.Markdown
	}
	return body
}

func requireListTrees(t *testing.T, what string, answer *httptest.ResponseRecorder, at string, items [][]apitest.WrittenText) {
	t.Helper()
	for index, texts := range items {
		apitest.RequireTextTrees(t, what, answer, at+strconv.Itoa(index)+".", texts, nil)
	}
	if _, held := apitest.ValueAt(t, answer, at+strconv.Itoa(len(items))); held {
		t.Errorf("%s holds more than the %d items written under %s: %s", what, len(items), at, answer.Body.String())
	}
}
