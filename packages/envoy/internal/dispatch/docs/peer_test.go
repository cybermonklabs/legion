package docs

import (
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/reearth/ygo/crdt"
)

const heldRoomIdleTimeout = time.Hour

func holdRoomsResident(t *testing.T, service *Service) {
	t.Helper()
	if rooms := service.srv.Rooms(); len(rooms) > 0 {
		t.Fatalf("hold the rooms resident before any room loads: the service already holds %d room(s), %v, "+
			"and ygo's idle sweeper reads the timeout from the first one", len(rooms), rooms)
	}
	service.srv.RoomIdleTimeout = heldRoomIdleTimeout
}

func newResidentReadService(t *testing.T, markdown string) (*Service, string) {
	t.Helper()
	service, id := newTestService(t)
	service.settle = time.Hour
	holdRoomsResident(t, service)
	seedServiceText(t, service, id, markdown)
	return service, id
}

type roomPeer struct {
	t          *testing.T
	service    *Service
	artifactID string
	doc        *crdt.Doc
	fragment   *crdt.YXmlFragment
	pending    crdt.StateVector
	sent       map[string]bool
}

func newRoomPeer(t *testing.T, service *Service, artifactID string, conn uint64, actor model.Actor, sent map[string]bool) *roomPeer {
	t.Helper()
	if timeout := service.srv.RoomIdleTimeout; timeout < heldRoomIdleTimeout {
		t.Fatalf("a peer of %s on a service whose rooms idle out after %v: ygo's idle sweep retires the room "+
			"under the peer once a run outlasts that; call holdRoomsResident(t, service) before its first room loads",
			actor.ID, timeout)
	}
	if err := service.warmLiveDocument(t.Context(), artifactID); err != nil {
		t.Fatalf("warm the room for %s: %v", actor.ID, err)
	}
	service.addConnection(artifactID, conn, actor)
	testcleanup.Add(t, func() { service.removeConnection(artifactID, conn) })
	if sent == nil {
		sent = map[string]bool{}
	}
	p := &roomPeer{t: t, service: service, artifactID: artifactID, doc: crdt.New(), sent: sent}
	p.fragment = p.doc.GetXmlFragment(fragmentName)
	p.sync()
	return p
}

func (p *roomPeer) sync() {
	p.t.Helper()
	if err := crdt.ApplyUpdateV1(p.doc, crdt.EncodeStateAsUpdateV1(p.room(), p.doc.StateVector()), nil); err != nil {
		p.t.Fatalf("sync the peer from the room: %v", err)
	}
}

func (p *roomPeer) room() *crdt.Doc {
	p.t.Helper()
	room := p.service.srv.GetDoc(p.artifactID)
	if room == nil {
		p.t.Fatalf("the room of %s is not resident although its service holds its rooms (holdRoomsResident), "+
			"so the peer has no room to sync from or send to", p.artifactID)
	}
	return room
}

func (p *roomPeer) edit(edit func(txn *crdt.Transaction)) {
	p.t.Helper()
	if p.pending == nil {
		p.pending = p.doc.StateVector()
	}
	p.doc.Transact(edit)
}

func (p *roomPeer) flush() {
	p.t.Helper()
	if p.pending == nil {
		return
	}
	before := p.pending
	p.pending = nil
	room := p.room()
	update := crdt.EncodeStateAsUpdateV1(p.doc, before)
	if p.sent[string(update)] {
		return
	}
	p.sent[string(update)] = true
	if err := crdt.ApplyUpdateV1(room, update, "peer"); err != nil {
		p.t.Fatalf("apply the peer's update to the room: %v", err)
	}
}

func (p *roomPeer) send(edit func(txn *crdt.Transaction)) {
	p.t.Helper()
	p.edit(edit)
	p.flush()
}

func (p *roomPeer) editTree(edit func(*pmdoc.Node) *pmdoc.Node) {
	p.t.Helper()
	p.editTreeStamped(edit, func(tree *pmdoc.Node) { pmdoc.EnsureBlockIDs(tree) })
}

func (p *roomPeer) editTreeAsAnOldPage(edit func(*pmdoc.Node) *pmdoc.Node) {
	p.t.Helper()
	p.editTreeStamped(edit, func(tree *pmdoc.Node) { pmdoc.StampMissingBlockIDs(tree, tree) })
}

func (p *roomPeer) editTreeStamped(edit func(*pmdoc.Node) *pmdoc.Node, stamp func(*pmdoc.Node)) {
	p.t.Helper()
	tree, err := treeOf(p.doc)
	if err != nil {
		p.t.Fatalf("read the peer's document: %v", err)
	}
	want := edit(tree)
	if want == nil {
		return
	}
	stamp(want)
	var updateErr error
	p.send(func(txn *crdt.Transaction) { updateErr = pmdoc.Update(txn, p.fragment, want) })
	if updateErr != nil {
		p.t.Fatalf("edit the peer's document: %v", updateErr)
	}
}

func (p *roomPeer) text(prefix string) *crdt.YXmlText {
	p.t.Helper()
	return xmlTextWithPrefix(p.t, p.fragment, prefix)
}

func xmlTextWithPrefix(t *testing.T, fragment *crdt.YXmlFragment, prefix string) *crdt.YXmlText {
	t.Helper()
	var find func(parent *crdt.YXmlFragment) *crdt.YXmlText
	find = func(parent *crdt.YXmlFragment) *crdt.YXmlText {
		for _, child := range parent.Children() {
			switch node := child.(type) {
			case *crdt.YXmlText:
				if strings.HasPrefix(node.ToString(), prefix) {
					return node
				}
			case *crdt.YXmlElement:
				if found := find(&node.YXmlFragment); found != nil {
					return found
				}
			}
		}
		return nil
	}
	text := find(fragment)
	if text == nil {
		t.Fatalf("the document holds no text starting %q", prefix)
	}
	return text
}

func (p *roomPeer) texts() []*crdt.YXmlText { return textsUnder(p.fragment, false) }

func (p *roomPeer) markableTexts() []*crdt.YXmlText { return textsUnder(p.fragment, true) }

func textsUnder(fragment *crdt.YXmlFragment, markable bool) []*crdt.YXmlText {
	var found []*crdt.YXmlText
	var walk func(parent *crdt.YXmlFragment)
	walk = func(parent *crdt.YXmlFragment) {
		for _, child := range parent.Children() {
			switch node := child.(type) {
			case *crdt.YXmlText:
				found = append(found, node)
			case *crdt.YXmlElement:
				if markable && node.NodeName == "code_block" {
					continue
				}
				walk(&node.YXmlFragment)
			}
		}
	}
	walk(fragment)
	return found
}
