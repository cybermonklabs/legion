//go:build testhooks

package documents_test

import (
	"net/http"
	"testing"

	"github.com/reearth/ygo/crdt"
	ygsync "github.com/reearth/ygo/sync"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
)

// A page's words are on their way to a line that somebody emptied while an agent edits the document.
func TestWordsOnTheirWayToAnEmptiedLineArriveInItBesideAnAgentsEdit(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name string
		op   map[string]any
		want string
	}{
		{"a line is added at the top", map[string]any{"op": "insert", "before": "start", "markdown": "New."}, "New.\n\nAbove.\n\nTyped.\n\nBelow.\n"},
		{"the line above is replaced by two", map[string]any{"op": "replace", "find": "Above.", "with": "New.\n\nAbove."}, "New.\n\nAbove.\n\nTyped.\n\nBelow.\n"},
		{"the line above is deleted", map[string]any{"op": "delete", "find": "Above."}, "Typed.\n\nBelow.\n"},
		{"the line below is changed", map[string]any{"op": "replace", "find": "Below.", "with": "Changed."}, "Above.\n\nTyped.\n\nChanged.\n"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			handler, _, deps := testserver.NewTestServer(t, testserver.TestServerOptions{TestHooks: true, BrowserPeers: true})
			issue := apitest.CreateInteractionIssue(t, handler, "TEST", "An emptied line", "Above.\n\nEmptied.\n\nBelow.\n")
			peer := apitest.ConnectBrowserPeer(t, deps.Docs.(*docs.Service), issue.PrimaryArtifactID)
			testcleanup.Add(t, peer.Close)
			text := func(doc *crdt.Doc) *crdt.YXmlText {
				return doc.GetXmlFragment("prosemirror").Children()[1].(*crdt.YXmlElement).Children()[0].(*crdt.YXmlText)
			}
			emptied := text(peer.Doc)
			peer.Transact(t, func(txn *crdt.Transaction, _ *crdt.YXmlFragment) error {
				emptied.Delete(txn, 0, emptied.Len())
				return nil
			})
			peer.Barrier(t)

			page := crdt.New()
			if err := crdt.ApplyUpdateV1(page, crdt.EncodeStateAsUpdateV1(peer.Doc, nil), nil); err != nil {
				t.Fatal(err)
			}
			before, typed := page.StateVector(), text(page)
			page.Transact(func(txn *crdt.Transaction) { typed.Insert(txn, 0, "Typed.", nil) })
			onTheirWay := crdt.EncodeStateAsUpdateV1(page, before)

			edited := apitest.EditDocument(t, handler, issue.PrimaryArtifactID, map[string]any{"ops": []map[string]any{test.op}})
			if edited.Code != http.StatusOK {
				t.Fatalf("the agent's edit: status=%d body=%s, want 200", edited.Code, edited.Body.String())
			}
			if err := crdt.ApplyUpdateV1(peer.Doc, onTheirWay, nil); err != nil {
				t.Fatal(err)
			}
			if err := peer.Connection().Write(ygsync.EncodeUpdate(onTheirWay)); err != nil {
				t.Fatal(err)
			}
			peer.Barrier(t)
			if stored := testserver.DocumentMarkdown(t, handler, issue.PrimaryArtifactID); stored != test.want {
				t.Errorf("the document holds %q, want %q", stored, test.want)
			}
		})
	}
}
