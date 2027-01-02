//go:build testhooks

package documents_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	apidocuments "github.com/sjawhar/envoy/internal/dispatch/api/documents"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/modeltest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/specform"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const declaredAskText = "Intro.\n\n:::ask{#count urgency=\"low\" multiple=\"false\"}\nWhich count goes first?\n\n- Heron: The first.\n- Egret: The second.\n:::\n"

func declaredVariants() []apitest.DeclaredVariant {
	reads := pmdoc.SchemaVersion()
	return []apitest.DeclaredVariant{
		{Name: "known elements declaring nothing"},
		{Name: "known elements declaring the schema version this build reads", Declares: reads},
		{Name: "known elements declaring a newer schema version", Declares: reads + 1, Newer: true},
		{Name: "an unknown element declaring nothing", Unknown: true, Newer: true},
		{Name: "an unknown element declaring the schema version this build reads", Unknown: true, Declares: reads, Newer: true},
	}
}

func variantsNotDeclaringTheReadVersion() []apitest.DeclaredVariant {
	return slices.DeleteFunc(declaredVariants(), func(v apitest.DeclaredVariant) bool { return v.Declares == pmdoc.SchemaVersion() })
}

func requireDeclaredOutcome(t *testing.T, what string, v apitest.DeclaredVariant, response *httptest.ResponseRecorder, known int) {
	t.Helper()
	if v.Newer {
		var refusal apitest.RefusalAnswer
		_ = json.Unmarshal(response.Body.Bytes(), &refusal)
		if response.Code != http.StatusConflict || refusal.Code != "DOC_NEWER_CONTENT" {
			t.Errorf("%s over %s answers %d %s, want 409 DOC_NEWER_CONTENT", what, v.Name, response.Code, apitest.AbbreviateAnswer(response.Body.Bytes()))
		}
		return
	}
	if response.Code/100 != known/100 {
		t.Errorf("%s over %s answers %d %s, want %d", what, v.Name, response.Code, apitest.AbbreviateAnswer(response.Body.Bytes()), known)
	}
}

type declaredRow struct {
	name string
	walk func(t *testing.T)
}

func declaredRows() []declaredRow {
	rows := []declaredRow{
		{"the reads of a stored version (readCutVersion, serveArtifactVersion, artifactBlocksAtTheCut, VersionAskedText, checkBlocksAtTheCut)", declaredStoredReads},
		{"the tree of a pinned reference (footnoteParseOf)", declaredPinnedFootnotes},
		{"the trees the reads with no pin draw from a latest version served as it is stored (documentVersionAt, TextWithSchemaVersion, storedText, footnoteParseOf)", declaredLatestFootnotes},
	}
	for _, v := range variantsNotDeclaringTheReadVersion() {
		rows = append(rows, declaredRow{"the decisions read's walk past the block index (decisionread's walker.version), " + v.Name, declaredDecisionWalk(v)})
	}
	for _, v := range variantsNotDeclaringTheReadVersion() {
		rows = append(rows, declaredRow{"the decisions read and the Keep over the newest version of a document owing its block index (decisionread's walker.changed), " + v.Name, declaredOwedDecision(v)})
	}
	return append(rows, []declaredRow{
		{"the decisions read's walk of an ask's block over the newest version of a document owing its block index (decisionread's walker.changed)", declaredOwedAsk},
		{"the stale of a decision's link (decisionread's markStale, walker.sameWords)", declaredStaleLink},
		{"a version write that carries an approval (approvedVersion)", declaredApprovedCarry},
		{"a named version restoring an approved text (restoresApprovedText)", declaredRestoredApproval},
		{"the reopen's follow (changesAskAttributesAlone, followVersion)", declaredReopenFollow},
		{"the keep-turn rule's hold of the requested text at a reopen (restoresApprovedText)", declaredKeptTurn},
		{"the text routes over a history that does not load (storedAskedText)", declaredStoredText},
		{"the batch text read of an issue's documents over a history that does not load (documentTexts, askedTexts, storedAskedText)", declaredBatchStoredText},
		{"the snapshot a comment anchor pins (SnapshotVersion)", declaredSnapshot},
		{"a settlement (settlement.commitVersion)", declaredSettlement},
		{"the rebuild routes (RebuildDocument)", declaredRebuild},
		{"the spec-form reads (specFormJudge.read, approvedSpecTexts, definitionJoins)", declaredSpecForm},
		{"a Define at a version of a decision block (blockWordingAt)", declaredDefineAtAVersion},
		{"the record of a decision block's Rewrite and its keep check (blockQuestion, keepOptionLines)", declaredRewriteRecord},
		{"the text of a block of a document whose block index is owed (VersionTexts.BlockText, versionBlockOffsets)", declaredOwedBlockText},
	}...)
}

const declaredParts = 8

// TestADeclaredNewerSchemaVersionIsRefusedBeforeEveryParsePart1 to Part8 share the rows of
// declaredRows, each row and each of its variants on a server of its own. Part n walks the rows whose
// place in declaredRows, counted from 1, is n more a multiple of declaredParts, one row and one
// variant at a time, so a part's time is the work of its own rows and holds no wait of one row for
// another. The two rows that upload a document past the block bound three times are dealt out by
// variant, since each of their variants costs as much as a whole row of another kind.
func TestADeclaredNewerSchemaVersionIsRefusedBeforeEveryParsePart1(t *testing.T) { declaredPart(t, 1) }

func TestADeclaredNewerSchemaVersionIsRefusedBeforeEveryParsePart2(t *testing.T) { declaredPart(t, 2) }

func TestADeclaredNewerSchemaVersionIsRefusedBeforeEveryParsePart3(t *testing.T) { declaredPart(t, 3) }

func TestADeclaredNewerSchemaVersionIsRefusedBeforeEveryParsePart4(t *testing.T) { declaredPart(t, 4) }

func TestADeclaredNewerSchemaVersionIsRefusedBeforeEveryParsePart5(t *testing.T) { declaredPart(t, 5) }

func TestADeclaredNewerSchemaVersionIsRefusedBeforeEveryParsePart6(t *testing.T) { declaredPart(t, 6) }

func TestADeclaredNewerSchemaVersionIsRefusedBeforeEveryParsePart7(t *testing.T) { declaredPart(t, 7) }

func TestADeclaredNewerSchemaVersionIsRefusedBeforeEveryParsePart8(t *testing.T) { declaredPart(t, 8) }

func declaredPart(t *testing.T, part int) {
	t.Parallel()
	for index, row := range declaredRows() {
		if index%declaredParts == part-1 {
			t.Run(row.name, row.walk)
		}
	}
}

func declaredStoredReads(t *testing.T) {
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Settle: time.Hour})
	apitest.AddVersionFormTable(t, database)
	issue := apitest.CreateInteractionIssue(t, handler, "SVR", "Reads of declared versions", "The spec.\n")
	owner, project := "/api/v1/issues/"+issue.Key, "/api/v1/projects/SVR"
	type documents struct {
		plain, asked, inProject model.Artifact
		checks                  model.Issue
		verification            model.Artifact
		plainText               string
	}
	variants := declaredVariants()
	held := make([]documents, len(variants))
	for index := range variants {
		name := fmt.Sprintf("v%d", index)
		d := &held[index]
		apitest.UploadDocument(t, handler, owner, name+"-plain.md", "# Notes\n\nThe first text.\n")
		d.plain = apitest.UploadDocument(t, handler, owner, name+"-plain.md", "# Notes\n\nThe second text.\n").Artifact
		d.asked = apitest.UploadDocument(t, handler, owner, name+"-asked.md", declaredAskText).Artifact
		apitest.UploadDocument(t, handler, project, name+"-project.md", "# Notes\n\nThe first text.\n")
		d.inProject = apitest.UploadDocument(t, handler, project, name+"-project.md", "# Notes\n\nThe second text.\n").Artifact
		d.checks = apitest.DeclaredIssue(t, handler, "SVR", "The checks' spec.\n")
		d.verification = apitest.UploadDocument(t, handler, "/api/v1/issues/"+d.checks.Key, "verification.md", "# Verification\n\nThe checks.\n").Artifact
	}
	testserver.SettleServed(t, served)
	for index, v := range variants {
		d := &held[index]
		d.plainText = apitest.StoreDeclaredVersion(t, database, d.plain.ID, 2, v)
		apitest.StoreDeclaredVersion(t, database, d.asked.ID, 1, v)
		apitest.StoreDeclaredVersion(t, database, d.inProject.ID, 2, v)
		apitest.StoreDeclaredVersion(t, database, d.verification.ID, 1, v)
	}
	cut := apitest.DatabaseCut(t, database)
	read := func(target string) *httptest.ResponseRecorder {
		return apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
	}
	for index, v := range variants {
		d := held[index]
		plain := "/api/v1/artifacts/" + d.plain.ID
		for _, target := range []string{plain + "/changes?from=1&to=2", "/api/v2/artifacts/" + d.plain.ID + "/changes?version_from=1&version_to=2"} {
			requireDeclaredOutcome(t, "GET "+target+" (readCutVersion)", v, read(target), http.StatusOK)
		}
		for _, target := range []string{
			plain + "/versions/2?blocks=true",
			owner + "/artifacts/" + d.plain.Slug + "/versions/2?blocks=true",
			project + "/artifacts/" + d.inProject.Slug + "/versions/2?blocks=true",
			"/api/v2/artifacts/" + d.plain.ID + "/versions/2?include=blocks",
		} {
			requireDeclaredOutcome(t, "GET "+target+" (serveArtifactVersion)", v, read(target), http.StatusOK)
		}
		for _, target := range []string{plain + "/versions/2?download=true", "/api/v2/artifacts/" + d.plain.ID + "/versions/2?download=true"} {
			if response := read(target); response.Code != http.StatusOK || response.Body.String() != d.plainText {
				t.Errorf("GET %s over %s answers %d %s, want 200 and the stored bytes %q", target, v.Name, response.Code, apitest.AbbreviateAnswer(response.Body.Bytes()), d.plainText)
			}
		}
		if response := read(plain + "/versions/2"); response.Code != http.StatusOK || apitest.DecodeBody[apidocuments.ArtifactVersionTextForTest](t, response).Markdown != d.plainText {
			t.Errorf("GET %s/versions/2 over %s answers %d %s, want 200 and the stored markdown %q", plain, v.Name, response.Code, apitest.AbbreviateAnswer(response.Body.Bytes()), d.plainText)
		}
		for _, target := range []string{owner + "/artifacts/" + d.plain.Slug + "/blocks", project + "/artifacts/" + d.inProject.Slug + "/blocks"} {
			requireDeclaredOutcome(t, "GET "+target+" at a cut (artifactBlocksAtTheCut)", v, read(testserver.WithAsOf(t, target, cut)), http.StatusOK)
		}
		for _, include := range []string{"blocks", "text,blocks"} {
			target := testserver.WithAsOf(t, "/api/v2/artifacts/"+d.plain.ID+"?include="+include, cut)
			requireDeclaredOutcome(t, "GET "+target, v, read(target), http.StatusOK)
		}
		requireDeclaredOutcome(t, "GET text with blocks at a cut (VersionAskedText)", v, apitest.TextRead(t, handler, testserver.WithAsOf(t, plain+"/text?blocks=true", cut), false), http.StatusOK)
		requireDeclaredOutcome(t, "GET the text of a document holding an ask block at a cut (VersionAskedText)", v, apitest.TextRead(t, handler, testserver.WithAsOf(t, "/api/v1/artifacts/"+d.asked.ID+"/text", cut), false), http.StatusOK)
		bare := apitest.TextRead(t, handler, testserver.WithAsOf(t, plain+"/text", cut), false)
		var text documentkit.ArtifactTextForTest
		if err := json.Unmarshal(bare.Body.Bytes(), &text); bare.Code != http.StatusOK || err != nil || text.Markdown != d.plainText {
			t.Errorf("GET %s/text at a cut over %s answers %d %s, want 200 and the stored markdown %q, which it serves unparsed", plain, v.Name, bare.Code, apitest.AbbreviateAnswer(bare.Body.Bytes()), d.plainText)
		}
		requireDeclaredOutcome(t, "GET the results at a cut (checkBlocksAtTheCut)", v, read(testserver.WithAsOf(t, "/api/v1/issues/"+d.checks.Key+"/results", cut)), http.StatusOK)
	}
}

func declaredPinnedFootnotes(t *testing.T) {
	handler, database := testserver.BlockIndexHandler(t)
	apitest.AddVersionFormTable(t, database)
	apitest.CreateReferenceAPIProject(t, handler, "SVF")
	variants := declaredVariants()
	issues := make([]model.Issue, len(variants))
	for index := range variants {
		issues[index] = apitest.DeclaredIssue(t, handler, "SVF", ":::requirement{#r1}\n"+apitest.CallsDefinedFootnote+"\n:::\n\n"+apitest.FootnoteDefinedOutside)
	}
	for index, v := range variants {
		apitest.StoreDeclaredVersion(t, database, issues[index].PrimaryArtifactID, 1, v)
	}
	for index, v := range variants {
		t.Run(v.Name, func(t *testing.T) {
			pinned := url.Values{"to": {"dispatch://" + issues[index].Key + "/spec#b-r1@v1"}}.Encode()
			for _, target := range []string{"/api/v1/references?" + pinned, "/api/v2/references?" + pinned} {
				tree := apitest.TreeAt(t, handler, target, "node.pin.text_tree")
				if labelled := strings.Contains(string(tree), "footnote_reference"); labelled == v.Newer {
					t.Errorf("GET %s (footnoteParseOf) over %s draws the pin's tree with footnote labels %t, want %t:\n\t%s", target, v.Name, labelled, !v.Newer, tree)
				}
			}
		})
	}
}

func declaredLatestFootnotes(t *testing.T) {
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour, BrowserPeers: true})
	documents := deps.Docs.(*docs.Service)
	apitest.CreateReferenceAPIProject(t, handler, "SVL")
	variants := declaredVariants()
	issues := make([]model.Issue, len(variants))
	for index := range variants {
		issue := apitest.DeclaredIssue(t, handler, "SVL", ":::requirement{#r1}\n"+apitest.CallsDefinedFootnote+"\n:::\n\n"+apitest.FootnoteDefinedOutside)
		requirement := refs.BlockRef("dispatch://"+issue.Key+"/spec", "r1")
		if proposed := apitest.WriteStateAs(t, handler, issue.Key, requirement, graphstore.StateProposed, "alice"); proposed.Code != http.StatusOK {
			t.Fatalf("propose %s: status=%d body=%s", requirement, proposed.Code, proposed.Body.String())
		}
		peer := apitest.ConnectBrowserPeer(t, documents, issue.PrimaryArtifactID)
		testcleanup.Add(t, peer.Close)
		issues[index] = issue
	}
	stored := make([]string, len(variants))
	for index, v := range variants {
		apitest.StoreNewerElement(t, documents, database, issues[index].PrimaryArtifactID, 1, v)
		stored[index] = apitest.StoreDeclaredVersion(t, database, issues[index].PrimaryArtifactID, 1, v)
	}
	type drawnTree struct{ target, path string }
	for index, v := range variants {
		t.Run(v.Name, func(t *testing.T) {
			issue := issues[index]
			latest, err := documents.TextWithSchemaVersion(context.Background(), issue.PrimaryArtifactID)
			if served := err == nil && latest.RendererVersion != nil && latest.Text == stored[index] && latest.SchemaVersion == v.Declares; !served {
				t.Errorf("the document service reads the latest text of %s's spec over %s as %q declaring %d, with a renderer version %t (%v); want version 1 as it is stored (storedText), %q declaring %d with its renderer version, so the reads take the path this row walks",
					issue.Key, v.Name, latest.Text, latest.SchemaVersion, latest.RendererVersion != nil, err, stored[index], v.Declares)
				return
			}
			requirement := refs.BlockRef("dispatch://"+issue.Key+"/spec", "r1")
			unpinned := url.Values{"to": {requirement}}.Encode()
			reads := []drawnTree{
				{"/api/v1/references?" + unpinned, "node.text_tree"},
				{"/api/v2/references?" + unpinned, "node.text_tree"},
				{"/api/v1/issues/" + issue.Key + "/proposed", "nodes.0.excerpt.text_tree"},
			}
			for _, route := range testserver.ReferenceTargetsRoutes {
				reads = append(reads, drawnTree{route.Target(requirement), route.Members + ".0.text_tree"})
			}
			for _, read := range reads {
				tree := apitest.TreeAt(t, handler, read.target, read.path)
				if labelled := strings.Contains(string(tree), "footnote_reference"); labelled == v.Newer {
					t.Errorf("GET %s (documentVersionAt, footnoteParseOf) over %s draws the requirement's tree with footnote labels %t, want %t:\n\t%s", read.target, v.Name, labelled, !v.Newer, tree)
				}
			}
		})
	}
}

const declaredWalkedBefore, declaredWalkedAfter = "The walk decides one way.", "The walk decides another way."

func declaredWalkedDecision(t *testing.T) (http.Handler, *store.Store, model.Issue, apitest.DecisionDocument) {
	t.Helper()
	document := func(items int, words, reading string) string {
		var body strings.Builder
		for range items {
			body.WriteString("- x\n")
		}
		if reading == "" {
			body.WriteString("\n:::decision{#d1}\n" + words + "\n:::\n")
		} else {
			body.WriteString("\n::::decision{#d1}\n" + words + "\n\n:::reading{#g1}\n" + reading + "\n:::\n::::\n")
		}
		return body.String()
	}
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour})
	apitest.AddVersionFormTable(t, database)
	apitest.CreateReferenceAPIProject(t, handler, "SVD")
	issue := apitest.CreateSpecIssue(t, handler, "SVD", "A spec.\n")
	apitest.AgentUploadAs(t, handler, issue.Key, "walk.md", document(apitest.ItemsUnderTheBlockBound-8, declaredWalkedBefore, ""), nil)
	walk := apitest.ReadDecisionDocument(t, database, issue.Key, "walk-md")
	if indexed := apitest.BlockIndexVersion(t, database, walk.Id); indexed == nil || *indexed != 1 {
		t.Fatalf("the first version of walk.md is indexed at %v, want 1, by its own write", indexed)
	}
	apitest.AgentUploadAs(t, handler, issue.Key, "walk.md", document(apitest.ItemsOverTheBlockBound, declaredWalkedAfter, ""), nil)
	apitest.AgentUploadAs(t, handler, issue.Key, "walk.md", document(apitest.ItemsOverTheBlockBound, declaredWalkedAfter, "The agent reads it the other way."), nil)
	if indexed := apitest.BlockIndexVersion(t, database, walk.Id); indexed != nil {
		t.Fatalf("the later versions of walk.md left its blocks indexed at %d, want them owed", *indexed)
	}
	return handler, database, issue, walk
}

func declaredDecisionWalk(v apitest.DeclaredVariant) func(t *testing.T) {
	return func(t *testing.T) {
		handler, database, issue, walk := declaredWalkedDecision(t)
		apitest.StoreDeclaredVersion(t, database, walk.Id, 2, v)
		want := 2
		if v.Newer {
			want = 3
		}
		entry := testserver.RequireEntry(t, testserver.ReadEntries(t, handler, issue.Key), "the decision of walk.md", refs.BlockNodeKind+":"+walk.Address("d1"))
		if !strings.Contains(entry.Text, declaredWalkedAfter) || entry.ChangedVersion != want {
			t.Errorf("GET /api/v1/issues/%s/decisions (decisionread's walker.version) over %s reads the decision %q at changed_version %d, want its words %q, changed in version %d",
				issue.Key, v.Name, entry.Text, entry.ChangedVersion, declaredWalkedAfter, want)
		}
	}
}

func declaredOwedDecision(v apitest.DeclaredVariant) func(t *testing.T) {
	return func(t *testing.T) {
		handler, database, issue, walk := declaredWalkedDecision(t)
		node := refs.BlockNodeKind + ":" + walk.Address("d1")
		sum := testserver.RequireEntry(t, testserver.ReadEntries(t, handler, issue.Key), "the decision of walk.md", node).TextSHA256
		apitest.StoreDeclaredVersion(t, database, walk.Id, 3, v)
		entry, listed := testserver.EntriesByNode(testserver.ReadEntries(t, handler, issue.Key))[node]
		kept := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+walk.Id+"/blocks/d1/keep", map[string]any{"text_sha256": sum}, "alice")
		if v.Newer {
			if listed {
				t.Errorf("GET /api/v1/issues/%s/decisions (decisionread's walker.changed) over %s lists the decision of walk.md %s, want it left out",
					issue.Key, v.Name, apitest.AsJSON(t, entry))
			}
			apitest.RequireRefused(t, kept, http.StatusNotFound, "TARGET_NOT_FOUND")
			return
		}
		if !listed || !strings.Contains(entry.Text, declaredWalkedAfter) || entry.ChangedVersion != 2 {
			t.Errorf("GET /api/v1/issues/%s/decisions (decisionread's walker.changed) over %s lists the decision of walk.md %t, reading %q at changed_version %d, want it listed with its words %q, changed in version 2",
				issue.Key, v.Name, listed, entry.Text, entry.ChangedVersion, declaredWalkedAfter)
		}
		if kept.Code != http.StatusOK {
			t.Errorf("POST /api/v1/artifacts/{id}/blocks/d1/keep (decisionread's walker.changed) over %s answers %d %s, want 200",
				v.Name, kept.Code, apitest.AbbreviateAnswer(kept.Body.Bytes()))
		}
	}
}

func declaredOwedAsk(t *testing.T) {
	const question = "Which transport?"
	for _, v := range variantsNotDeclaringTheReadVersion() {
		t.Run(v.Name, func(t *testing.T) {
			handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour})
			apitest.AddVersionFormTable(t, database)
			apitest.CreateReferenceAPIProject(t, handler, "SVA")
			issue := apitest.CreateSpecIssue(t, handler, "SVA", "A spec.\n")
			apitest.UploadAs(t, handler, issue.Key, "asks.md", ":::ask{#a1 urgency=\"med\" multiple=\"false\"}\n"+question+"\n\n- REST: Plain HTTP\n- gRPC: Streaming\n:::\n\nA note.\n", "alice")
			apitest.SettleIssue(t, deps.Docs.(*docs.Service), issue.Key)
			asks := apitest.ReadDecisionDocument(t, database, issue.Key, "asks-md")
			askID := apitest.BlockAskID(t, handler, issue.Key, "a1")
			row := apitest.RowChangedVersion(t, database, asks, "a1")
			latest := apitest.LatestVersion(t, database, asks.Id).Number
			stored := apitest.VersionText(t, database, asks.Id, latest)
			if !strings.Contains(stored, question) {
				t.Fatalf("version %d of asks.md holds %q, want a1's question %q", latest, stored, question)
			}
			apitest.InsertDeclaredVersion(t, database, asks.Id, latest+1, strings.Replace(stored, question, "Which transport ships first?", 1), v)
			if indexed := apitest.BlockIndexVersion(t, database, asks.Id); indexed != nil {
				t.Fatalf("the version written past the block index left asks.md indexed at %d, want it owed", *indexed)
			}
			want := latest + 1
			if v.Newer {
				want = row
			}
			if entry := testserver.RequireEntry(t, testserver.ReadEntries(t, handler, issue.Key), "the ask of asks.md", graphstore.KindAsk+":"+askID); entry.ChangedVersion != want {
				t.Errorf("GET /api/v1/issues/%s/decisions (decisionread's walker.changed) over %s reads the ask at changed_version %d, want %d: version %d rewords it, and its block's row names version %d",
					issue.Key, v.Name, entry.ChangedVersion, want, latest+1, row)
			}
		})
	}
}

func declaredStaleLink(t *testing.T) {
	for _, branch := range []struct {
		name     string
		declared int
		write    func(f *testserver.StaleFixture)
	}{
		{"the version the tie was written in", 1, func(f *testserver.StaleFixture) { f.Say("gRPC for every service.") }},
		{"the version that stood when the requirement changed", 2, func(f *testserver.StaleFixture) {
			f.Say("gRPC for every service.")
			f.Reword("One, rewritten.")
			f.Say("GraphQL for every service.")
		}},
	} {
		for _, v := range variantsNotDeclaringTheReadVersion() {
			t.Run(branch.name+", "+v.Name, func(t *testing.T) {
				handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour})
				apitest.AddVersionFormTable(t, database)
				apitest.CreateReferenceAPIProject(t, handler, "SVK")
				issue := apitest.CreateSpecIssue(t, handler, "SVK", ":::requirement{#r1}\nOne.\n:::\n\n:::requirement{#r2}\nTwo.\n:::\n")
				fixture := &testserver.StaleFixture{T: t, Handler: handler, Issue: issue, Spec: apitest.ReadDecisionDocument(t, database, issue.Key, "spec")}
				fixture.Say("REST for every service.")
				choices := apitest.ReadDecisionDocument(t, database, issue.Key, "choices-md")
				fixture.Node = choices.Address("d1")
				branch.write(fixture)
				apitest.StoreDeclaredVersion(t, database, choices.Id, branch.declared, v)
				fixture.RequireStale("GET /api/v1/issues/{key}/decisions (decisionread's walker.sameWords) reading "+branch.name+" over "+v.Name, !v.Newer)
			})
		}
	}
}

func declaredApprovedCarry(t *testing.T) {
	for _, v := range variantsNotDeclaringTheReadVersion() {
		t.Run(v.Name, func(t *testing.T) {
			handler, database, _ := testserver.SettlingCarryDocuments(t, 20*time.Millisecond)
			document := approveThenChange(t, handler, "A carry over a declared version", "\n"+apitest.WaveAsk, waveBlock)
			apitest.StoreDeclaredVersion(t, database, document.artifactID, 1, v)
			edited := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+document.artifactID+"/edits", map[string]any{
				"actor": apitest.SessionActor(),
				"ops":   []map[string]string{apitest.ReplaceOp("behind a flag and a canary.", "behind a flag, a canary and a dial.")},
			})
			requireDeclaredOutcome(t, "POST /api/v2/artifacts/{id}/edits (approvedVersion)", v, edited, http.StatusOK)
			live := testserver.DocumentMarkdown(t, handler, document.artifactID)
			uploaded := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v2/issues/"+document.issueKey+"/artifacts", map[string]any{
				"actor": apitest.SessionActor(), "name": "spec.md", "content": strings.Replace(live, "The service ships", "The service now ships", 1),
				"precondition": apitest.UploadBase(t, handler, document.artifactID),
			})
			requireDeclaredOutcome(t, "POST /api/v2/issues/{key}/artifacts (approvedVersion)", v, uploaded, http.StatusCreated)
		})
	}
}

func declaredRestoredApproval(t *testing.T) {
	for _, v := range variantsNotDeclaringTheReadVersion() {
		t.Run(v.Name, func(t *testing.T) {
			handler, database, _ := testserver.SettlingCarryDocuments(t, 20*time.Millisecond)
			issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Name a version of a declared approved text", respellSpec)
			artifactID := issue.PrimaryArtifactID
			testserver.AwaitSettled(t, database, artifactID)
			another := pmdoc.RendererVersion - 1
			apitest.RespellVersion(t, database, artifactID, 1, &another)
			if review := apitest.ReviewDocument(t, handler, artifactID, "alice", "approved", ""); review.Version != 1 {
				t.Fatalf("review = %#v, want an approval of version 1", review)
			}
			apitest.StoreDeclaredVersion(t, database, artifactID, 1, v)
			named := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+artifactID+"/versions",
				map[string]string{"summary": "nothing changed"}, "alice")
			if named.Code != http.StatusCreated {
				t.Fatalf("name a version over %s: status=%d body=%s", v.Name, named.Code, named.Body.String())
			}
			apitest.WaitForArtifactVersion(t, handler, artifactID, 2)
			if v.Newer {
				apitest.RequireNoCarry(t, handler, artifactID, 1, "stale")
				return
			}
			apitest.RequireReviewCarriedWith(t, handler, artifactID, 2, 1, apitest.RestoreSentence(1), nil)
		})
	}
}

func declaredReopenFollow(t *testing.T) {
	for _, branch := range []struct {
		name   string
		before func(t *testing.T, handler http.Handler, artifactID string)
	}{
		{"the keep-turn rule (changesAskAttributesAlone) over an approval request waiting on the person", func(t *testing.T, handler http.Handler, artifactID string) {
			apitest.RequestApproval(t, handler, artifactID)
		}},
		{"the carry (followVersion) over an approval", func(t *testing.T, handler http.Handler, artifactID string) {
			if review := apitest.ReviewDocument(t, handler, artifactID, "alice", "approved", ""); review.Version != 1 {
				t.Fatalf("review = %#v, want an approval of version 1", review)
			}
		}},
	} {
		for _, v := range variantsNotDeclaringTheReadVersion() {
			t.Run(branch.name+", "+v.Name, func(t *testing.T) {
				handler, database, _ := testserver.SettlingCarryDocuments(t, apitest.PastTheRun)
				issue := apitest.CreateInteractionIssue(t, handler, "TEST", "A reopen over a declared version", "Context.\n")
				artifactID := issue.PrimaryArtifactID
				branch.before(t, handler, artifactID)
				apitest.CloseArtifactIssue(t, handler, issue.Key)
				apitest.InsertDeclaredVersion(t, database, artifactID, 2, apitest.VersionText(t, database, artifactID, 1)+"\nWritten while the issue was closed.\n", v)
				reopened := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]string{"status": "todo"}, "alice")
				requireDeclaredOutcome(t, branch.name+" PATCH /api/v1/issues/{key} (reopen)", v, reopened, http.StatusOK)
			})
		}
	}
}

func declaredKeptTurn(t *testing.T) {
	for _, v := range variantsNotDeclaringTheReadVersion() {
		t.Run(v.Name, func(t *testing.T) {
			handler, database, _ := testserver.SettlingCarryDocuments(t, apitest.PastTheRun)
			issue := apitest.CreateInteractionIssue(t, handler, "TEST", "A kept turn over a declared version", respellSpec)
			artifactID := issue.PrimaryArtifactID
			request := apitest.RequestApproval(t, handler, artifactID)
			apitest.CloseArtifactIssue(t, handler, issue.Key)
			apitest.InsertDeclaredVersion(t, database, artifactID, 2, apitest.VersionText(t, database, artifactID, 1), apitest.DeclaredVariant{})
			another := pmdoc.RendererVersion - 1
			apitest.RespellVersion(t, database, artifactID, 1, &another)
			apitest.StoreDeclaredVersion(t, database, artifactID, 1, v)
			if reopened := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]string{"status": "todo"}, "alice"); reopened.Code != http.StatusOK {
				t.Fatalf("reopen over %s: status=%d body=%s", v.Name, reopened.Code, reopened.Body.String())
			}
			requested, waiting := 2, "human"
			if v.Newer {
				requested, waiting = 1, "agent"
			}
			moved := apitest.ReadCarriedAsk(t, handler, request.ID)
			if ask := testserver.ReadBlockAsk(t, handler, request.ID); moved.Approval.Version != 2 || moved.Approval.RequestedVersion != requested || ask.WaitingOn != waiting {
				t.Errorf("the reopen's move (restoresApprovedText) over %s leaves the request waiting on %q at version %d requested at %d, want it waiting on %q at version 2 requested at %d",
					v.Name, ask.WaitingOn, moved.Approval.Version, moved.Approval.RequestedVersion, waiting, requested)
			}
		})
	}
}

func halfDonePrune(t *testing.T, database *store.Store, artifactID string) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		insert into doc_checkpoints (artifact_id, ceiling)
		select artifact_id, max(version) from doc_updates where artifact_id = $1::uuid group by artifact_id
	`, artifactID); err != nil {
		t.Fatalf("checkpoint a prune of %s: %v", artifactID, err)
	}
	if written, err := database.Pool.Exec(context.Background(), `
		insert into doc_updates (artifact_id, version, update)
		select artifact_id, version + 1, update from doc_updates where artifact_id = $1::uuid order by version desc limit 1
	`, artifactID); err != nil || written.RowsAffected() != 1 {
		t.Fatalf("leave an update above the prune's ceiling of %s: %v", artifactID, err)
	}
}

func unloadableStoredText(t *testing.T, v apitest.DeclaredVariant) (http.Handler, *apitest.InvalidLoadOnceStore, string, model.Artifact) {
	t.Helper()
	var broken *apitest.InvalidLoadOnceStore
	var service *docs.Service
	handler, database := testserver.NewInteractionHandler(t, func(database *store.Store) docs.API {
		broken = &apitest.InvalidLoadOnceStore{VersionedStore: docs.NewPgVersioned(database), Invalid: make(map[string]bool)}
		service = docs.New(docs.Deps{Store: database, Persistence: broken, Settle: time.Hour, Identity: apitest.HeaderIdentity(database)})
		testcleanup.Add(t, func() { _ = service.Shutdown(context.Background()) })
		return service
	})
	issue := apitest.CreateInteractionIssue(t, handler, "SVT", "Stored text over a history that does not load", "The spec.\n")
	document := apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "asked.md", "Intro.\n").Artifact
	apitest.WriteBrowserDocument(t, service, document.ID, declaredAskText)
	if err := service.SettleIssueDocuments(context.Background(), issue.Key); err != nil {
		t.Fatalf("settle the browser's edit: %v", err)
	}
	latest := len(apitest.DocumentVersions(t, handler, document.ID))
	if stored := apitest.VersionText(t, database, document.ID, latest); !strings.Contains(stored, "Which count goes first?") {
		t.Fatalf("the settlement left version %d holding %q, want the browser's ask", latest, stored)
	}
	apitest.StoreNewerElement(t, service, database, document.ID, latest, v)
	apitest.StoreDeclaredVersion(t, database, document.ID, latest, v)
	halfDonePrune(t, database, document.ID)
	// An open document that only lacks newer rows is read without a whole load.
	// One whose history another server replaced is not.
	if _, err := database.Pool.Exec(context.Background(), `
		insert into doc_room_state (artifact_id, generation) values ($1::uuid, 1)
		on conflict (artifact_id) do update set generation = doc_room_state.generation + 1
	`, document.ID); err != nil {
		t.Fatalf("replace the history of %s: %v", document.ID, err)
	}
	return handler, broken, issue.Key, document
}

func declaredStoredText(t *testing.T) {
	for _, v := range variantsNotDeclaringTheReadVersion() {
		t.Run(v.Name, func(t *testing.T) {
			handler, broken, issueKey, document := unloadableStoredText(t, v)
			for _, target := range []string{"/api/v2/artifacts/" + document.ID + "?include=text", "/api/v1/issues/" + issueKey + "/artifacts/" + document.Slug + "/text"} {
				broken.FailNextLoad(document.ID)
				response := apitest.TextRead(t, handler, target, true)
				requireDeclaredOutcome(t, "GET "+target+" over a history that does not load (storedAskedText)", v, response, http.StatusOK)
				if !v.Newer && !strings.Contains(response.Body.String(), "Which count goes first?") {
					t.Errorf("GET %s (storedAskedText) over %s answers %s, want the stored version's ask", target, v.Name, apitest.AbbreviateAnswer(response.Body.Bytes()))
				}
			}
		})
	}
}

func declaredBatchStoredText(t *testing.T) {
	for _, v := range variantsNotDeclaringTheReadVersion() {
		t.Run(v.Name, func(t *testing.T) {
			handler, broken, issueKey, document := unloadableStoredText(t, v)
			target := "/api/v2/issues/" + issueKey + "/artifacts?include=text"
			broken.FailNextLoad(document.ID)
			response := apitest.TextRead(t, handler, target, true)
			requireDeclaredOutcome(t, "GET "+target+" over a history that does not load (documentTexts, askedTexts, storedAskedText)", v, response, http.StatusOK)
			if v.Newer || response.Code != http.StatusOK {
				return
			}
			listed := apitest.DecodeBody[core.PageForTest[struct {
				ID       string  `json:"id"`
				Markdown *string `json:"markdown"`
			}]](t, response)
			var asked *string
			for _, item := range listed.Items {
				if item.ID == document.ID {
					asked = item.Markdown
				}
			}
			if len(listed.Items) < 2 || asked == nil || !strings.Contains(*asked, "Which count goes first?") {
				t.Errorf("GET %s (documentTexts, askedTexts, storedAskedText) over %s answers %s, want both of the issue's documents, asked.md's row holding the stored version's ask",
					target, v.Name, apitest.AbbreviateAnswer(response.Body.Bytes()))
			}
		})
	}
}

func declaredSnapshot(t *testing.T) {
	handler, database := testserver.BlockIndexHandler(t)
	apitest.AddVersionFormTable(t, database)
	apitest.CreateReferenceAPIProject(t, handler, "SVS")
	another := pmdoc.RendererVersion - 1
	for _, v := range declaredVariants() {
		issue := apitest.DeclaredIssue(t, handler, "SVS", respellSpec)
		apitest.RespellVersion(t, database, issue.PrimaryArtifactID, 1, &another)
		apitest.StoreDeclaredVersion(t, database, issue.PrimaryArtifactID, 1, v)
		comment := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
			"anchor": map[string]string{"artifact": "spec", "quote": "ships behind a flag"},
			"body":   "Which flag?",
		}, "alice")
		if comment.Code != http.StatusCreated {
			t.Fatalf("anchor a comment over %s: status=%d body=%s", v.Name, comment.Code, comment.Body.String())
		}
		if versions := apitest.DocumentVersions(t, handler, issue.PrimaryArtifactID); (len(versions) > 1) != v.Newer {
			t.Errorf("the anchored comment (SnapshotVersion) over %s leaves the spec at %d versions, want a new version %t", v.Name, len(versions), v.Newer)
		}
	}
}

func declaredSettlement(t *testing.T) {
	for _, v := range variantsNotDeclaringTheReadVersion() {
		t.Run(v.Name, func(t *testing.T) {
			service, handler, database, _ := testserver.BrowserDocumentServer(t)
			issue := apitest.CreateInteractionIssue(t, handler, "TEST", "A settlement over a declared version", respellSpec)
			artifactID := issue.PrimaryArtifactID
			another := pmdoc.RendererVersion - 1
			apitest.RespellVersion(t, database, artifactID, 1, &another)
			apitest.StoreDeclaredVersion(t, database, artifactID, 1, v)
			apitest.WriteBrowserDocument(t, service, artifactID, strings.Replace(respellSpec, "- third\n", "- fourth\n", 1))
			apitest.WriteBrowserDocument(t, service, artifactID, respellSpec)
			if err := service.SettleIssueDocuments(context.Background(), issue.Key); err != nil {
				t.Fatalf("settle the spec over %s: %v", v.Name, err)
			}
			if versions := apitest.DocumentVersions(t, handler, artifactID); (len(versions) > 1) != v.Newer {
				t.Errorf("the settlement (settlement.commitVersion) over %s leaves the spec at %d versions, want a new version %t", v.Name, len(versions), v.Newer)
			}
		})
	}
}

func declaredRebuild(t *testing.T) {
	handler, database, broken := testserver.NewBrokenTestServer(t)
	apitest.AddVersionFormTable(t, database)
	issue := apitest.CreateArtifactIssue(t, handler)
	for index, v := range declaredVariants() {
		for at, rebuild := range []struct {
			name, route string
			body        map[string]any
		}{
			{"POST /api/v1/artifacts/{id}/rebuild", "/api/v1/artifacts/%s/rebuild", map[string]any{}},
			{"POST /api/v2/artifacts/{id}/rebuilds", "/api/v2/artifacts/%s/rebuilds", map[string]any{}},
			{"POST /api/v1/artifacts/{id}/rebuild with markdown", "/api/v1/artifacts/%s/rebuild", map[string]any{"markdown": "Rebuilt.\n"}},
			{"POST /api/v2/artifacts/{id}/rebuilds with markdown", "/api/v2/artifacts/%s/rebuilds", map[string]any{"markdown": "Rebuilt.\n"}},
		} {
			created := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/artifacts", map[string]string{
				"name": fmt.Sprintf("rebuild-%d-%d.md", index, at), "content": "Before.\n",
			}, "alice")
			if created.Code != http.StatusCreated {
				t.Fatalf("upload the document %s rebuilds: status=%d body=%s", rebuild.name, created.Code, created.Body.String())
			}
			document := apitest.DecodeBody[apitest.UploadedArtifact](t, created).Artifact
			apitest.StoreDeclaredVersion(t, database, document.ID, 1, v)
			broken.FailNextLoad(document.ID)
			response := apitest.DispatchRequest(t, handler, http.MethodPost, fmt.Sprintf(rebuild.route, document.ID), rebuild.body, "alice")
			requireDeclaredOutcome(t, rebuild.name, v, response, http.StatusOK)
		}
	}
}

func declaredSpecForm(t *testing.T) {
	const second = "The hold of one session on one work unit."
	for _, v := range variantsNotDeclaringTheReadVersion() {
		t.Run(v.Name, func(t *testing.T) {
			tree := testserver.NewSpecFormTree(t, testserver.TestServerOptions{SpecRoots: "ACME-1"})
			y := apitest.CreateFormIssue(t, tree.Handler, tree.Root, "Y", "# Spec\n\n"+apitest.FormRequirement("clean", "Dispatch shows each record."))
			x := apitest.CreateFormIssue(t, tree.Handler, tree.Root, "X", apitest.SpecWithTerms(apitest.TermLine("gale", "A strong wind of one coast.")))
			apitest.ApproveFormDocument(t, tree.Handler, x.PrimaryArtifactID)
			apitest.ReviseDocument(t, tree.Handler, x.PrimaryArtifactID, "A strong wind", "A strong and cold wind", 2)
			a := apitest.CreateFormIssue(t, tree.Handler, tree.Root, "A", apitest.SpecWithTerms(apitest.TermLine("lease", apitest.LeaseDefinition)))
			apitest.ApproveFormDocument(t, tree.Handler, a.PrimaryArtifactID)
			b := apitest.CreateFormIssue(t, tree.Handler, tree.Outside, "B", apitest.SpecWithTerms(apitest.TermLine("lease", apitest.OtherLease)))
			apitest.ApproveFormDocument(t, tree.Handler, b.PrimaryArtifactID)
			apitest.ReparentFormIssue(t, tree.Handler, b.Key, tree.Root)
			testserver.ApproveRevisionThrough(t, tree, tree.Handler, a, apitest.TermLine("lease", apitest.LeaseDefinition), apitest.TermLine("lease", second), 2)
			testserver.AwaitSettled(t, tree.Database, y.PrimaryArtifactID, x.PrimaryArtifactID, a.PrimaryArtifactID)
			apitest.AddVersionFormTable(t, tree.Database)
			apitest.StoreDeclaredVersion(t, tree.Database, y.PrimaryArtifactID, 1, v)
			apitest.StoreDeclaredVersion(t, tree.Database, x.PrimaryArtifactID, 1, v)
			apitest.StoreDeclaredVersion(t, tree.Database, a.PrimaryArtifactID, 1, v)

			read := testserver.SpecFormReadOf(t, tree.Handler, y.PrimaryArtifactID)
			unreadable := slices.ContainsFunc(read.Findings, func(finding core.SpecFormFindingForTest) bool {
				return finding.Rule == "unreadable" && finding.Version == 1
			})
			if unreadable != v.Newer {
				t.Errorf("the read of Y's version 1 (specFormJudge.read) over %s holds the unreadable finding %t, want %t: %#v", v.Name, unreadable, v.Newer, read.Findings)
			}
			unread := testserver.SpecFormReadOf(t, tree.Handler, x.PrimaryArtifactID).Unread
			named := func(line string) bool {
				return slices.ContainsFunc(unread, func(record core.SpecFormUnreadForTest) bool { return record.Line == line })
			}
			if line := specform.UnreadLine("spec.md", 1, x.Key); named(line) != v.Newer {
				t.Errorf("the read of X's version 2 (approvedSpecTexts) over %s names its approved version 1 in unread %t, want %t: %#v", v.Name, named(line), v.Newer, unread)
			}
			if line := apitest.OlderUnreadLine("spec.md", 1, a.Key); named(line) != v.Newer {
				t.Errorf("the read of X's version 2 (definitionJoins) over %s names A's older approved version 1 in unread %t, want %t: %#v", v.Name, named(line), v.Newer, unread)
			}
			want := core.SpecFormTermForTest{Term: "lease", Definition: second, Document: "spec.md", Version: 2, Issue: a.Key}
			if v.Newer {
				want = core.SpecFormTermForTest{Term: "lease", Definition: apitest.OtherLease, Document: "spec.md", Version: 1, Issue: b.Key}
			}
			if listed, count := testserver.ListedOf(t, tree.Handler, a.PrimaryArtifactID, "lease"); count != 1 || listed != want {
				t.Errorf("the list (definitionJoins) over %s holds lease %d times, as %#v; want once, as %#v", v.Name, count, listed, want)
			}
		})
	}
}

func declaredDefineAtAVersion(t *testing.T) {
	const words = "We spin up the node."
	for _, v := range variantsNotDeclaringTheReadVersion() {
		t.Run(v.Name, func(t *testing.T) {
			rig := testserver.NewRewriteRig(t, []string{"btw", "steer"})
			blockID := rig.UploadBlock(apitest.RewriteDocument("Wait."))
			document, version := rig.BlockDocument(blockID)
			apitest.StoreDeclaredVersion(t, rig.Database, document, version, v)
			defined, asked := rig.DefineAsks(map[string]any{"ask_id": blockID, "version": version, "words": []string{words}})
			if asked == v.Newer {
				t.Errorf("POST /api/v2/definitions of %q at version %d (blockWordingAt) over %s sends the side question %t (agent %+v), want %t",
					words, version, v.Name, asked, defined.Agent, !v.Newer)
			}
		})
	}
}

const declaredBlockLink = "[the run](https://ci.test/runs/7)"

func declaredRewriteRecord(t *testing.T) {
	document := "# Rollout\n\nThe plan for the rollout.\n\n:::ask{urgency=\"med\"}\nShip the reviewer?\nSee " + declaredBlockLink +
		" for the failing test.\n\n- Ship it: Release it today.\n- Do not file: Wait.\n:::\n"
	reply := apitest.RewriteJSON(t, "Ship the reviewer?\nThe held ask's test fails on its first call; see "+declaredBlockLink+", and ship it today or wait for a fix.",
		false, apitest.Option("Ship it", "Release it today, with the failing test."), apitest.Option("Do not file", "Wait until the test passes."))
	for _, v := range variantsNotDeclaringTheReadVersion() {
		t.Run(v.Name, func(t *testing.T) {
			rig := testserver.NewRewriteRig(t, []string{"steer"}, modeltest.Rule{Contains: apitest.RewriteMarker, Reply: modeltest.Reply{Text: reply}})
			id := rig.UploadBlock(document)
			artifactID, newest := rig.BlockDocument(id)
			apitest.StoreDeclaredVersion(t, rig.Database, artifactID, newest, v)
			row := rig.Question(id)
			rig.Rewrite(id)
			apitest.WaitUntil(t, "the stand-in's rewrite request", func() bool { return len(rig.RewriteRequests()) > 0 })
			read := decisionBlockText(rig.RewriteRequests()[0].Text)
			if markdown := strings.Contains(read, declaredBlockLink); markdown == v.Newer || (v.Newer && !strings.Contains(read, row)) {
				t.Errorf("the record of the Rewrite (blockQuestion) over %s shows the block as %q, want the link's markdown %q in it %t, and else the ask row's wording %q",
					v.Name, read, declaredBlockLink, !v.Newer, row)
			}
			state, reason := declaredRewriteEnd(t, rig.Database, id)
			if v.Newer {
				if state != model.RewriteFailed || !strings.Contains(reason, "the decision block cannot be read in its document") {
					t.Errorf("the Rewrite's keep check (keepOptionLines) over %s ends it %s with %q, want %s with the reason that the decision block cannot be read in its document",
						v.Name, state, reason, model.RewriteFailed)
				}
				return
			}
			if state != model.RewriteRewritten {
				t.Errorf("the Rewrite over %s ends %s with %q, want %s", v.Name, state, reason, model.RewriteRewritten)
			}
		})
	}
}

func declaredRewriteEnd(t *testing.T, database *store.Store, id string) (state, reason string) {
	t.Helper()
	testwait.Until(t, "ask "+id+"'s rewrite to end", func() (string, bool) {
		if err := database.Pool.QueryRow(context.Background(), `
			select state, coalesce(reason, '') from ask_rewrites where ask_id = $1::uuid`, id).Scan(&state, &reason); err != nil {
			return err.Error(), false
		}
		return fmt.Sprintf("%s (%q)", state, reason), state != model.RewriteRewriting
	})
	return state, reason
}

func decisionBlockText(request string) string {
	start := strings.Index(request, `<text kind="decision_block"`)
	if start < 0 {
		return ""
	}
	text, _, _ := strings.Cut(request[start:], "</text>")
	return text
}

func declaredOwedBlockText(t *testing.T) {
	const words = "The heavy spec decides once."
	for _, v := range variantsNotDeclaringTheReadVersion() {
		t.Run(v.Name, func(t *testing.T) {
			rig := testserver.NewOwedSpecRig(t)
			apitest.StoreDeclaredVersion(t, rig.Database, rig.SpecID, rig.Owed, v)
			query := url.Values{"to": {rig.Address("d1")}}.Encode()
			for _, target := range []string{"/api/v1/references?" + query, "/api/v2/references?" + query} {
				what := fmt.Sprintf("GET %s (VersionTexts.BlockText, versionBlockOffsets) over %s", target, v.Name)
				response := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, target, nil, "alice")
				if v.Newer {
					rig.RequireOwed(what, response)
					continue
				}
				read := apitest.DecodeBody[struct {
					Node model.GraphNode `json:"node"`
				}](t, apitest.WantStatus(t, what, response, http.StatusOK)).Node
				if read.ID != rig.RefKey+"#d1" || !strings.Contains(read.Text, words) {
					t.Errorf("%s answers the node %s with the text %q, want %s#d1 with its words %q as version %d holds them",
						what, read.ID, read.Text, rig.RefKey, words, rig.Owed)
				}
			}
		})
	}
}
