package docs

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestBrowserAppendsWriteNoEventsRows is TD3 (dispatch://INFRA-7423, R5): a room's batch of
// browser updates writes its rows and its room state row and nothing else, so a browser typing
// into a document costs the event log nothing however many keystrokes it sends. Fifty keystrokes
// go through one socket with settlement held off (Settle one hour), so the only writer while they
// land is the room's own append path; they leave fifty new doc_updates rows and no events row at
// all.
//
// The positive control runs in the same test and is read by the same count: an API edit
// (Service.ApplyOps, what POST /api/v1/artifacts/{id}/edits calls) and the settlement it owes
// write the document's artifact.version event between them, and the count sees it. Without it a
// count that read nothing - the wrong table, a predicate that matches no row - would pass the
// fifty appends above.
func TestBrowserAppendsWriteNoEventsRows(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "Base line.")
	deps := testServiceDeps(database)
	deps.Settle = time.Hour
	service := New(deps)
	testcleanup.Add(t, func() { _ = service.Shutdown(context.Background()) })
	server := newTestServer(t, service)
	seedServiceText(t, service, artifactID, "Base line.\n")

	alice := connectPeer(t, server.URL, artifactID, "alice")
	if err := alice.WaitForText(peerMarkdown, storedMarkdown(t, database, artifactID), roomWait(t)); err != nil {
		t.Fatalf("the browser never received the document: %v", err)
	}
	waitForLandedAppends(t, service, artifactID)
	updatesBefore := storedUpdateCount(t, database, artifactID)
	eventsBefore := latestEventID(t, database)

	const keystrokes = 50
	paragraph := "Base line."
	for keystroke := 1; keystroke <= keystrokes; keystroke++ {
		next := fmt.Sprintf("Keystroke %d.", keystroke)
		typeOver(t, alice, paragraph, next)
		paragraph = next
	}
	// The room has to have received the last keystroke before its appends can be said to have
	// landed: waitForLandedAppends alone returns at once while the frames are still in flight.
	testwait.Until(t, "the browser's last keystroke to reach the stored document", func() (string, bool) {
		stored := storedMarkdown(t, database, artifactID)
		return stored, strings.Contains(stored, paragraph)
	})
	waitForLandedAppends(t, service, artifactID)

	if stored := storedUpdateCount(t, database, artifactID) - updatesBefore; stored != keystrokes {
		t.Fatalf("%d browser updates left %d new doc_updates rows, want one each", keystrokes, stored)
	}
	if appended := eventsAfter(t, database, eventsBefore); len(appended) != 0 {
		kinds := make([]string, 0, len(appended))
		for _, event := range appended {
			kinds = append(kinds, event.kind)
		}
		t.Fatalf("the browser's %d appends wrote the events %v, want none", keystrokes, kinds)
	}

	if _, err := joinedApplyOps(service, artifactID, []model.EditOp{
		{Op: "insert", After: "end", Markdown: "Written through the API.\n"},
	}, model.Actor{Kind: "user", ID: "alice"}, nil); err != nil {
		t.Fatalf("the API edit the control rests on: %v", err)
	}
	settleCurrentGeneration(t, service, artifactID)
	appended := eventsAfter(t, database, eventsBefore)
	kinds := make([]string, 0, len(appended))
	for _, event := range appended {
		kinds = append(kinds, event.kind)
	}
	if !slices.Contains(kinds, "artifact.version") {
		t.Fatalf("the API edit and its settlement wrote the events %v, want the artifact.version row the count above would have seen", kinds)
	}
}
