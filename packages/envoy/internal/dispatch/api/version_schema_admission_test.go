// version_schema_admission_test.go holds the routes' test of the admission by the stored schema
// version: a version that declares a schema version this build does not read is refused by that
// declaration before any parse, and each branch that parses a stored version then answers it as
// the branch answers an element this build does not know.
//
// The test reaches each branch only through a route, the browser editor's socket or a database
// write: it makes the table of the versions' forms itself (addVersionFormTable) and writes each
// declaration by SQL, in the version's form row.
package api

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

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/modeltest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/specform"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const declaredNewerElement = "\n:::" + docs.UnknownElementForTest + "{#newer-1}\nWritten by a newer build.\n:::\n"

const declaredAskText = "Intro.\n\n:::ask{#count urgency=\"low\" multiple=\"false\"}\nWhich count goes first?\n\n- Heron: The first.\n- Egret: The second.\n:::\n"

type declaredVariant struct {
	name     string
	unknown  bool
	declares int
	newer    bool
}

func declaredVariants() []declaredVariant {
	reads := pmdoc.SchemaVersion()
	return []declaredVariant{
		{name: "known elements declaring nothing"},
		{name: "known elements declaring the schema version this build reads", declares: reads},
		{name: "known elements declaring a newer schema version", declares: reads + 1, newer: true},
		{name: "an unknown element declaring nothing", unknown: true, newer: true},
		{name: "an unknown element declaring the schema version this build reads", unknown: true, declares: reads, newer: true},
	}
}

func storeDeclaredVersion(t *testing.T, database *store.Store, artifactID string, number int, v declaredVariant) string {
	t.Helper()
	addVersionFormTable(t, database)
	stored := versionText(t, database, artifactID, number)
	if v.unknown {
		stored += declaredNewerElement
	}
	var declared *int
	if v.declares > 0 {
		declared = &v.declares
	}
	var written int64
	if err := database.Pool.QueryRow(context.Background(), `
		with version as (
			update artifact_versions set markdown = $3 where artifact_id = $1::uuid and number = $2
			returning id
		), form as (
			insert into artifact_version_forms (version_id, schema_version)
			select id, $4::integer from version
			on conflict (version_id) do update set schema_version = excluded.schema_version
		)
		select count(*) from version`,
		artifactID, number, stored, declared).Scan(&written); err != nil || written != 1 {
		t.Fatalf("store version %d of %s as %s: %v (%d rows)", number, artifactID, v.name, err, written)
	}
	return stored
}

func insertDeclaredVersion(t *testing.T, database *store.Store, artifactID string, number int, markdown string, v declaredVariant) {
	t.Helper()
	addVersionFormTable(t, database)
	if v.unknown {
		markdown += declaredNewerElement
	}
	var declared *int
	if v.declares > 0 {
		declared = &v.declares
	}
	var written int64
	if err := database.Pool.QueryRow(context.Background(), `
		with version as (
			insert into artifact_versions (artifact_id, number, markdown, authors, renderer_version, doc_update_version)
			select artifact_id, $2, $3, authors, renderer_version, doc_update_version
			from artifact_versions where artifact_id = $1::uuid and number = $2 - 1
			returning id
		), form as (
			insert into artifact_version_forms (version_id, schema_version)
			select id, $4::integer from version
		)
		select count(*) from version
	`, artifactID, number, markdown, declared).Scan(&written); err != nil || written != 1 {
		t.Fatalf("insert version %d of %s as %s: %v (%d rows)", number, artifactID, v.name, err, written)
	}
}

func requireDeclaredOutcome(t *testing.T, what string, v declaredVariant, response *httptest.ResponseRecorder, known int) {
	t.Helper()
	if v.newer {
		var refusal refusalAnswer
		_ = json.Unmarshal(response.Body.Bytes(), &refusal)
		if response.Code != http.StatusConflict || refusal.Code != "DOC_NEWER_CONTENT" {
			t.Errorf("%s over %s answers %d %s, want 409 DOC_NEWER_CONTENT", what, v.name, response.Code, abbreviateAnswer(response.Body.Bytes()))
		}
		return
	}
	if response.Code/100 != known/100 {
		t.Errorf("%s over %s answers %d %s, want %d", what, v.name, response.Code, abbreviateAnswer(response.Body.Bytes()), known)
	}
}

func declaredIssue(t *testing.T, handler http.Handler, project, spec string) model.Issue {
	t.Helper()
	response := createIssueRequest(t, handler, map[string]any{"project": project, "title": "A declared version", "spec": spec, "force": true})
	if response.Code != http.StatusCreated {
		t.Fatalf("create an issue of %s: status=%d body=%s", project, response.Code, response.Body.String())
	}
	return decodeBody[model.Issue](t, response)
}

// TestADeclaredNewerSchemaVersionIsRefusedBeforeEveryParse walks each route row of the branches
// that parse a stored version with each variant of what the version holds and declares
// (declaredVariants). A version that declares the schema version after this build's and holds
// known elements alone gets the outcome of unknown content: 409 DOC_NEWER_CONTENT from the changes
// route, a version's blocks and the reads at a cut (readCutVersion, serveArtifactVersion,
// artifactBlocksAtTheCut, VersionAskedText, checkBlocksAtTheCut), a write that carries an approval
// (approvedVersion), the reopen's follow (changesAskAttributesAlone, followVersion), the text
// routes and the batch text read of an issue's documents over a history that does not load
// (storedAskedText, documentTexts, askedTexts) and the rebuilds (RebuildDocument); and the
// answer for unknown content from the branches that read past it: a pinned tree drawn without
// footnote labels (footnoteParseOf), the tree of a block that the batched reference read, the
// reference graph's read with no pin and the proposed-node read draw from its document's latest
// version, served as it is stored where a room of this process holds the state that version was
// written from (documentVersionAt, TextWithSchemaVersion, storedText), drawn without them too, a
// decision's version read past the block index that stops at a version it cannot read
// (decisionread's walker.version), a decision of a document that owes its block index left out
// of the decisions read, and its Keep 404 TARGET_NOT_FOUND, where that document's newest version
// cannot be read, and an ask's block there read at the version its block's row names
// (walker.changed), a decision's link not marked stale (walker.sameWords), an approval not
// restored (restoresApprovedText), an approval request that a reopen hands back to its agent
// (restoresApprovedText in the keep-turn rule), a new version written from the live tree
// (SnapshotVersion, settlement.commitVersion), the spec-form reads' unreadable finding and
// unread records (specFormJudge.read, approvedSpecTexts, definitionJoins), a Define of a
// decision block's words at a version of its document that sends no side question, the block's
// wording there read as empty (blockWordingAt), and a person's Rewrite of a decision block whose
// record keeps the ask row's wording (blockQuestion) and which fails because the block cannot be
// read in its document (keepOptionLines). A references read of a block of a document whose block
// index is owed, which reads the block's text at the owed version (VersionTexts.BlockText,
// versionBlockOffsets), answers 409 BLOCK_INDEX_OWED, as it answers a version holding an element
// this build does not know. Each of those differs from what the same known elements get declaring
// nothing or this build's version, which each row asserts too, so a row fails where the admission
// is taken out.
// An unknown element gets the same outcomes by its parse, declared or not. The raw download, the
// version JSON without blocks and the text at a cut of a version holding no ask block parse
// nothing, and give every variant its stored bytes.
// The background passes (the settlement's carry, the ask repair's follow, the block index's
// window pass and its dating of a block's text, the edit notices, the stored-order check, the
// decisions step's carry of a Keep across a renderer change and its census) are docs'
// TestTheBackgroundPassesAnswerADeclaredNewerVersionAsUnknownContent, and the sizing census's
// replay is TestTheSizingCensusCountsADeclaredNewerVersionUnreadable.
func TestADeclaredNewerSchemaVersionIsRefusedBeforeEveryParse(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		walk func(t *testing.T)
	}{
		{"the reads of a stored version (readCutVersion, serveArtifactVersion, artifactBlocksAtTheCut, VersionAskedText, checkBlocksAtTheCut)", declaredStoredReads},
		{"the tree of a pinned reference (footnoteParseOf)", declaredPinnedFootnotes},
		{"the trees the reads with no pin draw from a latest version served as it is stored (documentVersionAt, TextWithSchemaVersion, storedText, footnoteParseOf)", declaredLatestFootnotes},
		{"the decisions read's walk past the block index (decisionread's walker.version)", declaredDecisionWalk},
		{"the decisions read and the Keep over the newest version of a document owing its block index (decisionread's walker.changed)", declaredOwedDecision},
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
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			row.walk(t)
		})
	}
}

func declaredStoredReads(t *testing.T) {
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{settle: time.Hour})
	addVersionFormTable(t, database)
	issue := createInteractionIssue(t, handler, "SVR", "Reads of declared versions", "The spec.\n")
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
		uploadDocument(t, handler, owner, name+"-plain.md", "# Notes\n\nThe first text.\n")
		d.plain = uploadDocument(t, handler, owner, name+"-plain.md", "# Notes\n\nThe second text.\n").Artifact
		d.asked = uploadDocument(t, handler, owner, name+"-asked.md", declaredAskText).Artifact
		uploadDocument(t, handler, project, name+"-project.md", "# Notes\n\nThe first text.\n")
		d.inProject = uploadDocument(t, handler, project, name+"-project.md", "# Notes\n\nThe second text.\n").Artifact
		d.checks = declaredIssue(t, handler, "SVR", "The checks' spec.\n")
		d.verification = uploadDocument(t, handler, "/api/v1/issues/"+d.checks.Key, "verification.md", "# Verification\n\nThe checks.\n").Artifact
	}
	settleServed(t, served)
	for index, v := range variants {
		d := &held[index]
		d.plainText = storeDeclaredVersion(t, database, d.plain.ID, 2, v)
		storeDeclaredVersion(t, database, d.asked.ID, 1, v)
		storeDeclaredVersion(t, database, d.inProject.ID, 2, v)
		storeDeclaredVersion(t, database, d.verification.ID, 1, v)
	}
	cut := databaseCut(t, database)
	read := func(target string) *httptest.ResponseRecorder {
		return dispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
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
				t.Errorf("GET %s over %s answers %d %s, want 200 and the stored bytes %q", target, v.name, response.Code, abbreviateAnswer(response.Body.Bytes()), d.plainText)
			}
		}
		if response := read(plain + "/versions/2"); response.Code != http.StatusOK || decodeBody[artifactVersionText](t, response).Markdown != d.plainText {
			t.Errorf("GET %s/versions/2 over %s answers %d %s, want 200 and the stored markdown %q", plain, v.name, response.Code, abbreviateAnswer(response.Body.Bytes()), d.plainText)
		}
		for _, target := range []string{owner + "/artifacts/" + d.plain.Slug + "/blocks", project + "/artifacts/" + d.inProject.Slug + "/blocks"} {
			requireDeclaredOutcome(t, "GET "+target+" at a cut (artifactBlocksAtTheCut)", v, read(withAsOf(t, target, cut)), http.StatusOK)
		}
		requireDeclaredOutcome(t, "GET text with blocks at a cut (VersionAskedText)", v, textRead(t, handler, withAsOf(t, plain+"/text?blocks=true", cut), false), http.StatusOK)
		requireDeclaredOutcome(t, "GET the text of a document holding an ask block at a cut (VersionAskedText)", v, textRead(t, handler, withAsOf(t, "/api/v1/artifacts/"+d.asked.ID+"/text", cut), false), http.StatusOK)
		bare := textRead(t, handler, withAsOf(t, plain+"/text", cut), false)
		var text artifactText
		if err := json.Unmarshal(bare.Body.Bytes(), &text); bare.Code != http.StatusOK || err != nil || text.Markdown != d.plainText {
			t.Errorf("GET %s/text at a cut over %s answers %d %s, want 200 and the stored markdown %q, which it serves unparsed", plain, v.name, bare.Code, abbreviateAnswer(bare.Body.Bytes()), d.plainText)
		}
		requireDeclaredOutcome(t, "GET the results at a cut (checkBlocksAtTheCut)", v, read(withAsOf(t, "/api/v1/issues/"+d.checks.Key+"/results", cut)), http.StatusOK)
	}
}

func declaredPinnedFootnotes(t *testing.T) {
	handler, database := blockIndexHandler(t)
	addVersionFormTable(t, database)
	createReferenceAPIProject(t, handler, "SVF")
	variants := declaredVariants()
	issues := make([]model.Issue, len(variants))
	for index := range variants {
		issues[index] = declaredIssue(t, handler, "SVF", ":::requirement{#r1}\n"+callsDefinedFootnote+"\n:::\n\n"+footnoteDefinedOutside)
	}
	for index, v := range variants {
		storeDeclaredVersion(t, database, issues[index].PrimaryArtifactID, 1, v)
	}
	for index, v := range variants {
		t.Run(v.name, func(t *testing.T) {
			pinned := url.Values{"to": {"dispatch://" + issues[index].Key + "/spec#b-r1@v1"}}.Encode()
			for _, target := range []string{"/api/v1/references?" + pinned, "/api/v2/references?" + pinned} {
				tree := treeAt(t, handler, target, "node.pin.text_tree")
				if labelled := strings.Contains(string(tree), "footnote_reference"); labelled == v.newer {
					t.Errorf("GET %s (footnoteParseOf) over %s draws the pin's tree with footnote labels %t, want %t:\n\t%s", target, v.name, labelled, !v.newer, tree)
				}
			}
		})
	}
}

func declaredLatestFootnotes(t *testing.T) {
	handler, database, deps := newTestServer(t, testServerOptions{settle: time.Hour, browserPeers: true})
	documents := deps.Docs.(*docs.Service)
	createReferenceAPIProject(t, handler, "SVL")
	variants := declaredVariants()
	issues := make([]model.Issue, len(variants))
	for index := range variants {
		issue := declaredIssue(t, handler, "SVL", ":::requirement{#r1}\n"+callsDefinedFootnote+"\n:::\n\n"+footnoteDefinedOutside)
		requirement := refs.BlockRef("dispatch://"+issue.Key+"/spec", "r1")
		if proposed := writeStateAs(t, handler, issue.Key, requirement, graphstore.StateProposed, "alice"); proposed.Code != http.StatusOK {
			t.Fatalf("propose %s: status=%d body=%s", requirement, proposed.Code, proposed.Body.String())
		}
		peer := connectBrowserPeer(t, documents, issue.PrimaryArtifactID)
		testcleanup.Add(t, peer.close)
		issues[index] = issue
	}
	stored := make([]string, len(variants))
	for index, v := range variants {
		stored[index] = storeDeclaredVersion(t, database, issues[index].PrimaryArtifactID, 1, v)
	}
	type drawnTree struct{ target, path string }
	for index, v := range variants {
		t.Run(v.name, func(t *testing.T) {
			issue := issues[index]
			latest, err := documents.TextWithSchemaVersion(context.Background(), issue.PrimaryArtifactID)
			if served := err == nil && latest.RendererVersion != nil && latest.Text == stored[index] && latest.SchemaVersion == v.declares; !served {
				t.Errorf("the document service reads the latest text of %s's spec over %s as %q declaring %d, with a renderer version %t (%v); want version 1 as it is stored (storedText), %q declaring %d with its renderer version, so the reads take the path this row walks",
					issue.Key, v.name, latest.Text, latest.SchemaVersion, latest.RendererVersion != nil, err, stored[index], v.declares)
				return
			}
			requirement := refs.BlockRef("dispatch://"+issue.Key+"/spec", "r1")
			unpinned := url.Values{"to": {requirement}}.Encode()
			reads := []drawnTree{
				{"/api/v1/references?" + unpinned, "node.text_tree"},
				{"/api/v2/references?" + unpinned, "node.text_tree"},
				{"/api/v1/issues/" + issue.Key + "/proposed", "nodes.0.excerpt.text_tree"},
			}
			for _, route := range referenceTargetsRoutes {
				reads = append(reads, drawnTree{route.target(requirement), route.members + ".0.text_tree"})
			}
			for _, read := range reads {
				tree := treeAt(t, handler, read.target, read.path)
				if labelled := strings.Contains(string(tree), "footnote_reference"); labelled == v.newer {
					t.Errorf("GET %s (documentVersionAt, footnoteParseOf) over %s draws the requirement's tree with footnote labels %t, want %t:\n\t%s", read.target, v.name, labelled, !v.newer, tree)
				}
			}
		})
	}
}

const declaredWalkedBefore, declaredWalkedAfter = "The walk decides one way.", "The walk decides another way."

func declaredWalkedDecision(t *testing.T) (http.Handler, *store.Store, model.Issue, decisionDocument) {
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
	handler, database, _ := newTestServer(t, testServerOptions{settle: time.Hour})
	addVersionFormTable(t, database)
	createReferenceAPIProject(t, handler, "SVD")
	issue := createSpecIssue(t, handler, "SVD", "A spec.\n")
	agentUploadAs(t, handler, issue.Key, "walk.md", document(itemsUnderTheBlockBound-8, declaredWalkedBefore, ""), nil)
	walk := readDecisionDocument(t, database, issue.Key, "walk-md")
	if indexed := blockIndexVersion(t, database, walk.id); indexed == nil || *indexed != 1 {
		t.Fatalf("the first version of walk.md is indexed at %v, want 1, by its own write", indexed)
	}
	agentUploadAs(t, handler, issue.Key, "walk.md", document(itemsOverTheBlockBound, declaredWalkedAfter, ""), nil)
	agentUploadAs(t, handler, issue.Key, "walk.md", document(itemsOverTheBlockBound, declaredWalkedAfter, "The agent reads it the other way."), nil)
	if indexed := blockIndexVersion(t, database, walk.id); indexed != nil {
		t.Fatalf("the later versions of walk.md left its blocks indexed at %d, want them owed", *indexed)
	}
	return handler, database, issue, walk
}

func declaredDecisionWalk(t *testing.T) {
	for _, v := range declaredVariants() {
		t.Run(v.name, func(t *testing.T) {
			t.Parallel()
			handler, database, issue, walk := declaredWalkedDecision(t)
			storeDeclaredVersion(t, database, walk.id, 2, v)
			want := 2
			if v.newer {
				want = 3
			}
			entry := requireEntry(t, readEntries(t, handler, issue.Key), "the decision of walk.md", refs.BlockNodeKind+":"+walk.address("d1"))
			if !strings.Contains(entry.Text, declaredWalkedAfter) || entry.ChangedVersion != want {
				t.Errorf("GET /api/v1/issues/%s/decisions (decisionread's walker.version) over %s reads the decision %q at changed_version %d, want its words %q, changed in version %d",
					issue.Key, v.name, entry.Text, entry.ChangedVersion, declaredWalkedAfter, want)
			}
		})
	}
}

func declaredOwedDecision(t *testing.T) {
	for _, v := range declaredVariants() {
		t.Run(v.name, func(t *testing.T) {
			t.Parallel()
			handler, database, issue, walk := declaredWalkedDecision(t)
			node := refs.BlockNodeKind + ":" + walk.address("d1")
			sum := requireEntry(t, readEntries(t, handler, issue.Key), "the decision of walk.md", node).TextSHA256
			storeDeclaredVersion(t, database, walk.id, 3, v)
			entry, listed := entriesByNode(readEntries(t, handler, issue.Key))[node]
			kept := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+walk.id+"/blocks/d1/keep", map[string]any{"text_sha256": sum}, "alice")
			if v.newer {
				if listed {
					t.Errorf("GET /api/v1/issues/%s/decisions (decisionread's walker.changed) over %s lists the decision of walk.md %s, want it left out",
						issue.Key, v.name, asJSON(t, entry))
				}
				expectRefusal(t, "POST /api/v1/artifacts/{id}/blocks/d1/keep (decisionread's walker.changed) over "+v.name, kept, http.StatusNotFound, "TARGET_NOT_FOUND")
				return
			}
			if !listed || !strings.Contains(entry.Text, declaredWalkedAfter) || entry.ChangedVersion != 2 {
				t.Errorf("GET /api/v1/issues/%s/decisions (decisionread's walker.changed) over %s lists the decision of walk.md %t, reading %q at changed_version %d, want it listed with its words %q, changed in version 2",
					issue.Key, v.name, listed, entry.Text, entry.ChangedVersion, declaredWalkedAfter)
			}
			if kept.Code != http.StatusOK {
				t.Errorf("POST /api/v1/artifacts/{id}/blocks/d1/keep (decisionread's walker.changed) over %s answers %d %s, want 200",
					v.name, kept.Code, abbreviateAnswer(kept.Body.Bytes()))
			}
		})
	}
}

func declaredOwedAsk(t *testing.T) {
	const question = "Which transport?"
	for _, v := range declaredVariants() {
		t.Run(v.name, func(t *testing.T) {
			t.Parallel()
			handler, database, deps := newTestServer(t, testServerOptions{settle: time.Hour})
			addVersionFormTable(t, database)
			createReferenceAPIProject(t, handler, "SVA")
			issue := createSpecIssue(t, handler, "SVA", "A spec.\n")
			uploadAs(t, handler, issue.Key, "asks.md", ":::ask{#a1 urgency=\"med\" multiple=\"false\"}\n"+question+"\n\n- REST: Plain HTTP\n- gRPC: Streaming\n:::\n\nA note.\n", "alice")
			settleIssue(t, deps.Docs.(*docs.Service), issue.Key)
			asks := readDecisionDocument(t, database, issue.Key, "asks-md")
			askID := blockAskID(t, handler, issue.Key, "a1")
			row := rowChangedVersion(t, database, asks, "a1")
			latest := latestVersion(t, database, asks.id).Number
			stored := versionText(t, database, asks.id, latest)
			if !strings.Contains(stored, question) {
				t.Fatalf("version %d of asks.md holds %q, want a1's question %q", latest, stored, question)
			}
			insertDeclaredVersion(t, database, asks.id, latest+1, strings.Replace(stored, question, "Which transport ships first?", 1), v)
			if indexed := blockIndexVersion(t, database, asks.id); indexed != nil {
				t.Fatalf("the version written past the block index left asks.md indexed at %d, want it owed", *indexed)
			}
			want := latest + 1
			if v.newer {
				want = row
			}
			if entry := requireEntry(t, readEntries(t, handler, issue.Key), "the ask of asks.md", graphstore.KindAsk+":"+askID); entry.ChangedVersion != want {
				t.Errorf("GET /api/v1/issues/%s/decisions (decisionread's walker.changed) over %s reads the ask at changed_version %d, want %d: version %d rewords it, and its block's row names version %d",
					issue.Key, v.name, entry.ChangedVersion, want, latest+1, row)
			}
		})
	}
}

func declaredStaleLink(t *testing.T) {
	for _, branch := range []struct {
		name     string
		declared int
		write    func(f *staleFixture)
	}{
		{"the version the tie was written in", 1, func(f *staleFixture) { f.say("gRPC for every service.") }},
		{"the version that stood when the requirement changed", 2, func(f *staleFixture) {
			f.say("gRPC for every service.")
			f.reword("One, rewritten.")
			f.say("GraphQL for every service.")
		}},
	} {
		for _, v := range declaredVariants() {
			t.Run(branch.name+", "+v.name, func(t *testing.T) {
				t.Parallel()
				handler, database, _ := newTestServer(t, testServerOptions{settle: time.Hour})
				addVersionFormTable(t, database)
				createReferenceAPIProject(t, handler, "SVK")
				issue := createSpecIssue(t, handler, "SVK", ":::requirement{#r1}\nOne.\n:::\n\n:::requirement{#r2}\nTwo.\n:::\n")
				fixture := &staleFixture{t: t, handler: handler, issue: issue, spec: readDecisionDocument(t, database, issue.Key, "spec")}
				fixture.say("REST for every service.")
				choices := readDecisionDocument(t, database, issue.Key, "choices-md")
				fixture.node = choices.address("d1")
				branch.write(fixture)
				storeDeclaredVersion(t, database, choices.id, branch.declared, v)
				fixture.requireStale("GET /api/v1/issues/{key}/decisions (decisionread's walker.sameWords) reading "+branch.name+" over "+v.name, !v.newer)
			})
		}
	}
}

func declaredApprovedCarry(t *testing.T) {
	for _, v := range declaredVariants() {
		t.Run(v.name, func(t *testing.T) {
			t.Parallel()
			handler, database, _ := settlingCarryDocuments(t, 20*time.Millisecond)
			document := approveThenChange(t, handler, "A carry over a declared version", "\n"+waveAsk, waveBlock)
			storeDeclaredVersion(t, database, document.artifactID, 1, v)
			edited := sessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+document.artifactID+"/edits", map[string]any{
				"actor": sessionActor(),
				"ops":   []map[string]string{replaceOp("behind a flag and a canary.", "behind a flag, a canary and a dial.")},
			})
			requireDeclaredOutcome(t, "POST /api/v1/artifacts/{id}/edits (approvedVersion)", v, edited, http.StatusOK)
			live := documentMarkdown(t, handler, document.artifactID)
			uploaded := sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+document.issueKey+"/artifacts", map[string]any{
				"actor": sessionActor(), "name": "spec.md", "content": strings.Replace(live, "The service ships", "The service now ships", 1),
				"precondition": uploadBase(t, handler, document.artifactID),
			})
			requireDeclaredOutcome(t, "POST /api/v1/issues/{key}/artifacts (approvedVersion)", v, uploaded, http.StatusCreated)
		})
	}
}

func declaredRestoredApproval(t *testing.T) {
	for _, v := range declaredVariants() {
		t.Run(v.name, func(t *testing.T) {
			t.Parallel()
			handler, database, _ := settlingCarryDocuments(t, 20*time.Millisecond)
			issue := createInteractionIssue(t, handler, "TEST", "Name a version of a declared approved text", respellSpec)
			artifactID := issue.PrimaryArtifactID
			awaitSettled(t, database, artifactID)
			another := pmdoc.RendererVersion - 1
			respellVersion(t, database, artifactID, 1, &another)
			if review := reviewDocument(t, handler, artifactID, "alice", "approved", ""); review.Version != 1 {
				t.Fatalf("review = %#v, want an approval of version 1", review)
			}
			storeDeclaredVersion(t, database, artifactID, 1, v)
			named := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+artifactID+"/versions",
				map[string]string{"summary": "nothing changed"}, "alice")
			if named.Code != http.StatusCreated {
				t.Fatalf("name a version over %s: status=%d body=%s", v.name, named.Code, named.Body.String())
			}
			waitForArtifactVersion(t, handler, artifactID, 2)
			if v.newer {
				requireNoCarry(t, handler, artifactID, 1, "stale")
				return
			}
			requireReviewCarriedWith(t, handler, artifactID, 2, 1, restoreSentence(1), nil)
		})
	}
}

func declaredReopenFollow(t *testing.T) {
	for _, branch := range []struct {
		name   string
		before func(t *testing.T, handler http.Handler, artifactID string)
	}{
		{"the keep-turn rule (changesAskAttributesAlone) over an approval request waiting on the person", func(t *testing.T, handler http.Handler, artifactID string) {
			requestApproval(t, handler, artifactID)
		}},
		{"the carry (followVersion) over an approval", func(t *testing.T, handler http.Handler, artifactID string) {
			if review := reviewDocument(t, handler, artifactID, "alice", "approved", ""); review.Version != 1 {
				t.Fatalf("review = %#v, want an approval of version 1", review)
			}
		}},
	} {
		for _, v := range declaredVariants() {
			t.Run(branch.name+", "+v.name, func(t *testing.T) {
				t.Parallel()
				handler, database, _ := settlingCarryDocuments(t, pastTheRun)
				issue := createInteractionIssue(t, handler, "TEST", "A reopen over a declared version", "Context.\n")
				artifactID := issue.PrimaryArtifactID
				branch.before(t, handler, artifactID)
				closeArtifactIssue(t, handler, issue.Key)
				insertDeclaredVersion(t, database, artifactID, 2, versionText(t, database, artifactID, 1)+"\nWritten while the issue was closed.\n", v)
				reopened := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]string{"status": "todo"}, "alice")
				requireDeclaredOutcome(t, branch.name+" PATCH /api/v1/issues/{key} (reopen)", v, reopened, http.StatusOK)
			})
		}
	}
}

func declaredKeptTurn(t *testing.T) {
	for _, v := range declaredVariants() {
		t.Run(v.name, func(t *testing.T) {
			t.Parallel()
			handler, database, _ := settlingCarryDocuments(t, pastTheRun)
			issue := createInteractionIssue(t, handler, "TEST", "A kept turn over a declared version", respellSpec)
			artifactID := issue.PrimaryArtifactID
			request := requestApproval(t, handler, artifactID)
			closeArtifactIssue(t, handler, issue.Key)
			insertDeclaredVersion(t, database, artifactID, 2, versionText(t, database, artifactID, 1), declaredVariant{})
			another := pmdoc.RendererVersion - 1
			respellVersion(t, database, artifactID, 1, &another)
			storeDeclaredVersion(t, database, artifactID, 1, v)
			if reopened := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]string{"status": "todo"}, "alice"); reopened.Code != http.StatusOK {
				t.Fatalf("reopen over %s: status=%d body=%s", v.name, reopened.Code, reopened.Body.String())
			}
			requested, waiting := 2, "human"
			if v.newer {
				requested, waiting = 1, "agent"
			}
			moved := readCarriedAsk(t, handler, request.ID)
			if ask := readBlockAsk(t, handler, request.ID); moved.Approval.Version != 2 || moved.Approval.RequestedVersion != requested || ask.WaitingOn != waiting {
				t.Errorf("the reopen's move (restoresApprovedText) over %s leaves the request waiting on %q at version %d requested at %d, want it waiting on %q at version 2 requested at %d",
					v.name, ask.WaitingOn, moved.Approval.Version, moved.Approval.RequestedVersion, waiting, requested)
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

func unloadableStoredText(t *testing.T, v declaredVariant) (http.Handler, *invalidLoadOnceStore, string, model.Artifact) {
	t.Helper()
	var broken *invalidLoadOnceStore
	var service *docs.Service
	handler, database := newInteractionHandler(t, func(database *store.Store) docs.API {
		broken = &invalidLoadOnceStore{VersionedStore: testVersioned(t, database), invalid: make(map[string]bool)}
		service = docs.New(docs.Deps{Store: database, Dedicated: storetest.Dedicated(t, database.Pool), Persistence: broken, Settle: time.Hour, Identity: headerIdentity(database)})
		testcleanup.Add(t, func() { _ = service.Shutdown(context.Background()) })
		return service
	})
	issue := createInteractionIssue(t, handler, "SVT", "Stored text over a history that does not load", "The spec.\n")
	document := uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "asked.md", "Intro.\n").Artifact
	writeBrowserDocument(t, service, document.ID, declaredAskText)
	if err := service.SettleIssueDocuments(context.Background(), issue.Key); err != nil {
		t.Fatalf("settle the browser's edit: %v", err)
	}
	latest := len(documentVersions(t, handler, document.ID))
	if stored := versionText(t, database, document.ID, latest); !strings.Contains(stored, "Which count goes first?") {
		t.Fatalf("the settlement left version %d holding %q, want the browser's ask", latest, stored)
	}
	storeDeclaredVersion(t, database, document.ID, latest, v)
	halfDonePrune(t, database, document.ID)
	return handler, broken, issue.Key, document
}

func declaredStoredText(t *testing.T) {
	for _, v := range declaredVariants() {
		t.Run(v.name, func(t *testing.T) {
			t.Parallel()
			handler, broken, issueKey, document := unloadableStoredText(t, v)
			for _, target := range []string{"/api/v1/artifacts/" + document.ID + "/text", "/api/v1/issues/" + issueKey + "/artifacts/" + document.Slug + "/text"} {
				broken.failNextLoad(document.ID)
				response := textRead(t, handler, target, true)
				requireDeclaredOutcome(t, "GET "+target+" over a history that does not load (storedAskedText)", v, response, http.StatusOK)
				if !v.newer && !strings.Contains(response.Body.String(), "Which count goes first?") {
					t.Errorf("GET %s (storedAskedText) over %s answers %s, want the stored version's ask", target, v.name, abbreviateAnswer(response.Body.Bytes()))
				}
			}
		})
	}
}

func declaredBatchStoredText(t *testing.T) {
	for _, v := range declaredVariants() {
		t.Run(v.name, func(t *testing.T) {
			t.Parallel()
			handler, broken, issueKey, document := unloadableStoredText(t, v)
			target := "/api/v2/issues/" + issueKey + "/artifacts?include=text"
			broken.failNextLoad(document.ID)
			response := textRead(t, handler, target, true)
			requireDeclaredOutcome(t, "GET "+target+" over a history that does not load (documentTexts, askedTexts, storedAskedText)", v, response, http.StatusOK)
			if v.newer || response.Code != http.StatusOK {
				return
			}
			listed := decodeBody[page[struct {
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
					target, v.name, abbreviateAnswer(response.Body.Bytes()))
			}
		})
	}
}

func declaredSnapshot(t *testing.T) {
	handler, database := blockIndexHandler(t)
	addVersionFormTable(t, database)
	createReferenceAPIProject(t, handler, "SVS")
	another := pmdoc.RendererVersion - 1
	for _, v := range declaredVariants() {
		issue := declaredIssue(t, handler, "SVS", respellSpec)
		respellVersion(t, database, issue.PrimaryArtifactID, 1, &another)
		storeDeclaredVersion(t, database, issue.PrimaryArtifactID, 1, v)
		comment := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
			"anchor": map[string]string{"artifact": "spec", "quote": "ships behind a flag"},
			"body":   "Which flag?",
		}, "alice")
		if comment.Code != http.StatusCreated {
			t.Fatalf("anchor a comment over %s: status=%d body=%s", v.name, comment.Code, comment.Body.String())
		}
		if versions := documentVersions(t, handler, issue.PrimaryArtifactID); (len(versions) > 1) != v.newer {
			t.Errorf("the anchored comment (SnapshotVersion) over %s leaves the spec at %d versions, want a new version %t", v.name, len(versions), v.newer)
		}
	}
}

func declaredSettlement(t *testing.T) {
	for _, v := range declaredVariants() {
		t.Run(v.name, func(t *testing.T) {
			t.Parallel()
			service, handler, database, _ := browserDocumentServer(t)
			issue := createInteractionIssue(t, handler, "TEST", "A settlement over a declared version", respellSpec)
			artifactID := issue.PrimaryArtifactID
			another := pmdoc.RendererVersion - 1
			respellVersion(t, database, artifactID, 1, &another)
			storeDeclaredVersion(t, database, artifactID, 1, v)
			writeBrowserDocument(t, service, artifactID, strings.Replace(respellSpec, "- third\n", "- fourth\n", 1))
			writeBrowserDocument(t, service, artifactID, respellSpec)
			if err := service.SettleIssueDocuments(context.Background(), issue.Key); err != nil {
				t.Fatalf("settle the spec over %s: %v", v.name, err)
			}
			if versions := documentVersions(t, handler, artifactID); (len(versions) > 1) != v.newer {
				t.Errorf("the settlement (settlement.commitVersion) over %s leaves the spec at %d versions, want a new version %t", v.name, len(versions), v.newer)
			}
		})
	}
}

func declaredRebuild(t *testing.T) {
	handler, database, broken := newBrokenTestServer(t)
	addVersionFormTable(t, database)
	issue := createArtifactIssue(t, handler)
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
			created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]string{
				"name": fmt.Sprintf("rebuild-%d-%d.md", index, at), "content": "Before.\n",
			}, "alice")
			if created.Code != http.StatusCreated {
				t.Fatalf("upload the document %s rebuilds: status=%d body=%s", rebuild.name, created.Code, created.Body.String())
			}
			document := decodeBody[uploadedArtifact](t, created).Artifact
			storeDeclaredVersion(t, database, document.ID, 1, v)
			broken.failNextLoad(document.ID)
			response := dispatchRequest(t, handler, http.MethodPost, fmt.Sprintf(rebuild.route, document.ID), rebuild.body, "alice")
			requireDeclaredOutcome(t, rebuild.name, v, response, http.StatusOK)
		}
	}
}

func declaredSpecForm(t *testing.T) {
	const second = "The hold of one session on one work unit."
	for _, v := range declaredVariants() {
		t.Run(v.name, func(t *testing.T) {
			t.Parallel()
			tree := newSpecFormTree(t, testServerOptions{specRoots: "ACME-1"})
			y := createFormIssue(t, tree.handler, tree.root, "Y", "# Spec\n\n"+formRequirement("clean", "Dispatch shows each record."))
			x := createFormIssue(t, tree.handler, tree.root, "X", specWithTerms(termLine("gale", "A strong wind of one coast.")))
			approveFormDocument(t, tree.handler, x.PrimaryArtifactID)
			reviseDocument(t, tree.handler, x.PrimaryArtifactID, "A strong wind", "A strong and cold wind", 2)
			a := createFormIssue(t, tree.handler, tree.root, "A", specWithTerms(termLine("lease", leaseDefinition)))
			approveFormDocument(t, tree.handler, a.PrimaryArtifactID)
			b := createFormIssue(t, tree.handler, tree.outside, "B", specWithTerms(termLine("lease", otherLease)))
			approveFormDocument(t, tree.handler, b.PrimaryArtifactID)
			reparentFormIssue(t, tree.handler, b.Key, tree.root)
			approveRevisionThrough(t, tree, tree.handler, a, termLine("lease", leaseDefinition), termLine("lease", second), 2)
			awaitSettled(t, tree.database, y.PrimaryArtifactID, x.PrimaryArtifactID, a.PrimaryArtifactID)
			addVersionFormTable(t, tree.database)
			storeDeclaredVersion(t, tree.database, y.PrimaryArtifactID, 1, v)
			storeDeclaredVersion(t, tree.database, x.PrimaryArtifactID, 1, v)
			storeDeclaredVersion(t, tree.database, a.PrimaryArtifactID, 1, v)

			read := specFormReadOf(t, tree.handler, y.PrimaryArtifactID)
			unreadable := slices.ContainsFunc(read.Findings, func(finding specFormFinding) bool {
				return finding.Rule == "unreadable" && finding.Version == 1
			})
			if unreadable != v.newer {
				t.Errorf("the read of Y's version 1 (specFormJudge.read) over %s holds the unreadable finding %t, want %t: %#v", v.name, unreadable, v.newer, read.Findings)
			}
			unread := specFormReadOf(t, tree.handler, x.PrimaryArtifactID).Unread
			named := func(line string) bool {
				return slices.ContainsFunc(unread, func(record specFormUnread) bool { return record.Line == line })
			}
			if line := specform.UnreadLine("spec.md", 1, x.Key); named(line) != v.newer {
				t.Errorf("the read of X's version 2 (approvedSpecTexts) over %s names its approved version 1 in unread %t, want %t: %#v", v.name, named(line), v.newer, unread)
			}
			if line := olderUnreadLine("spec.md", 1, a.Key); named(line) != v.newer {
				t.Errorf("the read of X's version 2 (definitionJoins) over %s names A's older approved version 1 in unread %t, want %t: %#v", v.name, named(line), v.newer, unread)
			}
			want := specFormTerm{Term: "lease", Definition: second, Document: "spec.md", Version: 2, Issue: a.Key}
			if v.newer {
				want = specFormTerm{Term: "lease", Definition: otherLease, Document: "spec.md", Version: 1, Issue: b.Key}
			}
			if listed, count := listedOf(t, tree.handler, a.PrimaryArtifactID, "lease"); count != 1 || listed != want {
				t.Errorf("the list (definitionJoins) over %s holds lease %d times, as %#v; want once, as %#v", v.name, count, listed, want)
			}
		})
	}
}

func declaredDefineAtAVersion(t *testing.T) {
	const words = "We spin up the node."
	for _, v := range declaredVariants() {
		t.Run(v.name, func(t *testing.T) {
			t.Parallel()
			rig := newRewriteRig(t, []string{"btw", "steer"})
			blockID := rig.uploadBlock(rewriteDocument("Wait."))
			document, version := rig.blockDocument(blockID)
			storeDeclaredVersion(t, rig.database, document, version, v)
			defined, asked := rig.defineAsks(map[string]any{"ask_id": blockID, "version": version, "words": []string{words}})
			if asked == v.newer {
				t.Errorf("POST /api/v1/definitions of %q at version %d (blockWordingAt) over %s sends the side question %t (agent %+v), want %t",
					words, version, v.name, asked, defined.Agent, !v.newer)
			}
		})
	}
}

const declaredBlockLink = "[the run](https://ci.test/runs/7)"

func declaredRewriteRecord(t *testing.T) {
	document := "# Rollout\n\nThe plan for the rollout.\n\n:::ask{urgency=\"med\"}\nShip the reviewer?\nSee " + declaredBlockLink +
		" for the failing test.\n\n- Ship it: Release it today.\n- Do not file: Wait.\n:::\n"
	reply := rewriteJSON(t, "Ship the reviewer?\nThe held ask's test fails on its first call; see "+declaredBlockLink+", and ship it today or wait for a fix.",
		false, option("Ship it", "Release it today, with the failing test."), option("Do not file", "Wait until the test passes."))
	for _, v := range declaredVariants() {
		t.Run(v.name, func(t *testing.T) {
			t.Parallel()
			rig := newRewriteRig(t, []string{"steer"}, modeltest.Rule{Contains: rewriteMarker, Reply: modeltest.Reply{Text: reply}})
			id := rig.uploadBlock(document)
			artifactID, newest := rig.blockDocument(id)
			storeDeclaredVersion(t, rig.database, artifactID, newest, v)
			row := rig.question(id)
			rig.rewrite(id)
			pollUntil(t, 20*time.Second, "the stand-in's rewrite request", func() bool { return len(rig.rewriteRequests()) > 0 })
			read := decisionBlockText(rig.rewriteRequests()[0].Text)
			if markdown := strings.Contains(read, declaredBlockLink); markdown == v.newer || (v.newer && !strings.Contains(read, row)) {
				t.Errorf("the record of the Rewrite (blockQuestion) over %s shows the block as %q, want the link's markdown %q in it %t, and else the ask row's wording %q",
					v.name, read, declaredBlockLink, !v.newer, row)
			}
			state, reason := declaredRewriteEnd(t, rig.database, id)
			if v.newer {
				if state != model.RewriteFailed || !strings.Contains(reason, "the decision block cannot be read in its document") {
					t.Errorf("the Rewrite's keep check (keepOptionLines) over %s ends it %s with %q, want %s with the reason that the decision block cannot be read in its document",
						v.name, state, reason, model.RewriteFailed)
				}
				return
			}
			if state != model.RewriteRewritten {
				t.Errorf("the Rewrite over %s ends %s with %q, want %s", v.name, state, reason, model.RewriteRewritten)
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
	for _, v := range declaredVariants() {
		t.Run(v.name, func(t *testing.T) {
			t.Parallel()
			rig := newOwedSpecRig(t)
			storeDeclaredVersion(t, rig.database, rig.specID, rig.owed, v)
			query := url.Values{"to": {rig.address("d1")}}.Encode()
			for _, target := range []string{"/api/v1/references?" + query, "/api/v2/references?" + query} {
				what := fmt.Sprintf("GET %s (VersionTexts.BlockText, versionBlockOffsets) over %s", target, v.name)
				response := dispatchRequest(t, rig.handler, http.MethodGet, target, nil, "alice")
				if v.newer {
					rig.requireOwed(what, response)
					continue
				}
				read := decodeBody[struct {
					Node model.GraphNode `json:"node"`
				}](t, wantStatus(t, what, response, http.StatusOK)).Node
				if read.ID != rig.refKey+"#d1" || !strings.Contains(read.Text, words) {
					t.Errorf("%s answers the node %s with the text %q, want %s#d1 with its words %q as version %d holds them",
						what, read.ID, read.Text, rig.refKey, words, rig.owed)
				}
			}
		})
	}
}
