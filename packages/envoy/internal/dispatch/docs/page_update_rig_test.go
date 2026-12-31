package docs

import (
	"fmt"
	"log/slog"
	"slices"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"
	ygsync "github.com/reearth/ygo/sync"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/docspeer"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc/pmdoctest/crafted"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
)

func copyPageDocument(t *testing.T, state []byte, client crdt.ClientID) *crdt.Doc {
	t.Helper()
	doc := newDocumentCopy(crdt.WithClientID(client))
	testcleanup.Add(t, doc.Destroy)
	if len(state) > 0 {
		if err := decodeStoredState(doc, state); err != nil {
			t.Fatal(err)
		}
	}
	return doc
}

func elementOfType(t *testing.T, fragment *crdt.YXmlFragment, typ string) *crdt.YXmlElement {
	t.Helper()
	element := findElement(fragment, typ)
	if element == nil {
		t.Fatalf("fixture has no %s", typ)
	}
	return element
}

func findElement(fragment *crdt.YXmlFragment, typ string) *crdt.YXmlElement {
	var pending []*crdt.YXmlFragment
	pending = append(pending, fragment)
	for len(pending) > 0 {
		current := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		for _, child := range current.Children() {
			if element, ok := child.(*crdt.YXmlElement); ok {
				if element.NodeName == typ {
					return element
				}
				pending = append(pending, &element.YXmlFragment)
			}
		}
	}
	return nil
}

func firstPageText(t *testing.T, fragment *crdt.YXmlElement) *crdt.YXmlText {
	t.Helper()
	text := crafted.FirstText(&fragment.YXmlFragment)
	if text == nil {
		t.Fatal("fixture has no text")
	}
	return text
}

func requirePageStillOpen(t *testing.T, p *statusFramePage) {
	t.Helper()
	statuses := len(p.statuses)
	probe := newDocumentCopy()
	testcleanup.Add(t, probe.Destroy)
	m := probe.GetMap("page-check-barrier")
	update := docspeer.Transact(probe, func(tx *crdt.Transaction) { m.Set(tx, "barrier", true) })
	p.sendSync(ygsync.EncodeUpdate(update))
	p.readUntil("page's barrier answer", func() bool { return len(p.statuses) > statuses })
	if p.statuses[len(p.statuses)-1] != 1 {
		t.Fatalf("barrier refused: %v", p.statuses)
	}
}

func openGuardedPageRoom(t *testing.T, invalid bool) (*Service, string, *statusFramePage, *statusFramePage, guardedHistory, *storetest.LockedLog) {
	t.Helper()
	f := makeGuardedHistory(t, invalid)
	logs, logger := testLogger(slog.LevelWarn)
	database := storetest.Open(t)
	room := createDocument(t, database, "Earlier.")
	appendUpdates(t, NewPgVersioned(database), room, f.base)
	service := newTestServiceOnTo(t, database, logger)
	service.settle = time.Hour
	server := newTestServer(t, service)
	a := dialWritableStatusFramePage(t, server.URL, room)
	a.handshake()
	b := dialWritableStatusFramePage(t, server.URL, room)
	b.handshake()
	return service, room, a, b, f, logs
}

func requireRefusalMessage(t *testing.T, page *statusFramePage, client crdt.ClientID, clock uint64) {
	t.Helper()
	want := fmt.Sprintf("%s[[%d,%d]]", contracts.DocumentUpdateRefusedMessagePrefix, uint64(client), clock)
	if !slices.Contains(page.stateless, want) {
		t.Fatalf("the refused frame's socket read the stateless messages %q, want %q", page.stateless, want)
	}
}
