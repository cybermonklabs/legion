//go:build testhooks

package documents_test

import (
	"context"
	"net/http"
	"net/url"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

// document_blocks and block_refs hold the blocks and the links of a document's latest version and
// nothing of the versions before it, which is what bounds them. A restore of the database answers
// the routes that read them as the source does.
func TestAVersionThatDropsABlockAndALinkDeletesTheirRows(t *testing.T) {
	t.Parallel()
	handler, database := testserver.BlockIndexHandler(t)
	apitest.CreateReferenceAPIProject(t, handler, "RULE")
	holdIt := ":::callout{#hold-it kind=\"note\" title=\"\"}\nHold it.\n:::"
	issue := apitest.CreateSpecIssue(t, handler, "RULE", apitest.ShipIt("Ship it.")+"\n\n"+holdIt+"\n\nOther paragraph.\n")
	specRef := "dispatch://" + issue.Key + "/spec"
	shipRef, holdRef := specRef+"#b-ship%5Fit", specRef+"#b-hold-it"
	shipTarget, holdTarget := issue.Key+"/spec#ship_it", issue.Key+"/spec#hold-it"

	both := "Ship per " + shipRef + " and hold per " + holdRef + "."
	inner := "Inner item that holds per " + holdRef + "."
	notes := testserver.UploadIssueDocument(t, handler, issue.Key, "notes.md", "# Notes\n\n"+both+"\n\n- Outer item.\n  - "+inner+"\n- Another outer item.\n")
	notesRef := "dispatch://" + issue.Key + "/artifact/" + notes.Slug
	first := testserver.BlockIDsByText(t, handler, notes.ID)
	bothID, innerID := first[both], first[inner]
	if bothID == "" || innerID == "" {
		t.Fatalf("the first version's paragraphs %q and %q are not among GET …/blocks: %v", both, inner, first)
	}
	firstBlocks := listedBlockIDs(t, handler, notes.ID)
	requireBlockRefs(t, database, notes.ID, "the first version", []ruleLink{
		{bothID, "mentions", "block", holdTarget},
		{bothID, "mentions", "block", shipTarget},
		{innerID, "mentions", "block", holdTarget},
	})

	kept := "Ship per " + shipRef + "."
	testserver.UploadIssueDocument(t, handler, issue.Key, "notes.md", "# Notes\n\n"+kept+"\n\n- Outer item.\n- Another outer item.\n")
	keptID := testserver.BlockIDsByText(t, handler, notes.ID)[kept]
	if keptID == "" {
		t.Fatalf("the second version's paragraph %q is not among GET …/blocks", kept)
	}
	versionBlocks := listedBlockIDs(t, handler, notes.ID)
	var dropped []string
	for _, id := range firstBlocks {
		if !slices.Contains(versionBlocks, id) {
			dropped = append(dropped, id)
		}
	}
	if !slices.Contains(dropped, innerID) {
		t.Fatalf("the second version keeps the nested paragraph %s, want it dropped: its blocks are %v", innerID, versionBlocks)
	}
	stored := documentBlockIDs(t, database, notes.ID)
	if !slices.Equal(stored, versionBlocks) {
		t.Fatalf("document_blocks holds the blocks %v of notes.md, want exactly the latest version's %v: it dropped %v", stored, versionBlocks, dropped)
	}
	links := []ruleLink{{keptID, "mentions", "block", shipTarget}}
	requireBlockRefs(t, database, notes.ID, "the latest version", links)

	reads := []string{
		"/api/v1/artifacts/" + notes.ID + "/blocks",
		"/api/v2/block-links?" + url.Values{"from": {notesRef}, "to": {specRef}}.Encode(),
		"/api/v2/references?" + url.Values{"to": {shipRef}}.Encode(),
		"/api/v2/references?" + url.Values{"to": {holdRef}}.Encode(),
	}
	answers := make([]string, len(reads))
	for index, target := range reads {
		answers[index] = ruleAnswer(t, handler, target)
	}

	restored := storetest.Restore(t, database)
	restoredHandler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Store: restored, Settle: time.Hour})
	if got := documentBlockIDs(t, restored, notes.ID); !slices.Equal(got, stored) {
		t.Fatalf("the restore's document_blocks holds %v of notes.md, want %v", got, stored)
	}
	requireBlockRefs(t, restored, notes.ID, "the restore", links)
	for index, target := range reads {
		if got := ruleAnswer(t, restoredHandler, target); got != answers[index] {
			t.Fatalf("GET %s answers otherwise from the restore:\n%s\nwant\n%s", target, got, answers[index])
		}
	}
}

func listedBlockIDs(t *testing.T, handler http.Handler, artifactID string) []string {
	t.Helper()
	var ids []string
	for _, block := range apitest.DecodeBody[[]model.ArtifactBlock](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+artifactID+"/blocks", nil, "alice")) {
		ids = append(ids, block.ID)
	}
	slices.Sort(ids)
	return slices.Compact(ids)
}

func documentBlockIDs(t *testing.T, database *store.Store, artifactID string) []string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `select block_id from document_blocks where artifact_id = $1`, artifactID)
	if err != nil {
		t.Fatalf("read the document_blocks rows of %s: %v", artifactID, err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the document_blocks rows of %s: %v", artifactID, err)
	}
	slices.Sort(ids)
	return ids
}

type ruleLink [4]string

func requireBlockRefs(t *testing.T, database *store.Store, artifactID, stage string, want []ruleLink) {
	t.Helper()
	var got []ruleLink
	for _, row := range readBlockRefs(t, database, artifactID) {
		got = append(got, ruleLink{row.BlockID, row.Kind, row.ToKind, row.ToID})
	}
	byKey := func(a, b ruleLink) int { return slices.Compare(a[:], b[:]) }
	slices.SortFunc(got, byKey)
	want = slices.SortedFunc(slices.Values(want), byKey)
	if !slices.Equal(got, want) {
		t.Fatalf("%s: block_refs holds %q of %s, want exactly %q", stage, got, artifactID, want)
	}
}

func ruleAnswer(t *testing.T, handler http.Handler, target string) string {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s: status=%d body=%s", target, response.Code, response.Body.String())
	}
	return response.Body.String()
}
