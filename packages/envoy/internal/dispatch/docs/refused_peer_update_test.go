package docs

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"
	ygsync "github.com/reearth/ygo/sync"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/docspeer"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestARefusedPeerUpdateLeavesTheRoomAsItsOtherPeersHoldIt(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	shrinkPendingItems(t, service, nil)
	seedServiceText(t, service, artifactID, "hello world")
	server := httptest.NewServer(http.HandlerFunc(service.ServeHTTP))
	testcleanup.Add(t, server.Close)
	alpha := connectWriter(t, server.URL, artifactID, "alice")
	beta := connectWriter(t, server.URL, artifactID, "alice")
	testwait.Until(t, "both peers to hold the room's document", func() (string, bool) {
		a, b := strings.TrimSpace(peerMarkdown(alpha)), strings.TrimSpace(peerMarkdown(beta))
		return fmt.Sprintf("alpha %q, beta %q", a, b), a == "hello world" && b == "hello world"
	})

	unrelated := crdt.New()
	if err := crdt.ApplyUpdateV1(unrelated, crdt.EncodeStateAsUpdateV1(alpha.Doc, nil), nil); err != nil {
		t.Fatalf("copy the peer's document: %v", err)
	}
	after := docspeer.Transact(unrelated, typeParagraph(unrelated, "after"))

	fragment := alpha.Doc.GetXmlFragment(fragmentName)
	var editErr error
	deletion := docspeer.Transact(alpha.Doc, func(txn *crdt.Transaction) {
		tree, err := pmdoc.ReadInTransaction(txn, fragment)
		if err != nil {
			editErr = err
			return
		}
		if len(tree.Children) != 1 || len(tree.Children[0].Children) != 1 {
			editErr = errors.New("the document is not one paragraph of one text run")
			return
		}
		tree.Children[0].Children[0].Text = "hello"
		editErr = pmdoc.Update(txn, fragment, tree)
	})
	if editErr != nil || deletion == nil {
		t.Fatalf("delete the text: update=%d bytes err=%v", len(deletion), editErr)
	}
	refused, err := crdt.MergeUpdatesV1(deletion, unknownDeleteRanges(testPendingItems+1))
	if err != nil {
		t.Fatalf("merge the deletion with the delete ranges: %v", err)
	}

	if err := alpha.Write(ygsync.EncodeUpdate(refused)); err != nil {
		t.Fatalf("send the update the room refuses: %v", err)
	}
	if err := alpha.Write(ygsync.EncodeUpdate(after)); err != nil {
		t.Fatalf("send the keystroke after it: %v", err)
	}
	testwait.Until(t, "the other peer to receive the keystroke sent after the refused update", func() (string, bool) {
		other := peerMarkdown(beta)
		return other, strings.HasPrefix(other, "after")
	})

	room := currentLiveMarkdown(t, service, artifactID)
	if other := peerMarkdown(beta); room != other {
		t.Fatalf("the room reads %q but its other peer reads %q: the room kept part of an update it sent no other peer", room, other)
	}
}

func unknownDeleteRanges(ranges int) []byte {
	far := crdt.New(crdt.WithClientID(0x7fff0001))
	text := far.GetText("far")
	far.Transact(func(txn *crdt.Transaction) {
		text.Insert(txn, 0, strings.Repeat("x", 2*ranges), nil)
	}, nil)
	far.Transact(func(txn *crdt.Transaction) {
		for index := ranges - 1; index >= 0; index-- {
			text.Delete(txn, 2*index, 1)
		}
	}, nil)
	return crdt.EncodeStateAsUpdateV1(far, far.StateVector())
}
