//go:build !race && testhooks

package plain_test

import (
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

//nolint:paralleltest // its document holds about a million CRDT items.
func TestAnIssueClosesBesideADocumentAtTheItemLimit(t *testing.T) {
	handler, database, documents := testserver.ClosedSettlementHandlerSettlingAfter(t, time.Hour)
	issue := apitest.CreateInteractionIssue(t, handler, "FULL", "Close beside a full document", "Context\n")
	notes := testserver.UploadIssueDocument(t, handler, issue.Key, "notes.md", "Notes\n").ID
	if err := documents.SettleIssueDocuments(t.Context(), issue.Key); err != nil {
		t.Fatal(err)
	}
	if err := documents.Evict(t.Context(), notes); err != nil {
		t.Fatal(err)
	}

	const typed = "Typed one.\n\nTyped two.\n\nTyped three.\n"
	blocks, err := pmdoc.Parse(typed)
	if err != nil {
		t.Fatal(err)
	}
	for _, block := range blocks.Children {
		block.Attrs.BlockID = pmdoc.Attr[string]{}
	}
	if err := docs.AppendStoredChangeForTest(t.Context(), database, notes, func(transaction *crdt.Transaction, fragment *crdt.YXmlFragment) error {
		tree, err := pmdoc.ReadInTransaction(transaction, fragment)
		if err != nil {
			return err
		}
		tree.Children = append(tree.Children, blocks.Children...)
		return pmdoc.Update(transaction, fragment, tree)
	}); err != nil {
		t.Fatal(err)
	}
	versioned := docs.NewPgVersioned(database)
	items := func(when string) int {
		t.Helper()
		loaded, err := versioned.LoadDocument(t.Context(), notes)
		if err != nil {
			t.Fatalf("load the document %s: %v", when, err)
		}
		return loaded.Doc.StructCount()
	}
	full := docs.MaxUpdateItems() - 1
	fill := full - items("before it is filled")
	if err := docs.AppendStoredChangeForTest(t.Context(), database, notes, func(transaction *crdt.Transaction, _ *crdt.YXmlFragment) error {
		filler := transaction.GetMap("decode-cap-filler")
		for entry := range fill {
			filler.Set(transaction, strconv.Itoa(entry), true)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if folded, err := versioned.Compact(t.Context(), notes, 1); err != nil || folded == 0 {
		t.Fatalf("fold the stored history into one update: %d updates folded, error %v", folded, err)
	}
	if count := items("once it is full"); count != full {
		t.Fatalf("the stored document holds %d items, want %d", count, full)
	}

	apitest.RequireTaken(t, "close the issue", apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]string{"status": "done"}, "alice"), http.StatusOK)
	if err := documents.Evict(t.Context(), notes); err != nil {
		t.Fatal(err)
	}
	if count := items("after the close"); count != full {
		t.Errorf("the close left the document %d items, want the %d it held", count, full)
	}
	if !apitest.DocumentOwesSettlement(t, database, notes) {
		t.Error("the document owes no settlement after the close, want the one the item limit refused")
	}
	read := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+notes+"/text", nil, "alice")
	if read.Code != http.StatusOK || !strings.Contains(read.Body.String(), "Typed three.") {
		t.Errorf("read the document after the close: status=%d body=%.400s, want its typed paragraphs", read.Code, read.Body.String())
	}
}
