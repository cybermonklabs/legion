package docs

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strconv"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/reearth/ygo/crdt"
	ygsync "github.com/reearth/ygo/sync"

	"github.com/sjawhar/envoy/internal/dispatch/docs/docspeer"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// widenedShape is the content element of a block of typ whose children break its own rule and keep
// block+, the wider rule the shipped manifest declares for a requirement, check, plan task and
// reading, read from listVersion and created by no version.
func widenedShape(typ string) pmdoc.Element {
	return pmdoc.Element{Kind: pmdoc.ContentElement, Block: typ, Name: string(pmdoc.BlockContentBlocks)}
}

// stubRoom is the room a bare document's page apply check reads (roomFacts): its required version
// and the content shapes it holds.
type stubRoom struct {
	required int
	held     map[pmdoc.Element]bool
}

func (r stubRoom) requiredVersion() int { return r.required }

func (r stubRoom) holdsShape(e pmdoc.Element) bool { return r.held[e] }

// listSeed is pageCheckSeed whose requirement holds a list after its paragraph: a document that
// holds the requirement's widened shape, as a creator build writes it.
const listSeed = "Earlier.\n\n:::requirement{#requirement}\nRequired.\n\n- Listed.\n:::\n\n:::check{#check}\nChecked.\n:::\n"

// attributeSeed is a document whose newest element is a check's branches, an attribute read from
// version 18 and no content shape: a page at 17 reads it only read-only.
const attributeSeed = "Earlier.\n\n:::check{#check branches=\"main\"}\nChecked.\n:::\n"

// belowAttribute is the version of a page below attributeSeed's branches.
const belowAttribute = 17

// listInto is an update that puts, after the last child of the first block of type parent, a bullet
// list of one item whose paragraph reads text: that block's widened shape.
func listInto(parent, text string) func(*testing.T, *crdt.Doc) []byte {
	return func(t *testing.T, doc *crdt.Doc) []byte {
		element := elementOfType(t, doc.GetXmlFragment(fragmentName), parent)
		return docspeer.Transact(doc, func(tx *crdt.Transaction) { insertList(tx, element, element.Len(), text) })
	}
}

// insertList inserts at index of parent a bullet list of one item whose paragraph reads text.
func insertList(tx *crdt.Transaction, parent *crdt.YXmlElement, index int, text string) {
	list, item, paragraph, run := crdt.NewYXmlElement("bullet_list"), crdt.NewYXmlElement("list_item"), crdt.NewYXmlElement("paragraph"), crdt.NewYXmlText()
	parent.InsertElement(tx, index, list)
	list.InsertElement(tx, 0, item)
	item.InsertElement(tx, 0, paragraph)
	paragraph.InsertText(tx, 0, run)
	run.Insert(tx, 0, text, nil)
}

// gateRoom is a document holding seed, stored as a creator build stores it (readable kinds this
// build does not create among them) with no read floor, served over HTTP by a service of its own on
// a database of its own whose settlement waits an hour. No page has dialed it and its room is not
// loaded. configure, where not nil, sets the service's test seams before it serves; logs holds its
// lines at level and above.
func gateRoom(t *testing.T, seed string, level slog.Level, configure func(*Service)) (s *Service, room, serverURL string, logs *storetest.LockedLog) {
	t.Helper()
	logs, logger := testLogger(level)
	database := storetest.Open(t)
	room = createDocument(t, database, seed)
	tree, err := pmdoc.Parse(seed)
	if err != nil {
		t.Fatal(err)
	}
	update, err := encodeDocumentTreeHolding(tree, tree, nil)
	if err != nil {
		t.Fatal(err)
	}
	appendUpdates(t, NewPgVersioned(database), room, update)
	s = newTestServiceOnTo(t, database, logger)
	s.settle = time.Hour
	if configure != nil {
		configure(s)
	}
	return s, room, newTestServer(t, s).URL, logs
}

// dialPageAt opens a page's socket to room presenting schema version version and a creatable
// version it reads, answers its token as the provider does where token is set (a socket joins
// read-only, and the token's answer is what makes it writable), and makes the provider's opening
// (handshake).
func dialPageAt(t *testing.T, serverURL, room string, version int, token bool) *statusFramePage {
	t.Helper()
	p := dialStatusFramePage(t, serverURL, room, page(version, min(version, pmdoc.SchemaCreatable())))
	if token {
		p.send(hocuspocusTokenMessage(room, strconv.Itoa(version)))
		p.readUntil("the room's answer to the page's token", func() bool { return p.tokenAnswers == 1 })
	}
	p.handshake()
	return p
}

// requireAdmitted fails t unless the room answers a barrier of p's, open, as a writable socket
// (1) or a read-only one (0).
func requireAdmitted(t *testing.T, p *statusFramePage, writable bool) {
	t.Helper()
	want := uint64(0)
	if writable {
		want = 1
	}
	if !p.barrier("the room's answer to the page's barrier") || p.statuses[len(p.statuses)-1] != want {
		t.Fatalf("the page is not admitted with writable %t: statuses %v, end %v", writable, p.statuses, p.ended)
	}
}

// barrier sends an update of a map no document reads and reads the room's messages until the room
// answers it or the socket ends, and reports whether the room answered it: a wait that ends either
// way, so a row that expects the socket's end reads the state after it whatever the room did. The
// room answers a socket's frames in order, so the barrier's answer is the SyncStatus that makes
// one for every frame the page sent that the room answers; one of an earlier frame is not it. A
// write that fails because the socket has ended counts as that end.
func (s *statusFramePage) barrier(what string) (answered bool) {
	s.t.Helper()
	probe := newDocumentCopy()
	defer probe.Destroy()
	marks := probe.GetMap("page-barrier")
	update := docspeer.Transact(probe, func(tx *crdt.Transaction) { marks.Set(tx, "barrier", true) })
	message := hocuspocusSyncMessage(s.artifactID, ygsync.EncodeUpdate(update))
	sent := false
	if err := s.connection.WriteMessage(gws.BinaryMessage, message); err == nil {
		s.lines = append(s.lines, "sent "+hex.EncodeToString(message))
		s.answered++
		sent = true
	}
	for (!sent || len(s.statuses) < s.answered) && s.ended == nil {
		s.readOne(what)
	}
	return sent && len(s.statuses) >= s.answered
}

// closedWith reports whether the room closed p's socket with code and reason.
func closedWith(p *statusFramePage, code int, reason string) bool {
	var closed *gws.CloseError
	return errors.As(p.ended, &closed) && closed.Code == code && closed.Text == reason
}

// roomRenderingOf is the rendering state of room's resident document on s, failing t where the room
// is not resident.
func roomRenderingOf(t *testing.T, s *Service, room string) *roomRendering {
	t.Helper()
	live := s.srv.GetDoc(room)
	if live == nil {
		t.Fatal("the room is not resident")
	}
	rendering := s.renderingOf(live)
	if rendering == nil {
		t.Fatal("the resident room keeps no rendering state")
	}
	return rendering
}

// roomFactsOf is what room's resident document holds of its facts, read under the document's lock:
// its required version, its content since, and whether it holds a requirement's widened shape.
func roomFactsOf(t *testing.T, s *Service, room string) (required, contentSince int, holdsList bool) {
	t.Helper()
	rendering := roomRenderingOf(t, s, room)
	s.srv.GetDoc(room).View(func(*crdt.ApplyView) {
		required, contentSince, holdsList = rendering.requiredVersion(), rendering.contentSince(), rendering.holdsShape(widenedShape("requirement"))
	})
	return required, contentSince, holdsList
}

// stageCreation makes this process create what its manifest stages (pmdoc.CreateStagedForTest)
// until t ends. The setting is the whole process's, so no test that calls it runs in parallel.
func stageCreation(t *testing.T) {
	t.Helper()
	testcleanup.Add(t, pmdoc.CreateStagedForTest())
}

// insertListOp is the edits route's insert of a list into the block whose id is block: a published
// live write that puts that block's widened shape in it.
func insertListOp(t *testing.T, s *Service, room, block, text string) {
	t.Helper()
	ops := []model.EditOp{{Op: "insert", Into: "block:" + block, Markdown: "- " + text}}
	if _, err := joinedApplyOps(s, room, ops, classifiedAgent, nil); err != nil {
		t.Fatalf("insert a list into %s through the edits route: %v", block, err)
	}
}

// commitListInRoom puts a list reading text into the first block of type parent of room's resident
// document, in one commit of the server's own (Server.Apply), which no apply check judges and which
// stores no read floor: a commit that raises the room's required version wherever it runs.
func commitListInRoom(s *Service, room, parent, text string) error {
	var missing error
	err := s.srv.Apply(context.Background(), room, func(doc *crdt.Doc, transact func(func(*crdt.Transaction))) {
		// The fragment is taken before the transaction, which holds the document's lock.
		fragment := doc.GetXmlFragment(fragmentName)
		transact(func(tx *crdt.Transaction) {
			element := findElement(fragment, parent)
			if element == nil {
				missing = fmt.Errorf("the room holds no %s", parent)
				return
			}
			insertList(tx, element, element.Len(), text)
		})
	})
	if missing != nil {
		return missing
	}
	return err
}

// factsFoldError says how r's facts differ from those the room's whole tree gives, read here as the
// rebuild path reads it (rebuildFacts) and apart from anything the note wrote, "" where they agree:
// each block's since and content shapes, each count (the number of blocks of that since or holding
// that shape, none at zero), and the required version, the highest since with a count, floored at
// the empty document's since. A block's facts are those of its node in the whole tree
// (pmdoc.ReadUnshared) where that read holds one top-level element for each block; otherwise those
// of the block read alone (pmdoc.ReadBlockUnsharedForTest) and validated, and for a block that
// does not read, no shape and this build's version. While the facts are unknown it says only
// whether the required version is below this build's. The caller holds the document's lock, and
// may have no view of it, as a commit note's hook has none.
func factsFoldError(r *roomRendering) string {
	if r.factsUnknown {
		if required := r.requiredVersion(); required < pmdoc.SchemaVersion() {
			return fmt.Sprintf("the facts are unknown and the required version %d is below this build's %d", required, pmdoc.SchemaVersion())
		}
		return ""
	}
	var nodes []crdt.SharedType
	byChild := true
	r.fragment.EachChild(func(_ int, child crdt.XMLNode) bool {
		node, _ := child.(crdt.SharedType)
		_, element := node.(*crdt.YXmlElement)
		byChild = byChild && element
		nodes = append(nodes, node)
		return true
	})
	if len(nodes) != len(r.blocks) {
		return fmt.Sprintf("the room records %d blocks and its fragment holds %d", len(r.blocks), len(nodes))
	}
	whole, err := pmdoc.ReadUnshared(r.fragment)
	byChild = byChild && err == nil && len(whole.Node().Children) == len(nodes)
	since, shapes := make(map[int]int32), make(map[pmdoc.Element]int32)
	required := pmdoc.DocumentSince(emptyDocument)
	for index, node := range nodes {
		wantSince, wantShapes := pmdoc.SchemaVersion(), []pmdoc.Element(nil)
		if byChild {
			wantSince, wantShapes = pmdoc.BlockFacts(whole.Node().Children[index])
		} else if element, ok := node.(*crdt.YXmlElement); ok {
			if tree, err := pmdoc.ReadBlockUnsharedForTest(element); err == nil {
				if _, err := pmdoc.ValidateReadDocument(&pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{tree}}); err == nil {
					wantSince, wantShapes = pmdoc.BlockFacts(tree)
				}
			}
		}
		block := r.blocks[index]
		if block.node != node || block.since != wantSince || !slices.Equal(block.shapes, wantShapes) {
			return fmt.Sprintf("block %d (%q) holds since %d and shapes %v; its tree gives since %d and shapes %v",
				index, block.id, block.since, block.shapes, wantSince, wantShapes)
		}
		since[wantSince]++
		required = max(required, wantSince)
		for _, e := range wantShapes {
			shapes[e]++
		}
	}
	for _, n := range r.sinceCounts {
		if n == 0 {
			return fmt.Sprintf("the since counts %v keep a count at zero", r.sinceCounts)
		}
	}
	for _, n := range r.shapeCounts {
		if n == 0 {
			return fmt.Sprintf("the shape counts %v keep a count at zero", r.shapeCounts)
		}
	}
	if !maps.Equal(since, r.sinceCounts) || !maps.Equal(shapes, r.shapeCounts) || int(r.required.Load()) != required {
		return fmt.Sprintf("the room counts sinces %v, shapes %v and requires %d; its tree gives %v, %v and %d",
			r.sinceCounts, r.shapeCounts, r.required.Load(), since, shapes, required)
	}
	return ""
}
