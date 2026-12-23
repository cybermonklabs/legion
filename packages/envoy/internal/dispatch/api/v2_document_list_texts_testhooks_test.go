//go:build testhooks

package api

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
)

// A list of documents with include=text reads its page's documents at once (documentTexts): the
// stamps of the documents no room holds in one batch, then each document's block references, its
// blocks' embedding states and its version in a second. Each row it answers is, byte for byte, the
// row GET /api/v2/artifacts/{id} answers for the same document with the same include= and
// Dispatch-Asks header, which reads its one document a statement at a time through documentText;
// and the row's text, its token, version, unsettled, asks and blocks are what
// GET /api/v1/artifacts/{id}/text answers, which reads through documentText too.
//
// The documents hold what each batched statement reads: blocks, a comment anchored to a paragraph
// and an ask anchored to a table's cell, an ask block, windows whose vectors are embedded, windows
// waiting for theirs and a document no window covers, and text that a version stores beside text
// that no version stores (unsettled). The project's list and the issue's are each read with and
// without the blocks, as a reader of asks and as a reader of a release before, on the server that
// wrote the documents, where some are in rooms, and on two servers holding no room, where every
// document's read is cold and its stamp is read in the batch: one reads each list first, so the
// list's cold reads fold the documents, and the other each document first, so they find the read
// cache's entries.
func TestAListOfDocumentsAnswersEachRowAsItsOwnReadDoes(t *testing.T) {
	t.Parallel()
	embedder := &fakeEmbedder{vectors: map[string][]float32{}}
	// No settlement runs during the test, so no version is written and no ask is opened between a
	// list's read and the reads it is held to.
	writer, database, deps := newTestServer(t, testServerOptions{embedder: embedder, settle: time.Hour})
	issue := createInteractionIssue(t, writer, "LIST", "Listed documents", "# Spec\n\nThe documents a list reads.\n")
	plan := createIssueDocument(t, writer, issue.Key, "plan.md",
		"# Plan\n\nFirst step.\n\n| # | Step | Due |\n| --- | --- | --- |\n| 1 | Draft | Today |\n| 2 | Review | Friday |\n\n"+readAsk)
	drift := createIssueDocument(t, writer, issue.Key, "drift.md", "# Drift\n\nThe text its history holds.\n")
	notes := createProjectDocument(t, writer, "LIST", "notes.md", "# Notes\n\nOne note.\n\nAnother note.\n")
	for path, body := range map[string]map[string]any{
		"/api/v1/issues/" + issue.Key + "/comments": {
			"body": "Which step comes first?", "anchor": map[string]string{"artifact": plan.Slug, "quote": "First step."},
		},
		"/api/v1/issues/" + issue.Key + "/asks": {
			"question": "Which day is meant?", "anchor": map[string]string{"artifact": plan.Slug, "quote": "Today"},
		},
	} {
		if created := dispatchRequest(t, writer, http.MethodPost, path, body, "alice"); created.Code != http.StatusCreated {
			t.Fatalf("POST %s: status=%d body=%s", path, created.Code, created.Body.String())
		}
	}
	windowOwedOwners(t, deps)
	processAllPending(t, database, embedder)
	later := createProjectDocument(t, writer, "LIST", "later.md", "# Later\n\nWritten once the vectors were.\n")
	windowOwedOwners(t, deps)
	last := createProjectDocument(t, writer, "LIST", "last.md", "# Last\n\nNo window covers it yet.\n")
	if _, err := database.Pool.Exec(context.Background(), `update artifact_versions set markdown = $2 where artifact_id = $1`,
		drift.ID, "# Drift\n\nWhat an older build stored.\n"); err != nil {
		t.Fatalf("store other text as the drifting document's version: %v", err)
	}
	documents := []string{issue.PrimaryArtifactID, plan.ID, drift.ID, notes.ID, later.ID, last.ID}

	for _, server := range []struct {
		name      string
		handler   http.Handler
		eachFirst bool
	}{
		{name: "the server that wrote the documents", handler: writer},
		{name: "a server holding no room, reading each list first", handler: readingServer(t, database, docs.NewPgVersioned(database), nil)},
		{name: "a server holding no room, reading each document first", handler: readingServer(t, database, docs.NewPgVersioned(database), nil), eachFirst: true},
	} {
		t.Run(server.name, func(t *testing.T) {
			if server.eachFirst {
				for _, id := range documents {
					if alone := textRead(t, server.handler, "/api/v2/artifacts/"+id+"?include=text,blocks", false); alone.Code != http.StatusOK {
						t.Fatalf("read document %s alone: status=%d body=%s", id, alone.Code, alone.Body.String())
					}
				}
			}
			for _, list := range []string{"/api/v2/projects/LIST/artifacts", "/api/v2/issues/" + issue.Key + "/artifacts"} {
				for _, include := range []listedInclude{{include: "text,blocks", blocks: true}, {include: "text"}} {
					for _, readsAsks := range []bool{false, true} {
						rows := listedAsAlone(t, server.handler, list, include, readsAsks)
						if include.blocks && !readsAsks && list == "/api/v2/projects/LIST/artifacts" {
							requireWhatTheRowsRead(t, rows)
						}
					}
				}
			}
		})
	}
}
