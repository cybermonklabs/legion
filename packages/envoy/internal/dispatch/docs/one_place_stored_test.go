package docs

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

const twoPlacesText = "A blue sky.\n\nIntro.\n\nA blue sky.\n\nOther.\n\nTail.\n"

func storeTwoPlaces(t *testing.T, service *Service) *onePlaceDocument {
	t.Helper()
	d := newOnePlaceDocument(t, service, onePlaceText, "blue", onePlaceComments...)
	d.peerEdits(t, copyBlock(1, 0, freshBlockID))
	waitForLandedAppends(t, service, d.artifactID)
	d.requireDrawn(t, "before the document is stored", "A [blue] sky. | Intro. | A [blue] sky. | Other. | Tail.")
	settle(t, service.store, d.artifactID)
	return d
}

func serveStored(t *testing.T, d *onePlaceDocument) (*onePlaceDocument, string) {
	t.Helper()
	service := newTestServiceOn(t, storetest.SecondProcess(t, d.service.store))
	service.settle = time.Hour
	holdRoomsResident(t, service)
	server := httptest.NewServer(http.HandlerFunc(service.ServeHTTP))
	testcleanup.Add(t, server.Close)
	return &onePlaceDocument{service: service, artifactID: d.artifactID, anchors: d.anchors}, server.URL
}

type onePlaceWrites struct {
	updates, lastUpdate, versions, owed int
	rows                                string
}

func (d *onePlaceDocument) writes(t *testing.T) onePlaceWrites {
	t.Helper()
	var writes onePlaceWrites
	if err := d.service.store.Pool.QueryRow(context.Background(), `
		select (select count(*) from doc_updates where artifact_id = $1),
			(select coalesce(max(version), 0) from doc_updates where artifact_id = $1),
			(select count(*) from artifact_versions where artifact_id = $1),
			(select count(*) from doc_settlements_pending where artifact_id = $1)
	`, d.artifactID).Scan(&writes.updates, &writes.lastUpdate, &writes.versions, &writes.owed); err != nil {
		t.Fatalf("count the document's writes: %v", err)
	}
	for _, anchor := range d.anchors {
		writes.rows += d.row(t, anchor).raw + "\n"
	}
	return writes
}

func editOnPage(t *testing.T, page *docstest.Peer, edit onePlaceEdit) {
	t.Helper()
	fragment := page.Doc.GetXmlFragment(fragmentName)
	var edited error
	_, sent := page.Send(func(txn *crdt.Transaction) {
		tree, err := pmdoc.ReadInTransaction(txn, fragment)
		if err != nil {
			edited = err
			return
		}
		edit(t, tree)
		edited = pmdoc.Update(txn, fragment, tree)
	})
	if edited != nil || sent != nil {
		t.Fatalf("edit the page's document: %v; send the edit: %v", edited, sent)
	}
}

func TestAReadOfADocumentStoredWithTwoPlacesWritesNothing(t *testing.T) {
	t.Parallel()
	first := newOnePlaceService(t)
	for _, row := range []struct {
		name string
		read func(t *testing.T, d *onePlaceDocument, url string)
	}{
		{"its text", func(t *testing.T, d *onePlaceDocument, _ string) {
			if text, err := d.service.Text(context.Background(), d.artifactID); err != nil || text != twoPlacesText {
				t.Fatalf("the stored document reads %q (%v), want %q", text, err, twoPlacesText)
			}
		}},
		{"a mark of it", func(t *testing.T, d *onePlaceDocument, _ string) {
			if _, err := d.service.VerifyMark(context.Background(), d.artifactID, MarkComment, d.anchors[0].id); err != nil {
				t.Fatalf("read the comment's mark: %v", err)
			}
		}},
		{"a page that shows it", func(t *testing.T, d *onePlaceDocument, url string) {
			connectWithScope(t, url, d.artifactID, "alice", "read-write", twoPlacesText).Close()
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			d := storeTwoPlaces(t, first)
			before := d.writes(t)
			stored, url := serveStored(t, d)
			row.read(t, stored, url)
			if err := stored.service.Shutdown(context.Background()); err != nil {
				t.Fatalf("stop the service that read the document: %v", err)
			}
			if after := d.writes(t); after != before {
				t.Errorf("the read left the document's writes at %+v, want them unchanged at %+v", after, before)
			}
		})
	}
}

func TestADocumentStoredWithTwoPlacesIsSettledBeforeItsFirstEdit(t *testing.T) {
	t.Parallel()
	first := newOnePlaceService(t)
	const edited = "A blue sky.\n\nIntro.\n\nOther.\n\nTail.\n"
	agentDeletes := func(t *testing.T, d *onePlaceDocument) {
		t.Helper()
		if _, err := joinedApplyOps(d.service, d.artifactID, []model.EditOp{{Op: "delete", Block: d.anchors[0].block}}, model.Actor{Kind: "user", ID: "alice"}, nil); err != nil {
			t.Fatalf("delete the original: %v", err)
		}
	}
	for _, row := range []struct {
		name string
		edit func(t *testing.T, d *onePlaceDocument, url string)
	}{
		{"a page deletes the original", func(t *testing.T, d *onePlaceDocument, url string) {
			reader := connectWithScope(t, url, d.artifactID, "bob", "read-write", twoPlacesText)
			writer := connectWithScope(t, url, d.artifactID, "alice", "read-write", twoPlacesText)
			d.requireDrawn(t, "while two pages show the document", "A [blue] sky. | Intro. | A [blue] sky. | Other. | Tail.")
			var gone *pmdoc.Node
			editOnPage(t, writer, cutBlock(2, &gone))
			if err := reader.AwaitText(t, peerMarkdown, edited); err != nil {
				t.Fatalf("the other page: %v", err)
			}
		}},
		{"an agent deletes the original while a page shows the document", func(t *testing.T, d *onePlaceDocument, url string) {
			connectWithScope(t, url, d.artifactID, "bob", "read-write", twoPlacesText)
			d.requireDrawn(t, "while a page shows the document", "A [blue] sky. | Intro. | A [blue] sky. | Other. | Tail.")
			agentDeletes(t, d)
		}},
		{"an agent deletes the original with no page open", func(t *testing.T, d *onePlaceDocument, _ string) { agentDeletes(t, d) }},
	} {
		t.Run(row.name, func(t *testing.T) {
			stored, url := serveStored(t, storeTwoPlaces(t, first))
			row.edit(t, stored, url)
			stored.settle(t)
			stored.require(t, onePlaceWant{drawn: "A blue sky. | Intro. | Other. | Tail.", quote: "blue"})
		})
	}
}
