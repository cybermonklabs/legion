//go:build testhooks

package documents_test

import (
	"net/http"
	"testing"

	"github.com/reearth/ygo/crdt"
	ygsync "github.com/reearth/ygo/sync"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docspeer"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func firstLineParts(t *testing.T, doc *crdt.Doc) (*crdt.YXmlElement, []crdt.XMLNode) {
	t.Helper()
	line := doc.GetXmlFragment("prosemirror").Children()[0].(*crdt.YXmlElement)
	for line.NodeName != "paragraph" {
		line = line.Children()[0].(*crdt.YXmlElement)
	}
	return line, line.Children()
}

func TestTwoWhoBeginInALineThatAnAgentAddsWriteIntoItsOneText(t *testing.T) {
	t.Parallel()
	handler, _, deps := testserver.NewTestServer(t, testserver.TestServerOptions{TestHooks: true, BrowserPeers: true})
	documentService := deps.Docs.(*docs.Service)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "A new empty line", "Stays.\n")
	peers := []*apitest.SyncedPeer{
		apitest.ConnectBrowserPeer(t, documentService, issue.PrimaryArtifactID),
		apitest.ConnectBrowserPeer(t, documentService, issue.PrimaryArtifactID),
	}
	for _, peer := range peers {
		testcleanup.Add(t, peer.Close)
	}
	added := apitest.EditDocument(t, handler, issue.PrimaryArtifactID, map[string]any{
		"ops": []map[string]any{{"op": "insert", "markdown": "1.\n", "before": "start"}},
	})
	if added.Code != http.StatusOK {
		t.Fatalf("add an empty item: status=%d body=%s, want 200", added.Code, added.Body.String())
	}
	const empty = "1. \n\nStays.\n"
	if stored := testserver.DocumentMarkdown(t, handler, issue.PrimaryArtifactID); stored != empty {
		t.Fatalf("the document with the empty item is stored as %q, want %q", stored, empty)
	}

	begun := make([][]byte, len(peers))
	for _, peer := range peers {
		peer.Barrier(t)
	}
	for index, word := range []string{"Ann", "Bob"} {
		line, parts := firstLineParts(t, peers[index].Doc)
		begun[index] = docspeer.Transact(peers[index].Doc, func(txn *crdt.Transaction) {
			text, held := (*crdt.YXmlText)(nil), false
			if len(parts) > 0 {
				text, held = parts[0].(*crdt.YXmlText)
			}
			if !held {
				text = crdt.NewYXmlText()
				line.InsertText(txn, 0, text)
			}
			text.Insert(txn, 0, word, nil)
		})
	}
	for index, peer := range peers {
		if err := peer.Connection().Write(ygsync.EncodeUpdate(begun[index])); err != nil {
			t.Fatal(err)
		}
	}
	for _, peer := range peers {
		peer.Barrier(t)
	}
	for _, peer := range peers {
		peer.Barrier(t)
		_, parts := firstLineParts(t, peer.Doc)
		if len(parts) != 1 {
			t.Fatalf("the line holds %d parts, want the one text that both write into", len(parts))
		}
		if both := pmdoc.TextInTransaction(parts[0].(*crdt.YXmlText)); both != "AnnBob" && both != "BobAnn" {
			t.Errorf("the line holds %q, want each word once and whole", both)
		}
	}
}
