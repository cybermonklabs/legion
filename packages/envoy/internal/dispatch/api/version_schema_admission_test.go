package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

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

<<<<<<< ours
||||||| base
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

=======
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

>>>>>>> theirs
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

const declaredBlockLink = "[the run](https://ci.test/runs/7)"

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
