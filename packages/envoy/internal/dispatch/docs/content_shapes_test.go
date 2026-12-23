package docs

import (
	"context"
	"encoding/hex"
	"encoding/json"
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
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// listVersion is the read version of a list in a requirement, check, plan task or reading, and
// the schema version a page of this release presents: this build's own.
func listVersion() int { return pmdoc.BuiltSchemaVersion() }

// widenedShape is the content element of a block of typ whose children break its own rule and keep
// block+, the wider rule the shipped manifest declares for a requirement, check, plan task and
// reading, read from listVersion.
func widenedShape(typ string) pmdoc.Element {
	return pmdoc.Element{Kind: pmdoc.ContentElement, Block: typ, Name: string(pmdoc.BlockContentBlocks)}
}

// stubRoom is the room a bare document's page apply check reads (holdsShape): the content shapes it
// holds.
type stubRoom struct {
	held map[pmdoc.Element]bool
}

func (r stubRoom) holdsShape(e pmdoc.Element) bool { return r.held[e] }

// listSeed is pageCheckSeed whose requirement holds a list after its paragraph: a document that
// holds the requirement's widened shape, as a creator build writes it.
const listSeed = "Earlier.\n\n:::requirement{#requirement}\nRequired.\n\n- Listed.\n:::\n\n:::check{#check}\nChecked.\n:::\n"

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
// build does not create among them), served over HTTP by a service of its own on a database of its
// own whose settlement waits an hour. No page has dialed it and its room is not loaded. configure,
// where not nil, sets the service's test seams before it serves; logs holds its lines at level and
// above.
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

// dialPageAt opens a page's socket to room as dialPagePresenting does, presenting schema version
// version and the creatable version a page of this release presents, the process's own
// (pmdoc.SchemaCreatable): a row under useUncreatableShapes is a build that creates less than it
// reads, whose pages present that.
func dialPageAt(t *testing.T, serverURL, room string, version int, token bool) *statusFramePage {
	t.Helper()
	return dialPagePresenting(t, serverURL, room, version, pmdoc.SchemaCreatable(), token)
}

// dialPagePresenting opens a page's socket to room presenting schema version version and creatable
// version creatable, answers its token as the provider does where token is set (a socket joins
// read-only, and the token's answer is what makes it writable), and makes the provider's opening
// (handshake).
func dialPagePresenting(t *testing.T, serverURL, room string, version, creatable int, token bool) *statusFramePage {
	t.Helper()
	p := dialStatusFramePage(t, serverURL, room, page(version, creatable))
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

// stageCreation makes this process create what its manifest stages (pmdoc.CreateStagedForTest)
// until t ends. The setting is the whole process's, so no test that calls it runs in parallel.
func stageCreation(t *testing.T) {
	t.Helper()
	testcleanup.Add(t, pmdoc.CreateStagedForTest())
}

// useUncreatableShapes makes the process, until t ends, a build of the shipped manifest whose
// content_versions entries no version creates (creatable_since null): a build that reads the
// widened shapes and refuses to create one in a document that holds none, which is what a row
// about that refusal needs. The manifest is the whole process's, so no test that calls it runs in
// parallel.
func useUncreatableShapes(t *testing.T) {
	t.Helper()
	var manifest pmdoc.BlockSchema
	if err := json.Unmarshal(pmdoc.SchemaJSON(), &manifest); err != nil {
		t.Fatalf("decode the shipped manifest: %v", err)
	}
	uncreatable := func(entries map[string]pmdoc.BlockContentVersions) {
		for rule, entry := range entries {
			entry.CreatableSince = nil
			entries[rule] = entry
		}
	}
	for index := range manifest.Nodes {
		uncreatable(manifest.Nodes[index].ContentVersions)
	}
	for index := range manifest.Types {
		uncreatable(manifest.Types[index].ContentVersions)
	}
	encoded, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	restore, err := pmdoc.UseManifestForTest(encoded)
	if err != nil {
		t.Fatalf("install the manifest whose content shapes no version creates: %v", err)
	}
	testcleanup.Add(t, restore)
}

// commitListInRoom puts a list reading text into the first block of type parent of room's resident
// document, in one commit of the server's own (Server.Apply), which no apply check judges.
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
// each block's content shapes and each count (the number of blocks holding that shape, none at
// zero). A block's shapes are those of its node in the whole tree (pmdoc.ReadUnshared) where that
// read holds one top-level element for each block; otherwise those of the block read alone
// (pmdoc.ReadBlockUnsharedForTest) and validated, and none for a block that does not read. While
// the facts are unknown it says nothing. The caller holds the document's lock, and may have no view
// of it, as a commit note's hook has none.
func factsFoldError(r *roomRendering) string {
	if r.factsUnknown {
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
	shapes := make(map[pmdoc.Element]int32)
	for index, node := range nodes {
		var wantShapes []pmdoc.Element
		if byChild {
			wantShapes = pmdoc.BlockFacts(whole.Node().Children[index])
		} else if element, ok := node.(*crdt.YXmlElement); ok {
			if tree, err := pmdoc.ReadBlockUnsharedForTest(element); err == nil {
				if _, err := pmdoc.ValidateReadDocument(&pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{tree}}); err == nil {
					wantShapes = pmdoc.BlockFacts(tree)
				}
			}
		}
		block := r.blocks[index]
		if block.node != node || !slices.Equal(block.shapes, wantShapes) {
			return fmt.Sprintf("block %d (%q) holds shapes %v; its tree gives shapes %v", index, block.id, block.shapes, wantShapes)
		}
		for _, e := range wantShapes {
			shapes[e]++
		}
	}
	for _, n := range r.shapeCounts {
		if n == 0 {
			return fmt.Sprintf("the shape counts %v keep a count at zero", r.shapeCounts)
		}
	}
	if !maps.Equal(shapes, r.shapeCounts) {
		return fmt.Sprintf("the room counts shapes %v; its tree gives %v", r.shapeCounts, shapes)
	}
	return ""
}
