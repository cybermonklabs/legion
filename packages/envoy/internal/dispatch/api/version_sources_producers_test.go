package api

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/files/filestest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// TestVersionSourceProducerInputsGroup runs the producer_inputs group on its own.
func TestVersionSourceProducerInputsGroup(t *testing.T) {
	t.Parallel()
	versionSourceGroupProducerInputs(t)
}

// versionSourceGroupProducerInputs is the producer_inputs group: every producer of a Markdown
// version, driven through its real route, leaves a source row that, read by SQL and decoded, is the
// tree that producer held, with its digest and the hash of the Markdown the version stores. A file
// version, which stores no Markdown, needs no source and gets none.
func versionSourceGroupProducerInputs(t *testing.T) {
	t.Run("an issue's seeded spec, empty or not", func(t *testing.T) {
		t.Parallel()
		_, handler, database := browserDocumentService(t)
		for _, spec := range []struct{ project, markdown string }{{"SEED", "# Seeded\n\nThe seed's own words.\n"}, {"EMPTY", ""}} {
			issue := createInteractionIssue(t, handler, spec.project, "A seeded spec", spec.markdown)
			readVersionSourceRow(t, database, issue.PrimaryArtifactID, 1).requireSourceOf(t, versionCursorTree(t, database, issue.PrimaryArtifactID, 1))
		}
	})

	t.Run("an edit's snapshot and named version", func(t *testing.T) {
		t.Parallel()
		_, handler, database := browserDocumentService(t)
		issue := createInteractionIssue(t, handler, "EDIT", "Edited", "First.\n")
		for _, edit := range []struct {
			what    string
			summary string
		}{{"snapshot", ""}, {"named version", "Named by the edit"}} {
			response := sessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/edits", map[string]any{
				"ops":     []map[string]string{{"op": "insert", "after": "end", "markdown": "Added by the " + edit.what + "."}},
				"summary": edit.summary,
				"actor":   sessionActor(),
			})
			if response.Code != http.StatusOK {
				t.Fatalf("the %s's edit: status=%d body=%s", edit.what, response.Code, response.Body.String())
			}
			written := decodeBody[struct {
				Version *model.Version `json:"version"`
			}](t, response).Version
			if written == nil || written.Named != (edit.summary != "") {
				t.Fatalf("the %s's edit wrote %+v, want a version named %t", edit.what, written, edit.summary != "")
			}
			readVersionSourceRow(t, database, issue.PrimaryArtifactID, written.Number).
				requireSourceOf(t, versionCursorTree(t, database, issue.PrimaryArtifactID, written.Number))
		}
		named := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/versions", map[string]string{"summary": "Named by its route"}, "alice")
		if named.Code != http.StatusCreated {
			t.Fatalf("name a version: status=%d body=%s", named.Code, named.Body.String())
		}
		number := decodeBody[model.Version](t, named).Number
		readVersionSourceRow(t, database, issue.PrimaryArtifactID, number).requireSourceOf(t, versionCursorTree(t, database, issue.PrimaryArtifactID, number))
	})

	t.Run("a settled version", func(t *testing.T) {
		t.Parallel()
		documentService, handler, database := browserDocumentService(t)
		issue := createInteractionIssue(t, handler, "SETTLED", "A settled version", "The "+insertedWords+" brown fox jumps")
		writeBrowserMark(t, database, documentService, issue.PrimaryArtifactID, docs.MarkSpec{
			Kind: docs.MarkSuggestion, ID: "m-insert", Attrs: browserSuggestionAttrs("m-insert", "user:alice", "insert"),
		}, insertedWords+" ")
		insert := createThreadComment(t, handler, issue.Key, map[string]any{
			"body":       "Add this word.",
			"anchor":     map[string]any{"artifact": "spec", "mark_id": "m-insert"},
			"suggestion": map[string]string{"replace_with": insertedWords + " "},
		}, "alice")
		before := latestVersionOf(t, database, issue.PrimaryArtifactID)
		deleteThreadComment(t, handler, insert.ID, "alice")
		settled := latestVersionOf(t, database, issue.PrimaryArtifactID)
		if settled != before+1 {
			t.Fatalf("the delete left version %d latest, want the version it settled, %d", settled, before+1)
		}
		readVersionSourceRow(t, database, issue.PrimaryArtifactID, settled).requireSourceOf(t, versionCursorTree(t, database, issue.PrimaryArtifactID, settled))
	})

	t.Run("a settlement's version", func(t *testing.T) {
		t.Parallel()
		documentService, handler, database := browserDocumentService(t)
		issue := createInteractionIssue(t, handler, "SETTLE", "A settlement", "First.\n")
		peer := connectBrowserPeer(t, documentService, issue.PrimaryArtifactID)
		peer.appendToFirstParagraph(t, " Typed in the browser.")
		peer.barrier(t)
		before := latestVersionOf(t, database, issue.PrimaryArtifactID)
		// The last browser to leave settles the room, which versions what it typed.
		peer.closeAndWait(t)
		settled := latestVersionOf(t, database, issue.PrimaryArtifactID)
		if settled != before+1 {
			t.Fatalf("the settlement left version %d latest, want %d", settled, before+1)
		}
		readVersionSourceRow(t, database, issue.PrimaryArtifactID, settled).requireSourceOf(t, versionCursorTree(t, database, issue.PrimaryArtifactID, settled))
	})

	t.Run("a decisions step's version", func(t *testing.T) {
		t.Parallel()
		handler, database, service := settlingCarryDocuments(t, 20*time.Millisecond)
		if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": "TEST", "name": "TEST project"}, "alice"); response.Code != http.StatusCreated {
			t.Fatalf("create project: status=%d body=%s", response.Code, response.Body.String())
		}
		converted := approvedConversionSpec(t, handler, "The conversion's spec")
		seedDecisionsDocument(t, database, service, converted.issueKey, "# Decisions\n\n"+
			"## Which store holds the corpus\n\nThe person chose Postgres, and we read it as the database we already back up. "+
			"This shapes dispatch://"+converted.issueKey+"/spec#b-r1 and dispatch://"+converted.issueKey+"/spec#b-r2. "+
			"Decided in dispatch://"+converted.issueKey+"/ask/"+converted.askID+".\n\n"+
			"## The census runs first\n\nThe census reads the corpus before any view of it.\n")
		step := docs.NewDecisionStep(database, "", nil)
		step.UseDocuments(service)
		pass, err := step.RestoreAndConvert(context.Background(), "TEST", true, false)
		if err != nil || len(pass.Failed) > 0 || len(pass.Done) != 1 {
			t.Fatalf("the conversion answered %+v, %+v, %v, want the one issue converted", pass.Done, pass.Failed, err)
		}
		number := pass.Done[0].SpecVersion
		readVersionSourceRow(t, database, converted.specID, number).requireSourceOf(t, versionCursorTree(t, database, converted.specID, number))
	})

	t.Run("a rebuild from supplied markdown", func(t *testing.T) {
		t.Parallel()
		handler, database, broken := newBrokenTestServer(t)
		issue := createArtifactIssue(t, handler)
		created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]string{"name": "rebuilt.md", "content": "Before.\n"}, "alice")
		if created.Code != http.StatusCreated {
			t.Fatalf("create the document: status=%d body=%s", created.Code, created.Body.String())
		}
		artifactID := decodeBody[uploadedArtifact](t, created).Artifact.ID
		readVersionSourceRow(t, database, artifactID, 1).requireSourceOf(t, versionCursorTree(t, database, artifactID, 1))
		broken.failNextLoad(artifactID)
		rebuilt := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+artifactID+"/rebuild", map[string]any{
			"markdown": "# Rebuilt\n\nFrom the person's own text.\n",
		}, "alice")
		if rebuilt.Code != http.StatusOK || !strings.Contains(rebuilt.Body.String(), `"source_version":2`) {
			t.Fatalf("rebuild from supplied markdown: status=%d body=%s, want version 2 written", rebuilt.Code, rebuilt.Body.String())
		}
		readVersionSourceRow(t, database, artifactID, 2).requireSourceOf(t, versionCursorTree(t, database, artifactID, 2))
	})

	t.Run("a changed upload over an open comment", func(t *testing.T) {
		t.Parallel()
		_, handler, database := browserDocumentService(t)
		issue := createInteractionIssue(t, handler, "CHANGED", "A changed upload", "Anchored words stay here.\n\nOther paragraph.\n")
		comment := createThreadComment(t, handler, issue.Key, map[string]any{
			"body": "On these words.", "anchor": map[string]any{"artifact": "spec", "quote": "Anchored words"},
		}, "alice")
		uploaded := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]any{
			"name": "spec.md", "content": "Anchored words stay here.\n\nChanged paragraph.\n",
			"precondition": uploadBase(t, handler, issue.PrimaryArtifactID),
		}, "alice")
		if uploaded.Code != http.StatusCreated {
			t.Fatalf("upload the changed spec: status=%d body=%s", uploaded.Code, uploaded.Body.String())
		}
		number := decodeBody[uploadedArtifact](t, uploaded).Version.Number
		live := versionCursorTree(t, database, issue.PrimaryArtifactID, number)
		// The room took the upload with the comment's anchor marked again over its quote, which
		// proves the write went through its scratch copy; the version's source is the accepted
		// target, which holds no such mark.
		if !holdsMarkOf(live, "proofComment", comment.Anchor.MarkID) {
			livejson, _ := live.JSON()
			t.Fatalf("the document the upload left holds no mark of comment %s: %s", comment.Anchor.MarkID, livejson)
		}
		row := readVersionSourceRow(t, database, issue.PrimaryArtifactID, number)
		if holdsMarkOf(row.decodedSource(t), "proofComment", comment.Anchor.MarkID) {
			t.Fatal("the upload's source holds the comment's re-applied anchor mark, which its accepted target never held")
		}
		row.requireSourceOf(t, pmdoc.StripAnchorMarks(live))
	})

	t.Run("an unchanged upload of a checked and an unchecked room", func(t *testing.T) {
		t.Parallel()
		for _, checked := range []bool{true, false} {
			t.Run(fmt.Sprintf("checked %t", checked), func(t *testing.T) {
				t.Parallel()
				documentService, handler, database := browserDocumentService(t)
				issue := createInteractionIssue(t, handler, "KEPT", "An unchanged upload", "Before.\n")
				peer := writeBrowserBlocks(t, documentService, issue.PrimaryArtifactID,
					sourceParagraph(sourceText("Before.")), sourceList(sourceItem(checked, sourceParagraph(), sourceParagraph(sourceText("After")))))
				held := peerTree(t, peer)
				rendering := documentMarkdown(t, handler, issue.PrimaryArtifactID)
				if strings.Contains(rendering, "[ ]") || strings.Contains(rendering, "[x]") {
					t.Fatalf("the room renders %q, want its item's empty-prefix rendering, which writes no box", rendering)
				}
				uploaded := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]any{
					"name": "spec.md", "content": rendering, "precondition": uploadBase(t, handler, issue.PrimaryArtifactID),
				}, "alice")
				if uploaded.Code != http.StatusCreated {
					t.Fatalf("upload the room's own rendering: status=%d body=%s", uploaded.Code, uploaded.Body.String())
				}
				number := decodeBody[uploadedArtifact](t, uploaded).Version.Number
				requireSameTree(t, "the room after the unchanged upload", peerTree(t, peer), held)
				written := readVersionSourceRow(t, database, issue.PrimaryArtifactID, number)
				written.requireSourceOf(t, held)
				if state := firstItemChecked(t, written.decodedSource(t)); state != fmt.Sprint(checked) {
					t.Fatalf("the unchanged upload's source holds the item %s, want the room's %t, never the parsed upload's", state, checked)
				}
				if *written.markdown != rendering {
					t.Fatalf("the unchanged upload stores %q, want the room's rendering %q", *written.markdown, rendering)
				}
				// The source stands apart from the raw room's render stamp, which an upload that
				// changed nothing still leaves absent.
				if written.documentToken != nil {
					t.Fatalf("the unchanged upload's version carries document token %q, want none", *written.documentToken)
				}

				// The item's checked state flips in the room, its departure settles it, and a
				// block-id backfill passes over it: the version's source is still the tree the
				// upload left.
				peer.edit(t, func(tree *pmdoc.Node) error {
					item := tree.Children[1].Children[0]
					core := item.Attrs.Core.(pmdoc.ListItemAttrs)
					core.Checked = pmdoc.Some(!checked)
					item.Attrs.Core = core
					return nil
				})
				peer.barrier(t)
				if state := firstItemChecked(t, peerTree(t, peer)); state != fmt.Sprint(!checked) {
					t.Fatalf("the room holds the item %s after the flip, want %t", state, !checked)
				}
				peer.closeAndWait(t)
				if _, err := documentService.BackfillBlockIDs(context.Background()); err != nil {
					t.Fatalf("run a block-id backfill: %v", err)
				}
				again := readVersionSourceRow(t, database, issue.PrimaryArtifactID, number)
				if !bytes.Equal(again.sourceBytes, written.sourceBytes) || !bytes.Equal(again.contentDigest, written.contentDigest) || again.documentToken != nil {
					t.Fatalf("after the flip the unchanged upload's source reads %s with token %v, want the tree its write left with no token",
						again.decodedSourceJSON(t), again.documentToken)
				}
				keyed, found, err := store.ReadVersionSource(context.Background(), database.Pool, issue.PrimaryArtifactID, number)
				if err != nil || !found || !bytes.Equal(keyed.SourceBytes, written.sourceBytes) {
					t.Fatalf("the keyed read of the unchanged upload's source answers found=%t err=%v, want the bytes its write left", found, err)
				}
			})
		}
	})

	t.Run("lossy openings", func(t *testing.T) {
		t.Parallel()
		documentService, handler, database := browserDocumentService(t)
		issue := createInteractionIssue(t, handler, "LOSSY", "Lossy openings", "Before.\n")
		openings := []struct {
			name   string
			blocks func() []*pmdoc.Node
		}{
			{"only After", func() []*pmdoc.Node { return []*pmdoc.Node{sourceParagraph(sourceText("After"))} }},
			{"two empty paragraphs before After", func() []*pmdoc.Node {
				return []*pmdoc.Node{sourceParagraph(), sourceParagraph(), sourceParagraph(sourceText("After"))}
			}},
			{"a hard-break-only paragraph before After", func() []*pmdoc.Node {
				return []*pmdoc.Node{sourceParagraph(sourceHardBreak()), sourceParagraph(sourceText("After"))}
			}},
		}
		for stateIndex, state := range []any{nil, false, true} {
			digests := make(map[string][]byte, len(openings))
			markdowns := make(map[string]string, len(openings))
			for index, opening := range openings {
				document := uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, fmt.Sprintf("lossy-%d-%d.md", stateIndex, index), "Before.\n").Artifact.ID
				writeBrowserBlocks(t, documentService, document, sourceList(sourceItem(state, opening.blocks()...)))
				named := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+document+"/versions", map[string]string{"summary": opening.name}, "alice")
				if named.Code != http.StatusCreated {
					t.Fatalf("name a version of the item holding %s: status=%d body=%s", opening.name, named.Code, named.Body.String())
				}
				number := decodeBody[model.Version](t, named).Number
				row := readVersionSourceRow(t, database, document, number)
				row.requireSourceOf(t, versionCursorTree(t, database, document, number))
				digests[opening.name], markdowns[opening.name] = row.contentDigest, *row.markdown
			}
			for _, opening := range openings[1:] {
				if bytes.Equal(digests[opening.name], digests[openings[0].name]) {
					t.Errorf("checked %v: the item holding %s stores the digest of the item holding only After (their Markdown: %q and %q)",
						state, opening.name, markdowns[opening.name], markdowns[openings[0].name])
				}
			}
		}
	})

	t.Run("final hard breaks", func(t *testing.T) {
		t.Parallel()
		documentService, handler, database := browserDocumentService(t)
		issue := createInteractionIssue(t, handler, "BREAKS", "Final breaks", "Before.\n")
		image := func() *pmdoc.Node {
			return &pmdoc.Node{Type: "image", Attrs: pmdoc.Attrs{Core: pmdoc.ImageAttrs{Src: pmdoc.Some("p.png"), Alt: pmdoc.Some("a picture"), Title: pmdoc.Null[string]()}}}
		}
		writeBrowserBlocks(t, documentService, issue.PrimaryArtifactID,
			sourceParagraph(sourceText("One break"), sourceHardBreak()),
			sourceParagraph(sourceText("Three breaks"), sourceHardBreak(), sourceHardBreak(), sourceHardBreak()),
			&pmdoc.Node{Type: "heading", Attrs: pmdoc.Attrs{Core: pmdoc.HeadingAttrs{Level: pmdoc.Some(2.0)}}, Children: []*pmdoc.Node{sourceText("Heading"), sourceHardBreak(), sourceHardBreak()}},
			sourceParagraph(image(), sourceHardBreak()),
			sourceParagraph(image(), sourceHardBreak(), sourceHardBreak()),
			sourceParagraph(sourceHardBreak()),
		)
		named := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/versions", map[string]string{"summary": "Final breaks"}, "alice")
		if named.Code != http.StatusCreated {
			t.Fatalf("name a version: status=%d body=%s", named.Code, named.Body.String())
		}
		number := decodeBody[model.Version](t, named).Number
		room := versionCursorTree(t, database, issue.PrimaryArtifactID, number)
		row := readVersionSourceRow(t, database, issue.PrimaryArtifactID, number)
		row.requireSourceOf(t, room)
		if held, kept := countNodes(room, "hardbreak"), countNodes(row.decodedSource(t), "hardbreak"); held != 10 || kept != held {
			t.Fatalf("the room holds %d hard breaks and the source keeps %d, want all 10 kept (the version's Markdown is %q)", held, kept, *row.markdown)
		}
	})

	t.Run("a file version", func(t *testing.T) {
		t.Parallel()
		handler, database, _ := newTestServer(t, testServerOptions{files: filestest.NewMemory()})
		issue := createInteractionIssue(t, handler, "FILE", "A file", "A spec.\n")
		picture := uploadImage(t, handler, issue.Key, "diagram.png", "pixels")
		row := readVersionSourceRow(t, database, picture.Artifact.ID, picture.Version.Number)
		if row.markdown != nil || row.held {
			t.Fatalf("the picture's version stores Markdown %v with a source %t, want neither", row.markdown, row.held)
		}
	})
}

// decodedSourceJSON is the JSON of row's decoded source, for a failure message.
func (row versionSourceRow) decodedSourceJSON(t *testing.T) string {
	t.Helper()
	encoded, err := row.decodedSource(t).JSON()
	if err != nil {
		return err.Error()
	}
	return string(encoded)
}

// firstItemChecked is the checked state of the first list item of tree, as "true", "false" or
// "absent".
func firstItemChecked(t *testing.T, tree *pmdoc.Node) string {
	t.Helper()
	state := ""
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		if state != "" || node.Type != "list_item" {
			return state == ""
		}
		core, _ := node.Attrs.Core.(pmdoc.ListItemAttrs)
		if checked, held := core.Checked.Get(); held {
			state = fmt.Sprint(checked)
		} else {
			state = "absent"
		}
		return false
	})
	if state == "" {
		t.Fatal("the tree holds no list item")
	}
	return state
}

// holdsMarkOf reports whether a node of tree carries a mark of markType whose id is id.
func holdsMarkOf(tree *pmdoc.Node, markType, id string) bool {
	found := false
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		for _, mark := range node.Marks {
			if markID, held := mark.Attrs.ID().Get(); mark.Type == markType && held && markID == id {
				found = true
			}
		}
		return !found
	})
	return found
}

// countNodes counts the nodes of tree of type nodeType.
func countNodes(tree *pmdoc.Node, nodeType string) int {
	count := 0
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		if node.Type == nodeType {
			count++
		}
		return true
	})
	return count
}

func sourceText(value string) *pmdoc.Node { return &pmdoc.Node{Type: "text", Text: value} }

func sourceHardBreak() *pmdoc.Node { return &pmdoc.Node{Type: "hardbreak"} }

func sourceParagraph(inline ...*pmdoc.Node) *pmdoc.Node {
	return &pmdoc.Node{Type: "paragraph", Children: inline}
}

func sourceList(items ...*pmdoc.Node) *pmdoc.Node {
	return &pmdoc.Node{Type: "bullet_list", Attrs: pmdoc.Attrs{Core: pmdoc.BulletListAttrs{Spread: pmdoc.Some(false)}}, Children: items}
}

// sourceItem is a bullet list item holding blocks, its checkbox absent for a nil checked and the
// Boolean otherwise.
func sourceItem(checked any, blocks ...*pmdoc.Node) *pmdoc.Node {
	state := pmdoc.Null[bool]()
	if value, ok := checked.(bool); ok {
		state = pmdoc.Some(value)
	}
	return &pmdoc.Node{Type: "list_item", Attrs: pmdoc.Attrs{Core: pmdoc.ListItemAttrs{
		Label: pmdoc.Some("•"), ListType: pmdoc.Some("bullet"), Checked: state, Spread: pmdoc.Some(false),
	}}, Children: blocks}
}
