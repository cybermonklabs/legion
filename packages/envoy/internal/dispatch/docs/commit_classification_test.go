package docs

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"
	ygws "github.com/reearth/ygo/provider/websocket"
	ygsync "github.com/reearth/ygo/sync"

	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest/crafted"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

type queuedClassFlags struct{ contentChanged, stored bool }

type deliveredClass struct {
	instance       any
	seq            uint64
	logged         crdt.LoggedUpdate
	contentChanged bool
	asks           []string
	verdict        string
	queued         *queuedClassFlags
	note           []byte
}

type recordedLoad struct {
	instance   any
	state      []byte
	bootstrap  []crdt.LoggedUpdate
	stream     *crdt.UpdateLog
	classified func() bool
}

type deliveryRecord struct {
	mu        sync.Mutex
	delivered []deliveredClass
	loaded    []recordedLoad
}

func (r *deliveryRecord) deliver(delivered deliveredClass) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.delivered = append(r.delivered, delivered)
}

func (r *deliveryRecord) deliveries() []deliveredClass {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.delivered)
}

func (r *deliveryRecord) loads() []recordedLoad {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.loaded)
}

func cloneLoggedUpdate(logged crdt.LoggedUpdate) crdt.LoggedUpdate {
	logged.Update = bytes.Clone(logged.Update)
	logged.Parked = bytes.Clone(logged.Parked)
	logged.Guarded = bytes.Clone(logged.Guarded)
	return logged
}

func cloneLoggedUpdates(logged []crdt.LoggedUpdate) []crdt.LoggedUpdate {
	cloned := make([]crdt.LoggedUpdate, len(logged))
	for index, entry := range logged {
		cloned[index] = cloneLoggedUpdate(entry)
	}
	return cloned
}

func verdictName(verdict schemaVerdict) string {
	switch verdict {
	case verdictInsideSchema:
		return "inside"
	case verdictOutsideSchema:
		return "outside"
	}
	return "unknown"
}

type replayRendering struct {
	markdown *string
	verdict  string
	asks     []string
}

func renderReplay(doc *crdt.Doc) replayRendering {
	tree, err := treeOf(doc)
	if err == nil {
		var markdown string
		markdown, _, err = pmdoc.RenderWithBlockOffsets(tree)
		if err = documentSchemaError(err); err == nil {
			return replayRendering{markdown: &markdown, verdict: verdictName(verdictInsideSchema), asks: sortedIDs(askBlockIDs(tree))}
		}
	}
	return replayRendering{verdict: verdictName(verdictOf(err)), asks: []string{}}
}

func samePending(a, b crdt.PendingStats) bool {
	return a.Items == b.Items && a.DeleteRanges == b.DeleteRanges && a.ContentBytes == b.ContentBytes &&
		slices.Equal(a.MissingFor, b.MissingFor)
}

type streamEntry struct {
	logged    crdt.LoggedUpdate
	replay    bool
	seq       uint64
	rendering replayRendering
	changed   bool
}

type commitStream struct {
	load  recordedLoad
	mu    sync.Mutex
	taken int

	base    []byte
	seeded  replayRendering
	replay  *crdt.Doc
	current replayRendering

	entries  []streamEntry
	position uint64
}

func newCommitStream(load recordedLoad) *commitStream {
	return &commitStream{load: load}
}

func (s *commitStream) logged() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.taken + s.load.stream.Pending()
}

func (s *commitStream) deliveriesIn(record *deliveryRecord) []deliveredClass {
	var mine []deliveredClass
	for _, delivered := range record.deliveries() {
		if delivered.instance == s.load.instance {
			mine = append(mine, delivered)
		}
	}
	return mine
}

func describeEntry(index int, entry streamEntry) string {
	return fmt.Sprintf("stream entry %d (origin %T, %d update bytes, %d parked bytes, %d guarded bytes, replay %t, position %d, changed %t, verdict %s, asks %q)",
		index+1, entry.logged.Origin, len(entry.logged.Update), len(entry.logged.Parked), len(entry.logged.Guarded), entry.replay, entry.seq,
		entry.changed, entry.rendering.verdict, entry.rendering.asks)
}

func describeDelivery(delivered deliveredClass) string {
	return fmt.Sprintf("delivery at position %d (origin %T, %d update bytes, changed %t, verdict %s, asks %q)",
		delivered.seq, delivered.logged.Origin, len(delivered.logged.Update), delivered.contentChanged, delivered.verdict, delivered.asks)
}

func sameOrigin(a, b any) bool {
	if reflect.TypeOf(a) != reflect.TypeOf(b) {
		return false
	}
	if a == nil || !reflect.TypeOf(a).Comparable() {
		return true
	}
	return a == b
}

func (s *commitStream) requireOrigins(t *testing.T, from int, origins ...string) {
	t.Helper()
	var got []string
	for _, entry := range s.entries[from:] {
		got = append(got, fmt.Sprintf("%T", entry.logged.Origin))
	}
	if !slices.Equal(got, origins) {
		t.Errorf("the row's commits have the origins %q, want %q", got, origins)
	}
}

func (s *commitStream) entriesFrom(from int, origin string) []streamEntry {
	var matched []streamEntry
	for _, entry := range s.entries[from:] {
		if fmt.Sprintf("%T", entry.logged.Origin) == origin {
			matched = append(matched, entry)
		}
	}
	return matched
}

type commitNoteJSON struct {
	Seq            uint64        `json:"seq"`
	ContentChanged bool          `json:"contentChanged"`
	Asks           []string      `json:"asks"`
	Verdict        string        `json:"verdict"`
	Touched        []touchedJSON `json:"touched"`
}

type touchedJSON struct {
	ID   string `json:"id"`
	Kind string `json:"kind"`
}

func sortTouched(touched []touchedJSON) []touchedJSON {
	sorted := slices.Clone(touched)
	slices.SortFunc(sorted, func(a, b touchedJSON) int {
		return cmp.Or(strings.Compare(a.Kind, b.Kind), strings.Compare(a.ID, b.ID))
	})
	return sorted
}

var commitNoteFields = []string{"seq", "contentChanged", "asks", "verdict", "touched"}

func decodeCommitNote(raw []byte) (commitNoteJSON, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil || fields == nil {
		return commitNoteJSON{}, fmt.Errorf("no commit note object: got %s", raw)
	}
	for _, field := range commitNoteFields {
		value, ok := fields[field]
		if !ok {
			return commitNoteJSON{}, fmt.Errorf("a commit note without %q: got %s", field, raw)
		}
		if (field == "asks" || field == "touched") && !bytes.HasPrefix(bytes.TrimSpace(value), []byte("[")) {
			return commitNoteJSON{}, fmt.Errorf("a commit note whose %q is no array: got %s", field, raw)
		}
	}
	if len(fields) != len(commitNoteFields) {
		return commitNoteJSON{}, fmt.Errorf("a commit note with fields beyond %q: got %s", commitNoteFields, raw)
	}
	var note commitNoteJSON
	if err := json.Unmarshal(raw, &note); err != nil {
		return commitNoteJSON{}, fmt.Errorf("a commit note that does not decode (%v): got %s", err, raw)
	}
	return note, nil
}

func noteOf(entry streamEntry) (commitNoteJSON, error) {
	raw, err := json.Marshal(entry.logged.Note)
	if err != nil {
		return commitNoteJSON{}, fmt.Errorf("a note that does not marshal: %v", err)
	}
	return decodeCommitNote(raw)
}

func headMethod(service *Service, name string) (reflect.Value, error) {
	method := reflect.ValueOf(service).MethodByName(name)
	if !method.IsValid() {
		return method, fmt.Errorf("%s: no such method on *Service (a head-only seam)", name)
	}
	return method, nil
}

type noteHook struct {
	err    error
	stream atomic.Pointer[commitStream]

	mu   sync.Mutex
	seen []seenNote
}

type seenNote struct {
	note   []byte
	logged int
}

func (h *noteHook) seenNotes() []seenNote {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.seen)
}

type touchWatch struct {
	live *crdt.Doc

	mu      sync.Mutex
	into    touchedBlocks
	records []touchRecord
}

type touchRecord struct {
	blocks []crdt.SharedType
	whole  bool
}

type touchExpect struct {
	blocks []string
	whole  bool
}

func watchTouches(live *crdt.Doc) *touchWatch {
	watch := &touchWatch{live: live}
	fragment := live.GetXmlFragment(fragmentName)
	live.OnAfterTransaction(func(txn *crdt.Transaction) {
		watch.mu.Lock()
		defer watch.mu.Unlock()
		watch.into.reset()
		noteChangedTypes(txn, fragment, &watch.into)
		if !watch.into.whole && len(watch.into.blocks) == 0 {
			return
		}
		watch.records = append(watch.records, touchRecord{blocks: slices.Clone(watch.into.blocks), whole: watch.into.whole})
		watch.into.reset()
	})
	return watch
}

func (w *touchWatch) count() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return len(w.records)
}

func (w *touchWatch) check(t *testing.T, from int, want []touchExpect) {
	t.Helper()
	records := testwait.Until(t, fmt.Sprintf("noteChangedTypes to record %d transactions", from+len(want)), func() ([]touchRecord, bool) {
		w.mu.Lock()
		defer w.mu.Unlock()
		return slices.Clone(w.records), len(w.records) >= from+len(want)
	})[from:]
	var got []touchExpect
	w.live.View(func(view *crdt.ApplyView) {
		for _, record := range records {
			read := touchExpect{whole: record.whole}
			if !record.whole {
				for _, block := range record.blocks {
					id := ""
					if element, ok := block.(*crdt.YXmlElement); ok {
						value, _ := view.XMLAttribute(element, pmdoc.BlockIDAttr)
						id, _ = value.(string)
					}
					read.blocks = append(read.blocks, id)
				}
				slices.Sort(read.blocks)
			}
			got = append(got, read)
		}
	})
	if !reflect.DeepEqual(got, want) {
		t.Errorf("noteChangedTypes recorded %+v over the row's transactions, want %+v", got, want)
	}
}

type classifiedRoom struct {
	service    *Service
	database   *store.Store
	artifactID string
	record     *deliveryRecord
	notes      *noteHook
	stream     *commitStream
	touches    *touchWatch
	server     *httptest.Server
	peers      []*docstest.Peer
}

func identifiedFixture(t testing.TB, markdown string) *pmdoc.Node {
	t.Helper()
	minted := 0
	tree, err := pmdoc.ParseWithBlockIDs(markdown, func() string {
		minted++
		return fmt.Sprintf("blk-%d", minted)
	})
	if err != nil {
		t.Fatalf("parse the fixture: %v", err)
	}
	return tree
}

func topBlockIDs(tree *pmdoc.Node) []string {
	ids := make([]string, len(tree.Children))
	for index, child := range tree.Children {
		ids[index] = child.ID()
	}
	return ids
}

func storeFixture(t testing.TB, database *store.Store, artifactID string, fixture *pmdoc.Node) {
	t.Helper()
	update, err := encodeDocumentTree(fixture)
	if err != nil {
		t.Fatalf("encode the fixture: %v", err)
	}
	if _, err := NewPgVersioned(database).AppendUpdate(context.Background(), artifactID, update); err != nil {
		t.Fatalf("store the fixture: %v", err)
	}
}

func (r *classifiedRoom) load(t *testing.T) {
	t.Helper()
	if err := r.service.warmLiveDocument(context.Background(), r.artifactID); err != nil {
		t.Fatalf("load the room: %v", err)
	}
	r.attach(t)
}

func (r *classifiedRoom) attach(t *testing.T) {
	t.Helper()
	loads := r.record.loads()
	if len(loads) == 0 {
		t.Fatal("the room loaded and the class recorder saw no load")
	}
	r.stream = newCommitStream(loads[len(loads)-1])
	r.notes.stream.Store(r.stream)
	r.touches = watchTouches(r.live(t))
}

func (r *classifiedRoom) live(t *testing.T) *crdt.Doc {
	t.Helper()
	live := r.service.srv.GetDoc(r.artifactID)
	if live == nil {
		t.Fatal("the room is not resident although its service holds its rooms")
	}
	return live
}

type blockEdit func(txn *crdt.Transaction, fragment *crdt.YXmlFragment) error

func (r *classifiedRoom) apply(edit blockEdit) error {
	var editErr error
	err := r.service.srv.Apply(context.Background(), r.artifactID, func(doc *crdt.Doc, transact func(func(*crdt.Transaction))) {
		fragment := doc.GetXmlFragment(fragmentName)
		transact(func(txn *crdt.Transaction) { editErr = edit(txn, fragment) })
	})
	if editErr != nil {
		return editErr
	}
	if err != nil && !errors.Is(err, ygws.ErrNoChanges) {
		return err
	}
	return nil
}

func (r *classifiedRoom) edit(t *testing.T, edit blockEdit) {
	t.Helper()
	if err := r.apply(edit); err != nil {
		t.Fatalf("edit the room: %v", err)
	}
}

func (r *classifiedRoom) connect(t *testing.T, login string) *docstest.Peer {
	t.Helper()
	if r.server == nil {
		r.server = newTestServer(t, r.service)
	}
	peer := connectWriter(t, r.server.URL, r.artifactID, login)
	if err := peer.AwaitText(t, peerMarkdown, roomMarkdown(t, r.service, r.artifactID)); err != nil {
		t.Fatalf("the browser never held the room's document: %v", err)
	}
	r.peers = append(r.peers, peer)
	return peer
}

func (r *classifiedRoom) landAppends(t *testing.T) {
	t.Helper()
	for _, peer := range r.peers {
		requireRoomAnswers(t, peer, "the room's answer to the browser once its updates are taken")
	}
	waitForLandedAppends(t, r.service, r.artifactID)
}

func typeAsPeer(t *testing.T, peer *docstest.Peer, edit blockEdit) {
	t.Helper()
	fragment := peer.Doc.GetXmlFragment(fragmentName)
	var editErr error
	_, err := peer.Send(func(txn *crdt.Transaction) { editErr = edit(txn, fragment) })
	if editErr != nil {
		t.Fatalf("make the browser's edit: %v", editErr)
	}
	if err != nil {
		t.Fatalf("send the browser's edit: %v", err)
	}
}

func sendRaw(t *testing.T, peer *docstest.Peer, update []byte) {
	t.Helper()
	if err := peer.Write(ygsync.EncodeUpdate(update)); err != nil {
		t.Fatalf("send the browser's update: %v", err)
	}
}

func elementOfBlock(fragment *crdt.YXmlFragment, id string) (*crdt.YXmlElement, int, error) {
	var found *crdt.YXmlElement
	at := -1
	fragment.EachChild(func(index int, child crdt.XMLNode) bool {
		element, ok := child.(*crdt.YXmlElement)
		if !ok {
			return true
		}
		if value, _ := element.GetAttributeValue(pmdoc.BlockIDAttr); value == id {
			found, at = element, index
			return false
		}
		return true
	})
	if found == nil {
		return nil, -1, fmt.Errorf("the document holds no top-level block %q", id)
	}
	return found, at, nil
}

func textOfBlock(fragment *crdt.YXmlFragment, id string) (*crdt.YXmlText, error) {
	element, _, err := elementOfBlock(fragment, id)
	if err != nil {
		return nil, err
	}
	if text := crafted.FirstText(&element.YXmlFragment); text != nil {
		return text, nil
	}
	return nil, fmt.Errorf("block %q holds no text", id)
}

func childCount(fragment *crdt.YXmlFragment) int {
	count := 0
	fragment.EachChild(func(int, crdt.XMLNode) bool {
		count++
		return true
	})
	return count
}

func typeInto(text string, ids ...string) blockEdit {
	return func(txn *crdt.Transaction, fragment *crdt.YXmlFragment) error {
		runs := make([]*crdt.YXmlText, len(ids))
		for index, id := range ids {
			run, err := textOfBlock(fragment, id)
			if err != nil {
				return err
			}
			runs[index] = run
		}
		for _, run := range runs {
			run.Insert(txn, 0, text, nil)
		}
		return nil
	}
}

func deleteBlock(id string) blockEdit {
	return func(txn *crdt.Transaction, fragment *crdt.YXmlFragment) error {
		_, at, err := elementOfBlock(fragment, id)
		if err != nil {
			return err
		}
		fragment.Delete(txn, at, 1)
		return nil
	}
}

func insertParagraphIn(txn *crdt.Transaction, fragment *crdt.YXmlFragment, index int, id, text string) {
	paragraph := crdt.NewYXmlElement("paragraph")
	fragment.InsertElement(txn, index, paragraph)
	paragraph.SetAttribute(txn, pmdoc.BlockIDAttr, id)
	run := crdt.NewYXmlText()
	paragraph.InsertText(txn, 0, run)
	run.Insert(txn, 0, text, nil)
}

func insertParagraph(index int, id, text string) blockEdit {
	return func(txn *crdt.Transaction, fragment *crdt.YXmlFragment) error {
		insertParagraphIn(txn, fragment, index, id, text)
		return nil
	}
}

func moveParagraphToEnd(id, text string) blockEdit {
	return func(txn *crdt.Transaction, fragment *crdt.YXmlFragment) error {
		_, at, err := elementOfBlock(fragment, id)
		if err != nil {
			return err
		}
		fragment.Delete(txn, at, 1)
		insertParagraphIn(txn, fragment, childCount(fragment), id, text)
		return nil
	}
}

func renameBlock(old, renamed string) blockEdit {
	return func(txn *crdt.Transaction, fragment *crdt.YXmlFragment) error {
		element, _, err := elementOfBlock(fragment, old)
		if err != nil {
			return err
		}
		element.SetAttribute(txn, pmdoc.BlockIDAttr, renamed)
		return nil
	}
}

func markQuote(quote string, mark pmdoc.Mark) blockEdit {
	return func(txn *crdt.Transaction, fragment *crdt.YXmlFragment) error {
		tree, err := treeOfTransaction(txn, fragment)
		if err != nil {
			return err
		}
		quoted, err := pmdoc.FindQuote(tree, quote, nil, nil)
		if err != nil {
			return err
		}
		return pmdoc.MarkRange(txn, fragment, quoted, mark)
	}
}

func insertStrayText(index int) blockEdit {
	return func(txn *crdt.Transaction, fragment *crdt.YXmlFragment) error {
		text := crdt.NewYXmlText()
		fragment.InsertText(txn, index, text)
		text.Insert(txn, 0, "A stray text.", nil)
		return nil
	}
}

func formatText(id string, index, length int, attrs crdt.Attributes) blockEdit {
	return func(txn *crdt.Transaction, fragment *crdt.YXmlFragment) error {
		run, err := textOfBlock(fragment, id)
		if err != nil {
			return err
		}
		run.Format(txn, index, length, attrs)
		return nil
	}
}

func parkedParagraph(t *testing.T, live *crdt.Doc, id, text string) (waits, predecessor []byte) {
	t.Helper()
	writer := crdt.New()
	if err := crdt.ApplyUpdateV1(writer, crdt.EncodeStateAsUpdateV1(live, nil), nil); err != nil {
		t.Fatalf("sync the browser from the room: %v", err)
	}
	fragment := writer.GetXmlFragment(fragmentName)
	synced := writer.StateVector()
	var paragraph *crdt.YXmlElement
	writer.Transact(func(txn *crdt.Transaction) {
		paragraph = crdt.NewYXmlElement("paragraph")
		fragment.InsertElement(txn, childCount(fragment), paragraph)
		paragraph.SetAttribute(txn, pmdoc.BlockIDAttr, id)
	})
	predecessor = crdt.EncodeStateAsUpdateV1(writer, synced)
	appended := writer.StateVector()
	writer.Transact(func(txn *crdt.Transaction) {
		run := crdt.NewYXmlText()
		paragraph.InsertText(txn, 0, run)
		run.Insert(txn, 0, text, nil)
	})
	return crdt.EncodeStateAsUpdateV1(writer, appended), predecessor
}

func queuedClassAt(service *Service, artifactID string, instance any, seq uint64) bool {
	state := service.lockExistingState(artifactID)
	if state == nil {
		return false
	}
	defer service.unlockState(artifactID, state)
	return slices.ContainsFunc(state.updateClasses, func(class *queuedClass) bool {
		return any(class.cursor) == instance && class.seq == seq
	})
}

type classifiedRow struct {
	room              *classifiedRoom
	from, touchesFrom int
	touches           []touchExpect
	touched           [][]touchedJSON
	both, head        func(t *testing.T)
}

type liveCommitRow struct {
	name      string
	exercises []string
	run       func(t *testing.T) classifiedRow
}

var (
	classifiedAlice = model.Actor{Kind: "user", ID: "alice"}
	classifiedAgent = model.Actor{Kind: "session", ID: "session-0123456789abcdef"}
)

const (
	classifiedProse  = "# Classification\n\nAlpha paragraph holds words.\n\nBravo paragraph holds words.\n\nCharlie paragraph holds words.\n\nDelta paragraph holds words.\n"
	classifiedAsk    = ":::ask{#scope urgency=\"med\" multiple=\"false\"}\nWhich scope?\n:::\n"
	classifiedBravo  = "Bravo paragraph holds words."
	originPeer       = "*websocket.peer"
	originLiveWrite  = "*docs.liveWriteOrigin"
	originRemote     = "*docs.remoteUpdateOrigin"
	originRepair     = "*docs.identityClosureOrigin"
	originApply      = "*websocket.applyOriginSentinel"
	originLanding    = "*crdt.GuardedLanding"
	directPeerOrigin = "peer"
)

var publishedWriteRows = []string{"Service.publishLiveWrite", "Service.publishLiveUpdate", "Service.applyCaptured"}

var repairRows = []string{"Service.applySuppressed", "Service.applyCaptured", "rewriteLiveWith"}

<<<<<<< ours
||||||| base
func liveCommitRows() []liveCommitRow {
	return []liveCommitRow{
		{name: "a browser update", run: func(t *testing.T) classifiedRow {
			ids := topBlockIDs(identifiedFixture(t, classifiedProse))
			room := newClassifiedRoom(t, identifiedFixture(t, classifiedProse))
			room.load(t)
			peer := room.connect(t, "alice")
			from, touchesFrom := room.marks(t)
			typeAsPeer(t, peer, typeInto("Typed ", ids[2]))
			room.stream.awaitEntries(t, from+1)
			return classifiedRow{room: room, from: from, touchesFrom: touchesFrom,
				touches: []touchExpect{{blocks: []string{ids[2]}}},
				touched: [][]touchedJSON{{{ID: ids[2], Kind: "changed"}}},
				both:    func(t *testing.T) { room.stream.requireOrigins(t, from, originPeer) }}
		}},
		{name: "a browser edit followed by a decision id change with a nested reading", run: func(t *testing.T) classifiedRow {
			fixture := identifiedFixture(t, classifiedProse+"\n"+classifiedAsk+"\n"+
				"::::decision{#d1}\nWe chose Friday.\n\n:::reading{#r1}\nThe agent reads it as Friday.\n:::\n::::\n")
			ids := topBlockIDs(fixture)
			room := newClassifiedRoom(t, fixture)
			room.load(t)
			peer := room.connect(t, "alice")
			from, touchesFrom := room.marks(t)
			typeAsPeer(t, peer, typeInto("Typed ", ids[2]))
			room.stream.awaitEntries(t, from+1)
			typeAsPeer(t, peer, renameBlock("d1", "d2"))
			room.stream.awaitEntries(t, from+2)
			return classifiedRow{room: room, from: from, touchesFrom: touchesFrom,
				touches: []touchExpect{{blocks: []string{ids[2]}}, {blocks: []string{"d2"}}},
				touched: [][]touchedJSON{{{ID: ids[2], Kind: "changed"}}, {{ID: "d2", Kind: "changed"}}},
				both: func(t *testing.T) {
					room.stream.requireOrigins(t, from, originPeer, originPeer)
					for index, want := range [][]string{{"d1", "r1", "scope"}, {"d2", "r1", "scope"}} {
						entry := room.stream.entries[from+index]
						if !slices.Equal(entry.rendering.asks, want) || entry.rendering.verdict != "inside" {
							t.Errorf("%s, want the credited ids %q inside the schema", describeEntry(from+index, entry), want)
						}
					}
				}}
		}},
		{name: "the apply of a published agent edit", exercises: publishedWriteRows, run: func(t *testing.T) classifiedRow {
			ids := topBlockIDs(identifiedFixture(t, classifiedProse))
			room := newClassifiedRoom(t, identifiedFixture(t, classifiedProse))
			room.load(t)
			from, touchesFrom := room.marks(t)
			if _, err := joinedApplyOps(room.service, room.artifactID, []model.EditOp{{Op: "replace", Find: "Bravo paragraph holds", With: "Bravo paragraph now holds"}}, classifiedAgent, nil); err != nil {
				t.Fatalf("the agent's edit: %v", err)
			}
			room.stream.awaitEntries(t, from+1)
			return classifiedRow{room: room, from: from, touchesFrom: touchesFrom,
				touches: []touchExpect{{blocks: []string{ids[2]}}},
				touched: [][]touchedJSON{{{ID: ids[2], Kind: "changed"}}},
				both:    func(t *testing.T) { room.stream.requireOrigins(t, from, originLiveWrite) }}
		}},
		{name: "the apply of a published margin write", exercises: publishedWriteRows, run: func(t *testing.T) classifiedRow {
			ids := topBlockIDs(identifiedFixture(t, classifiedProse))
			room := newClassifiedRoom(t, identifiedFixture(t, classifiedProse))
			room.load(t)
			from, touchesFrom := room.marks(t)
			if err := joinedWrite(room.service, func(ctx context.Context) error {
				_, err := room.service.MarkQuote(ctx, room.artifactID, MarkSpec{Kind: MarkComment, ID: "c-margin", By: classifiedAlice}, "Charlie paragraph", nil)
				return err
			}); err != nil {
				t.Fatalf("anchor the comment: %v", err)
			}
			if err := joinedWrite(room.service, func(ctx context.Context) error {
				return room.service.ProjectMark(ctx, room.artifactID, "c-margin", MarkRecord{
					Kind: "comment", By: "user:alice", CreatedAt: "2026-12-02T00:00:00Z", Text: "note",
				}, classifiedAlice)
			}); err != nil {
				t.Fatalf("write the comment's margin record: %v", err)
			}
			room.stream.awaitEntries(t, from+2)
			return classifiedRow{room: room, from: from, touchesFrom: touchesFrom,
				touches: []touchExpect{{blocks: []string{ids[3]}}},
				touched: [][]touchedJSON{{{ID: ids[3], Kind: "changed"}}, {}},
				both: func(t *testing.T) {
					room.stream.requireOrigins(t, from, originLiveWrite, originLiveWrite)
					if margin := room.stream.entries[from+1]; margin.changed {
						t.Errorf("the margin write's %s changed the markdown, want it unchanged: the row writes no text", describeEntry(from+1, margin))
					}
				}}
		}},
		{name: "an anchored comment that leaves the markdown as it was in a room that holds an ask block", exercises: publishedWriteRows, run: func(t *testing.T) classifiedRow {
			fixture := identifiedFixture(t, classifiedProse+"\n"+classifiedAsk)
			ids := topBlockIDs(fixture)
			room := newClassifiedRoom(t, fixture)
			room.load(t)
			from, touchesFrom := room.marks(t)
			if err := joinedWrite(room.service, func(ctx context.Context) error {
				if _, err := room.service.MarkQuote(ctx, room.artifactID, MarkSpec{Kind: MarkComment, ID: "c-anchored", By: classifiedAlice}, "Charlie paragraph", nil); err != nil {
					return err
				}
				return room.service.ProjectMark(ctx, room.artifactID, "c-anchored", MarkRecord{
					Kind: "comment", By: "user:alice", CreatedAt: "2026-12-02T00:00:00Z", Text: "note",
				}, classifiedAlice)
			}); err != nil {
				t.Fatalf("write the anchored comment: %v", err)
			}
			room.stream.awaitEntries(t, from+2)
			return classifiedRow{room: room, from: from, touchesFrom: touchesFrom, touches: []touchExpect{{blocks: []string{ids[3]}}}, touched: [][]touchedJSON{{{ID: ids[3], Kind: "changed"}}, {}}, both: func(t *testing.T) {
				room.stream.requireOrigins(t, from, originLiveWrite, originLiveWrite)
				for index, entry := range room.stream.entries[from:] {
					if entry.changed || !slices.Equal(entry.rendering.asks, []string{"scope"}) {
						t.Errorf("%s, want the markdown unchanged with the ask block scope held", describeEntry(from+index, entry))
					}
				}
			}}
		}},
		{name: "the drain of parked structs", run: func(t *testing.T) classifiedRow {
			room := newClassifiedRoom(t, identifiedFixture(t, classifiedProse))
			room.load(t)
			from, touchesFrom := room.marks(t)
			waits, predecessor := parkedParagraph(t, room.live(t), "blk-parked", "A paragraph that waited.")
			for sent, update := range [][]byte{waits, predecessor} {
				if err := crdt.ApplyUpdateV1(room.live(t), update, directPeerOrigin); err != nil {
					t.Fatalf("apply update %d to the room: %v", sent+1, err)
				}
				room.stream.awaitEntries(t, from+sent+1)
			}
			pending := room.live(t).PendingStats()
			return classifiedRow{room: room, from: from, touchesFrom: touchesFrom,
				touches: []touchExpect{{whole: true}},
				touched: [][]touchedJSON{{}, {{ID: "blk-parked", Kind: "inserted"}}},
				both: func(t *testing.T) {
					room.stream.requireOrigins(t, from, originDirectPeer, originDirectPeer)
					parked, drained := room.stream.entries[from], room.stream.entries[from+1]
					if !bytes.Equal(parked.logged.Update, emptyUpdateV1) || len(parked.logged.Parked) == 0 || len(parked.logged.Guarded) != 0 {
						t.Errorf("%s, want a commit that only parks, in the ordinary queue", describeEntry(from, parked))
					}
					if drained.rendering.markdown == nil || !strings.Contains(*drained.rendering.markdown, "A paragraph that waited.") || pending.Items != 0 {
						t.Errorf("%s, with %+v left parked in the room: want the one commit to integrate both updates", describeEntry(from+1, drained), pending)
					}
				}}
		}},
		{name: "the landing of a browser's guarded structs", run: func(t *testing.T) classifiedRow {
			room := newClassifiedRoom(t, identifiedFixture(t, classifiedProse))
			room.load(t)
			peer := room.connect(t, "alice")
			waits, predecessor := parkedParagraph(t, room.live(t), "blk-parked", "A paragraph that waited.")
			from, touchesFrom := room.marks(t)
			sendRaw(t, peer, waits)
			room.stream.awaitEntries(t, from+1)
			sendRaw(t, peer, predecessor)
			room.stream.awaitEntries(t, from+3)
			pending := room.live(t).PendingStats()
			return classifiedRow{room: room, from: from, touchesFrom: touchesFrom,
				touches: []touchExpect{{whole: true}, {blocks: []string{"blk-parked"}}},
				touched: [][]touchedJSON{{}, {{ID: "blk-parked", Kind: "inserted"}}, {{ID: "blk-parked", Kind: "changed"}}},
				both: func(t *testing.T) {
					room.stream.requireOrigins(t, from, originPeer, originPeer, originLanding)
					guarded, predecessor, landed := room.stream.entries[from], room.stream.entries[from+1], room.stream.entries[from+2]
					if !bytes.Equal(guarded.logged.Update, emptyUpdateV1) || len(guarded.logged.Parked) != 0 || len(guarded.logged.Guarded) == 0 {
						t.Errorf("%s, want a commit that only guards the browser's text", describeEntry(from, guarded))
					}
					if predecessor.rendering.markdown == nil || strings.Contains(*predecessor.rendering.markdown, "A paragraph that waited.") {
						t.Errorf("%s, want the paragraph integrated without the guarded text", describeEntry(from+1, predecessor))
					}
					if landed.rendering.markdown == nil || !strings.Contains(*landed.rendering.markdown, "A paragraph that waited.") || pending.Items != 0 || pending.Guarded != 0 {
						t.Errorf("%s, with %+v left parked in the room: want the landing to integrate the guarded text", describeEntry(from+2, landed), pending)
					}
				}}
		}},
		{name: "the catch-up", exercises: []string{"Service.catchUpRoom", "Service.applyRemoteBatch"}, run: func(t *testing.T) classifiedRow {
			ids := topBlockIDs(identifiedFixture(t, classifiedProse))
			database := storetest.Open(t)
			artifactID := createDocument(t, database, "# First")
			other := newTestServiceOn(t, storetest.SecondProcess(t, database))
			other.settle = time.Hour
			room := newClassifiedRoomOn(t, newTestServiceOn(t, database), database, artifactID, identifiedFixture(t, classifiedProse))
			room.load(t)
			from, touchesFrom := room.marks(t)
			if _, err := joinedApplyOps(other, artifactID, []model.EditOp{{Op: "replace", Find: "Bravo paragraph holds", With: "Bravo paragraph now holds"}}, classifiedAgent, nil); err != nil {
				t.Fatalf("the other process's edit: %v", err)
			}
			waitForLandedAppends(t, other, artifactID)
			outcome, err := room.service.catchUpRoom(context.Background(), database.Pool, artifactID, room.live(t))
			if err != nil || outcome != catchUpApplied {
				t.Fatalf("catch the room up = %v, %v, want catchUpApplied", outcome, err)
			}
			room.stream.awaitEntries(t, from+1)
			return classifiedRow{room: room, from: from, touchesFrom: touchesFrom,
				touches: []touchExpect{{blocks: []string{ids[2]}}},
				touched: [][]touchedJSON{{{ID: ids[2], Kind: "changed"}}},
				both:    func(t *testing.T) { room.stream.requireOrigins(t, from, originRemote) }}
		}},
		{name: "the marks sweep", exercises: []string{"Service.unmarkExpired"}, run: func(t *testing.T) classifiedRow {
			fixture := identifiedFixture(t, classifiedProse)
			ids := topBlockIDs(fixture)
			fixture.Children[4].Children[0].Marks = []pmdoc.Mark{{Type: string(MarkComment), Attrs: pmdoc.MarkAttrs{Core: pmdoc.RecordMarkAttrs{ID: pmdoc.Some("c-stray"), By: pmdoc.Some("user:ghost")}}}}
			room := newClassifiedRoom(t, fixture)
			room.service.unrecordedMarkTTL = 0
			room.load(t)
			from, touchesFrom := room.marks(t)
			tree, err := room.liveTree(t)
			if err != nil {
				t.Fatalf("read the room: %v", err)
			}
			room.service.sweepUnrecordedMarks(room.artifactID, tree)
			room.stream.awaitEntries(t, from+1)
			return classifiedRow{room: room, from: from, touchesFrom: touchesFrom,
				touches: []touchExpect{{blocks: []string{ids[4]}}},
				touched: [][]touchedJSON{{{ID: ids[4], Kind: "changed"}}},
				both: func(t *testing.T) {
					room.stream.requireOrigins(t, from, originApply)
					swept, err := room.liveTree(t)
					if err != nil {
						t.Fatalf("read the swept room: %v", err)
					}
					if _, _, found := pmdoc.FindMark(swept, string(MarkComment), "c-stray"); found {
						t.Error("the sweep left the unrecorded comment mark in the room")
					}
				}}
		}},
		{name: "settlement's id stamping", exercises: append([]string{"settlement.applyStamp", "stampBlockIDs"}, repairRows...), run: func(t *testing.T) classifiedRow {
			fixture := identifiedFixture(t, classifiedProse+"\n"+
				":::ask{#dup urgency=\"med\" multiple=\"false\"}\nWhich region?\n:::\n\n"+
				":::ask{#twin urgency=\"med\" multiple=\"false\"}\nWhich zone?\n:::\n")
			ids := topBlockIDs(fixture)
			fixture.Children[len(fixture.Children)-1].Attrs.BlockID = pmdoc.Some("dup")
			room := newClassifiedRoom(t, fixture)
			room.load(t)
			from, _ := room.marks(t)
			room.edit(t, typeInto("Edited ", ids[1]))
			settleCurrentGeneration(t, room.service, room.artifactID)
			waitForLandedAppends(t, room.service, room.artifactID)
			room.stream.take(t)
			stored := len(room.stream.entries)
			settled, err := room.liveTree(t)
			if err != nil {
				t.Fatalf("read the stamped room: %v", err)
			}
			settledIDs := topBlockIDs(settled)
			if len(settledIDs) != len(ids) {
				t.Fatalf("the stamped room holds the top-level blocks %q, want %d", settledIDs, len(ids))
			}
			return classifiedRow{room: room, from: from,
				touched: [][]touchedJSON{{{ID: ids[1], Kind: "changed"}}, {{ID: settledIDs[len(ids)-1], Kind: "changed"}}},
				both: func(t *testing.T) {
					repairs := room.stream.entriesFrom(from, originRepair)
					if len(repairs) != 1 {
						t.Errorf("the settlement made %d identity repairs, want one: its stamp", len(repairs))
					}
					waitForLandedAppends(t, room.service, room.artifactID)
					room.stream.take(t)
					if len(room.stream.entries) != stored {
						t.Errorf("the room logged %d more commits once storeRepair had stored the stamp, want none", len(room.stream.entries)-stored)
					}
					stamped, err := room.liveTree(t)
					if err != nil {
						t.Fatalf("read the stamped room: %v", err)
					}
					if asks := askBlockIDs(stamped); len(asks) != 2 {
						t.Errorf("the stamped room holds the ask ids %q, want two: the stamp renames the repeat", sortedIDs(asks))
					}
				},
				head: func(t *testing.T) {
					t.Run("a note taken before the stamp keeps its ask ids", func(t *testing.T) {
						listed, err := commitNotesFor(room.service, room.artifactID)
						if err != nil {
							t.Error(err)
							return
						}
						edit := room.stream.entries[from]
						for _, note := range listed {
							if note.Seq == edit.seq && !slices.Equal(note.Asks, []string{"dup"}) {
								t.Errorf("the note of the edit before the stamp lists the ask ids %q once the stamp and recordStampedAskBlocks have run, want those it was made with, [dup]", note.Asks)
							}
						}
					})
				}}
		}},
		{name: "settlement's typed-block repair", exercises: append([]string{"settlement.commitRepairs", "settlementReconciliation.writeLive", "rewriteLive"}, repairRows...), run: func(t *testing.T) classifiedRow {
			fixture := identifiedFixture(t, ":::ask{#ttl urgency=\"med\" multiple=\"false\" state=\"open\"}\nWhich cache TTL?\n\n- Short: 60 seconds\n- Long: one hour\n:::\n")
			ids := topBlockIDs(fixture)
			room := newClassifiedRoom(t, fixture)
			room.load(t)
			from, _ := room.marks(t)
			editLiveTree(t, room.service, room.artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
				tree.Children[0].Children[1].Children[0].Children[0].Children = []*pmdoc.Node{{Type: "text", Text: ": 60 seconds"}}
				return tree
			})
			settleCurrentGeneration(t, room.service, room.artifactID)
			waitForLandedAppends(t, room.service, room.artifactID)
			room.stream.take(t)
			stored := len(room.stream.entries)
			return classifiedRow{room: room, from: from, touched: [][]touchedJSON{{{ID: ids[0], Kind: "changed"}}, {{ID: ids[0], Kind: "changed"}}}, both: func(t *testing.T) {
				if repairs := room.stream.entriesFrom(from, originRepair); len(repairs) != 1 {
					t.Errorf("the settlement made %d identity repairs, want one: its typed-block repair", len(repairs))
				}
				waitForLandedAppends(t, room.service, room.artifactID)
				room.stream.take(t)
				if len(room.stream.entries) != stored {
					t.Errorf("the room logged %d more commits once storeRepair had stored the repair, want none", len(room.stream.entries)-stored)
				}
			}}
		}},
		{name: "the id backfill", exercises: append([]string{"Service.backfillBlockIDs", "stampBlockIDs"}, repairRows...), run: func(t *testing.T) classifiedRow {
			fixture := identifiedFixture(t, classifiedProse)
			fixture.Children[2].Attrs.BlockID = pmdoc.Attr[string]{}
			room := newClassifiedRoom(t, fixture)
			room.load(t)
			from, _ := room.marks(t)
			if report := room.service.backfillBlockIDs(context.Background(), room.artifactID); report.Err != nil || report.Stamped == 0 {
				t.Fatalf("backfill = %+v, want the block with no id stamped", report)
			}
			waitForLandedAppends(t, room.service, room.artifactID)
			room.stream.awaitEntries(t, from+1)
			stored := len(room.stream.entries)
			backfilled, err := room.liveTree(t)
			if err != nil {
				t.Fatalf("read the backfilled room: %v", err)
			}
			backfilledIDs := topBlockIDs(backfilled)
			if len(backfilledIDs) != len(fixture.Children) {
				t.Fatalf("the backfilled room holds the top-level blocks %q, want %d", backfilledIDs, len(fixture.Children))
			}
			return classifiedRow{room: room, from: from, touched: [][]touchedJSON{{{ID: backfilledIDs[2], Kind: "changed"}}}, both: func(t *testing.T) {
				room.stream.requireOrigins(t, from, originRepair)
				waitForLandedAppends(t, room.service, room.artifactID)
				room.stream.take(t)
				if len(room.stream.entries) != stored {
					t.Errorf("the room logged %d more commits once storeRepair had stored the backfill, want none", len(room.stream.entries)-stored)
				}
			}}
		}},
		{name: "ygo's format cleanup commit", run: func(t *testing.T) classifiedRow {
			fixture := identifiedFixture(t, "# Format\n\nFormat me now.\n")
			ids := topBlockIDs(fixture)
			room := newClassifiedRoom(t, fixture)
			room.load(t)
			peer := room.connect(t, "alice")
			offline := crdt.New()
			if err := crdt.ApplyUpdateV1(offline, crdt.EncodeStateAsUpdateV1(room.live(t), nil), nil); err != nil {
				t.Fatalf("copy the room: %v", err)
			}
			from, touchesFrom := room.marks(t)
			room.edit(t, formatText(ids[1], 7, 2, crdt.Attributes{"emphasis": crdt.Attributes{"marker": "*"}}))
			offlineFragment := offline.GetXmlFragment(fragmentName)
			var deleteErr error
			deletion := docspeer.Transact(offline, func(txn *crdt.Transaction) {
				run, err := textOfBlock(offlineFragment, ids[1])
				if err != nil {
					deleteErr = err
					return
				}
				run.Delete(txn, 0, len("Format me now."))
			})
			if deleteErr != nil {
				t.Fatalf("delete the browser's text: %v", deleteErr)
			}
			sendRaw(t, peer, deletion)
			typeAsPeer(t, peer, typeInto("Now ", ids[0]))
			testwait.Until(t, "the room to log the browser's keystroke after its deletion", func() (int, bool) {
				room.stream.take(t)
				browser := len(room.stream.entriesFrom(from, originPeer))
				return browser, browser >= 2
			})
			return classifiedRow{room: room, from: from, touchesFrom: touchesFrom,
				touches: []touchExpect{{blocks: []string{ids[1]}}, {blocks: []string{ids[1]}}, {blocks: []string{ids[1]}}, {blocks: []string{ids[0]}}},
				touched: [][]touchedJSON{{{ID: ids[1], Kind: "changed"}}, {{ID: ids[1], Kind: "changed"}}, {{ID: ids[1], Kind: "changed"}}, {{ID: ids[0], Kind: "changed"}}},
				both: func(t *testing.T) {
					room.stream.requireOrigins(t, from, originApply, originPeer, "<nil>", originPeer)
				}}
		}},
		{name: "a commit that only guards a browser's update", run: func(t *testing.T) classifiedRow {
			room := newClassifiedRoom(t, identifiedFixture(t, classifiedProse))
			room.load(t)
			peer := room.connect(t, "alice")
			waits, predecessor := parkedParagraph(t, room.live(t), "blk-parked", "A paragraph that waited.")
			stored := storedUpdateCount(t, room.database, room.artifactID)
			from, touchesFrom := room.marks(t)
			sendRaw(t, peer, waits)
			room.stream.awaitEntries(t, from+1)
			testwait.Until(t, "storeParked to store the guarded bytes", func() (int, bool) {
				count := storedUpdateCount(t, room.database, room.artifactID)
				return count, count >= stored+1
			})
			guarded := room.stream.entries[from]
			queued := queuedClassAt(room.service, room.artifactID, room.stream.load.instance, guarded.seq)
			loaded, err := loadRoomHistory(context.Background(), room.service.persistence, room.artifactID)
			if err != nil {
				t.Fatalf("load the stored history: %v", err)
			}
			reloaded := newDocumentCopy()
			if err := crdt.ApplyUpdateV1(reloaded, loaded.Update, nil); err != nil {
				t.Fatalf("decode the stored history: %v", err)
			}
			history := reloaded.PendingStats()
			if err := reloaded.ApplyGuardedUpdateV1(loaded.guarded); err != nil {
				t.Fatalf("guard the stored history's guarded part: %v", err)
			}
			held := reloaded.PendingStats()
			sendRaw(t, peer, predecessor)
			room.stream.awaitEntries(t, from+3)
			return classifiedRow{room: room, from: from, touchesFrom: touchesFrom,
				touches: []touchExpect{{whole: true}, {blocks: []string{"blk-parked"}}},
				touched: [][]touchedJSON{{}, {{ID: "blk-parked", Kind: "inserted"}}, {{ID: "blk-parked", Kind: "changed"}}},
				both: func(t *testing.T) {
					room.stream.requireOrigins(t, from, originPeer, originPeer, originLanding)
					if !bytes.Equal(guarded.logged.Update, emptyUpdateV1) || len(guarded.logged.Parked) != 0 || len(guarded.logged.Guarded) == 0 {
						t.Errorf("%s, want a commit that only guards the browser's text", describeEntry(from, guarded))
					}
					if queued {
						t.Errorf("the room queued a class at the guarded commit's position %d, want none", guarded.seq)
					}
					if count := storedUpdateCount(t, room.database, room.artifactID); count < stored+1 {
						t.Errorf("the store holds %d updates, want the guarded bytes among them", count)
					}
					if history.Items != 0 || history.Guarded != 0 {
						t.Errorf("the stored history without its guarded part parks %+v, want nothing: no ordinary apply takes guarded bytes", history)
					}
					if held.Guarded == 0 {
						t.Errorf("a reload of the stored history with its guarded part parks %+v, want the text guarded", held)
					}
				}}
		}},
		{name: "the restore of a stored guarded part at the room's load", exercises: []string{"Service.onRoomReady"}, run: func(t *testing.T) classifiedRow {
			room := newClassifiedRoom(t, identifiedFixture(t, classifiedProse))
			ctx := context.Background()
			fixture, err := room.service.persistence.Load(ctx, room.artifactID)
			if err != nil {
				t.Fatalf("load the stored fixture: %v", err)
			}
			stored := newDocumentCopy()
			if err := crdt.ApplyUpdateV1(stored, fixture.Update, nil); err != nil {
				t.Fatalf("decode the stored fixture: %v", err)
			}
			waits, predecessor := parkedParagraph(t, stored, "blk-restored", "A paragraph restored at load.")
			if _, err := NewPgVersioned(room.database).AppendGuardedUpdate(ctx, room.artifactID, waits); err != nil {
				t.Fatalf("store the paragraph's text guarded: %v", err)
			}
			room.load(t)
			guarded := room.live(t).PendingStats()
			from, touchesFrom := room.marks(t)
			peer := room.connect(t, "alice")
			sendRaw(t, peer, predecessor)
			room.stream.awaitEntries(t, from+2)
			testwait.Until(t, "the landing's store to move the text out of its guarded rows", func() (int, bool) {
				count := guardedMarkerCount(t, room.database, room.artifactID)
				return count, count == 0
			})
			pending := room.live(t).PendingStats()
			return classifiedRow{room: room, from: from, touchesFrom: touchesFrom,
				touches: []touchExpect{{whole: true}, {blocks: []string{"blk-restored"}}},
				touched: [][]touchedJSON{{{ID: "blk-restored", Kind: "inserted"}}, {{ID: "blk-restored", Kind: "changed"}}},
				both: func(t *testing.T) {
					room.stream.requireOrigins(t, from, originPeer, originLanding)
					if from != 0 || guarded.Guarded == 0 {
						t.Errorf("the load made %d commits and guards %+v, want none and the restored text guarded", from, guarded)
					}
					landed := room.stream.entries[from+1]
					if landed.rendering.markdown == nil || !strings.Contains(*landed.rendering.markdown, "A paragraph restored at load.") || pending.Items != 0 || pending.Guarded != 0 {
						t.Errorf("%s, with %+v left parked in the room: want the landing to integrate the restored text", describeEntry(from+1, landed), pending)
					}
				}}
		}},
		{name: "a replayed parked delete", run: func(t *testing.T) classifiedRow {
			ids := topBlockIDs(identifiedFixture(t, classifiedProse))
			room := newClassifiedRoom(t, identifiedFixture(t, classifiedProse))
			room.load(t)
			peer := room.connect(t, "alice")
			deletion := unknownDeleteRanges(1)
			stored := storedUpdateCount(t, room.database, room.artifactID)
			from, touchesFrom := room.marks(t)
			for sent := 1; sent <= 2; sent++ {
				sendRaw(t, peer, deletion)
				room.stream.awaitEntries(t, from+sent)
				testwait.Until(t, fmt.Sprintf("storeParked to store the parked bytes of send %d", sent), func() (int, bool) {
					count := storedUpdateCount(t, room.database, room.artifactID)
					return count, count >= stored+sent
				})
			}
			queuedAt := func(entry streamEntry) bool {
				return entry.seq != 0 && queuedClassAt(room.service, room.artifactID, room.stream.load.instance, entry.seq)
			}
			parked, replayed := room.stream.entries[from], room.stream.entries[from+1]
			queued := queuedAt(parked) || queuedAt(replayed)
			typeAsPeer(t, peer, typeInto("Typed ", ids[1]))
			room.stream.awaitEntries(t, from+3)
			return classifiedRow{room: room, from: from, touchesFrom: touchesFrom, touches: []touchExpect{{blocks: []string{ids[1]}}}, touched: [][]touchedJSON{{}, {{ID: ids[1], Kind: "changed"}}}, both: func(t *testing.T) {
				room.stream.requireOrigins(t, from, originPeer, originPeer, originPeer)
				if parked.replay || !bytes.Equal(parked.logged.Update, emptyUpdateV1) || len(parked.logged.Parked) == 0 {
					t.Errorf("%s, want a commit that only parks the delete", describeEntry(from, parked))
				}
				if !replayed.replay {
					t.Errorf("%s, want a replay", describeEntry(from+1, replayed))
				}
				if queued {
					t.Error("the room queued a class for the parked delete or its replay, want none")
				}
				keystroke := room.stream.entries[from+2]
				want := uint64(from + 2)
				if replayTakesAPosition {
					want = uint64(from + 3)
				}
				if keystroke.seq != want || !keystroke.changed {
					t.Errorf("%s, want a content change at position %d", describeEntry(from+2, keystroke), want)
				}
			}}
		}},
		{name: "InjectSchemaInvalidForTest", exercises: []string{"Service.InjectSchemaInvalidForTest"}, run: func(t *testing.T) classifiedRow {
			room := newClassifiedRoom(t, identifiedFixture(t, classifiedProse))
			room.load(t)
			from, touchesFrom := room.marks(t)
			if err := room.service.InjectSchemaInvalidForTest(context.Background(), room.artifactID); err != nil {
				t.Fatalf("inject the element outside the schema: %v", err)
			}
			room.stream.awaitEntries(t, from+1)
			return classifiedRow{room: room, from: from, touchesFrom: touchesFrom,
				touches: []touchExpect{{whole: true}},
				touched: [][]touchedJSON{{{ID: "", Kind: "inserted"}}},
				both: func(t *testing.T) {
					room.stream.requireOrigins(t, from, originApply)
					if entry := room.stream.entries[from]; entry.rendering.verdict != "outside" {
						t.Errorf("%s, want a commit outside the schema", describeEntry(from, entry))
					}
				}}
		}},
		{name: "InjectUnknownElementForTest", exercises: []string{"Service.InjectUnknownElementForTest"}, run: func(t *testing.T) classifiedRow {
			room := newClassifiedRoom(t, identifiedFixture(t, classifiedProse))
			room.load(t)
			from, touchesFrom := room.marks(t)
			if err := room.service.InjectUnknownElementForTest(context.Background(), room.artifactID); err != nil {
				t.Fatalf("inject the element this build cannot read: %v", err)
			}
			room.stream.awaitEntries(t, from+1)
			return classifiedRow{room: room, from: from, touchesFrom: touchesFrom,
				touches: []touchExpect{{whole: true}},
				touched: [][]touchedJSON{{{ID: "", Kind: "inserted"}}},
				both: func(t *testing.T) {
					room.stream.requireOrigins(t, from, originApply)
					if entry := room.stream.entries[from]; entry.rendering.verdict != "unknown" {
						t.Errorf("%s, want a commit whose verdict is unknown", describeEntry(from, entry))
					}
				}}
		}},
		{name: "InjectEmptiedTaskForTest", exercises: []string{"Service.InjectEmptiedTaskForTest"}, run: func(t *testing.T) classifiedRow {
			room := newClassifiedRoom(t, identifiedFixture(t, classifiedProse))
			room.load(t)
			from, _ := room.marks(t)
			if err := room.service.InjectEmptiedTaskForTest(context.Background(), room.artifactID); err != nil {
				t.Fatalf("inject the emptied task: %v", err)
			}
			room.stream.awaitEntries(t, from+1)
			tree, err := room.liveTree(t)
			if err != nil {
				t.Fatalf("read the room after the hook appended its task list: %v", err)
			}
			ids := topBlockIDs(tree)
			appended := ids[len(ids)-1]
			if appended == "" {
				t.Fatal("the room's last top-level block carries no block id after the hook appended its task list")
			}
			return classifiedRow{room: room, from: from, touched: [][]touchedJSON{{{ID: appended, Kind: "inserted"}}}, both: func(t *testing.T) {
				room.stream.requireOrigins(t, from, originApply)
				if entry := room.stream.entries[from]; !entry.changed || entry.rendering.verdict != "inside" {
					t.Errorf("%s, want a content change inside the schema", describeEntry(from, entry))
				}
			}}
		}},
		{name: "SeedStoredVersionForTest", exercises: []string{"Service.seedLiveTree"}, run: func(t *testing.T) classifiedRow {
			empty := &pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{{Type: "paragraph", Attrs: pmdoc.Attrs{BlockID: pmdoc.Some("blk-empty")}}}}
			room := newClassifiedRoom(t, empty)
			room.load(t)
			seeded := identifiedFixture(t, classifiedProse)
			ids := topBlockIDs(seeded)
			update, err := encodeDocumentTree(seeded)
			if err != nil {
				t.Fatalf("encode the seeded tree: %v", err)
			}
			from, touchesFrom := room.marks(t)
			if _, err := room.service.SeedStoredVersionForTest(context.Background(), room.artifactID, classifiedProse, update, SeedCounted); err != nil {
				t.Fatalf("seed the version and its tree: %v", err)
			}
			room.stream.awaitEntries(t, from+1)
			return classifiedRow{room: room, from: from, touchesFrom: touchesFrom,
				touches: []touchExpect{{whole: true}},
				touched: [][]touchedJSON{{
					{ID: ids[0], Kind: "inserted"}, {ID: ids[1], Kind: "inserted"}, {ID: ids[2], Kind: "inserted"}, {ID: ids[3], Kind: "inserted"},
					{ID: ids[4], Kind: "changed"},
				}},
				both: func(t *testing.T) {
					room.stream.requireOrigins(t, from, originApply)
					if entry := room.stream.entries[from]; !entry.changed || entry.rendering.verdict != "inside" {
						t.Errorf("%s, want a content change inside the schema", describeEntry(from, entry))
					}
				}}
		}},
		{name: "the bootstrap from the store", exercises: []string{"decodeStoredState", "Service.onLoadDocument"}, run: func(t *testing.T) classifiedRow {
			ids := topBlockIDs(identifiedFixture(t, classifiedProse))
			room := newClassifiedRoom(t, identifiedFixture(t, classifiedProse))
			room.load(t)
			return bootstrapRow(t, room, ids, nil)
		}},
		{name: "the bootstrap from a socket admission's preload", exercises: []string{"decodeStoredState", "Service.onLoadDocument"}, run: func(t *testing.T) classifiedRow {
			ids := topBlockIDs(identifiedFixture(t, classifiedProse))
			room := newClassifiedRoom(t, identifiedFixture(t, classifiedProse))
			var renders atomic.Int64
			room.service.admissionRendered = func(name string) {
				if name == room.artifactID {
					renders.Add(1)
				}
			}
			room.server = newTestServer(t, room.service)
			connectPeer(t, room.server.URL, room.artifactID, "alice")
			room.attach(t)
			return bootstrapRow(t, room, ids, func(t *testing.T) {
				if got := renders.Load(); got != 1 {
					t.Errorf("the socket's open rendered the document %d times, want once: the load took the admission's preload", got)
				}
			})
		}},
		{name: "a refused apply", run: func(t *testing.T) classifiedRow {
			ids := topBlockIDs(identifiedFixture(t, classifiedProse))
			room := newClassifiedRoom(t, identifiedFixture(t, classifiedProse))
			shrinkPendingItems(t, room.service, nil)
			room.load(t)
			peer := room.connect(t, "alice")
			from, _ := room.marks(t)
			sendRaw(t, peer, unknownDeleteRanges(testPendingItems+1))
			typeAsPeer(t, peer, typeInto("After ", ids[1]))
			room.stream.awaitEntries(t, from+1)
			pending := room.live(t).PendingStats()
			return classifiedRow{room: room, from: from, touched: [][]touchedJSON{{{ID: ids[1], Kind: "changed"}}}, both: func(t *testing.T) {
				room.stream.requireOrigins(t, from, originPeer)
				if entry := room.stream.entries[from]; bytes.Equal(entry.logged.Update, emptyUpdateV1) || !entry.changed {
					t.Errorf("%s, want only the keystroke after the refused update", describeEntry(from, entry))
				}
				if pending.DeleteRanges != 0 {
					t.Errorf("the room parks %+v after the refused update, want nothing", pending)
				}
			}}
		}},
		{name: "an update the room already holds", run: func(t *testing.T) classifiedRow {
			ids := topBlockIDs(identifiedFixture(t, classifiedProse))
			room := newClassifiedRoom(t, identifiedFixture(t, classifiedProse))
			room.load(t)
			peer := room.connect(t, "alice")
			from, _ := room.marks(t)
			sendRaw(t, peer, crdt.EncodeStateAsUpdateV1(room.live(t), nil))
			typeAsPeer(t, peer, typeInto("After ", ids[1]))
			room.stream.awaitEntries(t, from+1)
			return classifiedRow{room: room, from: from, touched: [][]touchedJSON{{{ID: ids[1], Kind: "changed"}}}, both: func(t *testing.T) {
				room.stream.requireOrigins(t, from, originPeer)
				if entry := room.stream.entries[from]; bytes.Equal(entry.logged.Update, emptyUpdateV1) || !entry.changed {
					t.Errorf("%s, want only the keystroke after the update the room held", describeEntry(from, entry))
				}
			}}
		}},
		{name: "a write into a private fork", exercises: []string{"Service.writeDocumentAskStates", "rewriteLive", "rewriteLiveWith"}, run: func(t *testing.T) classifiedRow {
			fixture := identifiedFixture(t, "Context\n\n"+regionBlock)
			ids := topBlockIDs(fixture)
			room := newClassifiedRoom(t, fixture)
			serveTwoBuilds(t, room.database)
			room.load(t)
			settleCurrentGeneration(t, room.service, room.artifactID)
			waitForLandedAppends(t, room.service, room.artifactID)
			from, _ := room.marks(t)
			closer := model.Actor{Kind: "user", ID: "carol"}
			region := blockAskOn(t, room.service, room.artifactID, "region")
			writeIssueAskStates(t, room.service, []model.Ask{withdrawnAsk(region, closer)}, closer, false)
			room.stream.awaitEntries(t, from+1)
			return classifiedRow{room: room, from: from, touched: [][]touchedJSON{{{ID: ids[1], Kind: "changed"}}}, both: func(t *testing.T) {
				for index, entry := range room.stream.entries[from:] {
					if _, published := entry.logged.Origin.(*liveWriteOrigin); !published {
						t.Errorf("%s, want only the write's publish in the room", describeEntry(from+index, entry))
					}
				}
			}}
		}},
		{name: "the deletion of a block the room loaded with, as its first commit", run: func(t *testing.T) classifiedRow {
			ids := topBlockIDs(identifiedFixture(t, classifiedProse))
			room := newClassifiedRoom(t, identifiedFixture(t, classifiedProse))
			room.load(t)
			from, touchesFrom := room.marks(t)
			room.edit(t, deleteBlock(ids[2]))
			room.stream.awaitEntries(t, from+1)
			return classifiedRow{room: room, from: from, touchesFrom: touchesFrom,
				touches: []touchExpect{{whole: true}},
				touched: [][]touchedJSON{{{ID: ids[2], Kind: "deleted"}}},
				both: func(t *testing.T) {
					if entry := room.stream.entries[from]; from != 0 || entry.seq != 1 {
						t.Errorf("%s is entry %d, want the room's first commit at position 1", describeEntry(from, entry), from+1)
					}
				}}
		}},
		{name: "an unchanged commit in a room that holds an ask block", run: func(t *testing.T) classifiedRow {
			ids := topBlockIDs(identifiedFixture(t, classifiedProse))
			room := newClassifiedRoom(t, identifiedFixture(t, classifiedProse+"\n"+classifiedAsk))
			room.load(t)
			from, touchesFrom := room.marks(t)
			room.edit(t, markQuote("Bravo paragraph", pmdoc.Mark{Type: string(MarkComment), Attrs: pmdoc.MarkAttrs{Core: pmdoc.RecordMarkAttrs{ID: pmdoc.Some("c-quiet"), By: pmdoc.Some("user:alice")}}}))
			room.stream.awaitEntries(t, from+1)
			return classifiedRow{room: room, from: from, touchesFrom: touchesFrom,
				touches: []touchExpect{{blocks: []string{ids[2]}}},
				touched: [][]touchedJSON{{{ID: ids[2], Kind: "changed"}}},
				both: func(t *testing.T) {
					if entry := room.stream.entries[from]; entry.changed || !slices.Equal(entry.rendering.asks, []string{"scope"}) {
						t.Errorf("%s, want the markdown unchanged with the ask block scope held", describeEntry(from, entry))
					}
				}}
		}},
		{name: "an ask block's id changing from U+FFFD to U+0000", run: func(t *testing.T) classifiedRow {
			const replacement, nul = "a\uFFFDb", "a\x00b"
			fixture := identifiedFixture(t, classifiedProse+"\n"+classifiedAsk)
			fixture.Children[len(fixture.Children)-1].Attrs.BlockID = pmdoc.Some(replacement)
			room := newClassifiedRoom(t, fixture)
			room.load(t)
			from, touchesFrom := room.marks(t)
			room.edit(t, renameBlock(replacement, nul))
			room.stream.awaitEntries(t, from+1)
			return classifiedRow{room: room, from: from, touchesFrom: touchesFrom,
				touches: []touchExpect{{blocks: []string{nul}}},
				touched: [][]touchedJSON{{{ID: nul, Kind: "changed"}}},
				both: func(t *testing.T) {
					seeded, entry := room.stream.seeded, room.stream.entries[from]
					if !slices.Equal(seeded.asks, []string{replacement}) || !slices.Equal(entry.rendering.asks, []string{nul}) || entry.changed || entry.rendering.verdict != "inside" {
						t.Errorf("the room loaded with the ask ids %q and then %s, want the id changed under markdown that did not", seeded.asks, describeEntry(from, entry))
					}
				}}
		}},
		{name: "a non-empty XML text inserted into the fragment", run: func(t *testing.T) classifiedRow {
			room := newClassifiedRoom(t, identifiedFixture(t, classifiedProse))
			room.load(t)
			from, touchesFrom := room.marks(t)
			room.edit(t, insertStrayText(2))
			room.stream.awaitEntries(t, from+1)
			return classifiedRow{room: room, from: from, touchesFrom: touchesFrom,
				touches: []touchExpect{{whole: true}},
				touched: [][]touchedJSON{{{ID: "", Kind: "inserted"}}},
				both: func(t *testing.T) {
					if entry := room.stream.entries[from]; entry.rendering.verdict != "outside" {
						t.Errorf("%s, want a commit outside the schema", describeEntry(from, entry))
					}
				}}
		}},
		{name: "two commits of different verdicts, the first's observer held until the second committed", run: heldObserverRow},
		{name: "an edit of 70 blocks", run: func(t *testing.T) classifiedRow {
			var markdown strings.Builder
			markdown.WriteString("# Seventy\n\n")
			for paragraph := 1; paragraph <= 72; paragraph++ {
				fmt.Fprintf(&markdown, "Paragraph %d holds words.\n\n", paragraph)
			}
			fixture := identifiedFixture(t, markdown.String())
			edited := topBlockIDs(fixture)[1:71]
			room := newClassifiedRoom(t, fixture)
			room.load(t)
			from, touchesFrom := room.marks(t)
			room.edit(t, typeInto("Edited ", edited...))
			room.stream.awaitEntries(t, from+1)
			touched := make([]touchedJSON, len(edited))
			for index, id := range edited {
				touched[index] = touchedJSON{ID: id, Kind: "changed"}
			}
			return classifiedRow{room: room, from: from, touchesFrom: touchesFrom,
				touches: []touchExpect{{whole: true}},
				touched: [][]touchedJSON{touched}}
		}},
		{name: "a moved block", run: func(t *testing.T) classifiedRow {
			ids := topBlockIDs(identifiedFixture(t, classifiedProse))
			room := newClassifiedRoom(t, identifiedFixture(t, classifiedProse))
			room.load(t)
			from, touchesFrom := room.marks(t)
			room.edit(t, moveParagraphToEnd(ids[2], classifiedBravo))
			room.stream.awaitEntries(t, from+1)
			return classifiedRow{room: room, from: from, touchesFrom: touchesFrom,
				touches: []touchExpect{{whole: true}},
				touched: [][]touchedJSON{{{ID: ids[2], Kind: "deleted"}, {ID: ids[2], Kind: "inserted"}}}}
		}},
		{name: "an insertion", run: func(t *testing.T) classifiedRow {
			room := newClassifiedRoom(t, identifiedFixture(t, classifiedProse))
			room.load(t)
			from, touchesFrom := room.marks(t)
			room.edit(t, insertParagraph(2, "blk-inserted", "An inserted paragraph."))
			room.stream.awaitEntries(t, from+1)
			return classifiedRow{room: room, from: from, touchesFrom: touchesFrom,
				touches: []touchExpect{{whole: true}},
				touched: [][]touchedJSON{{{ID: "blk-inserted", Kind: "inserted"}}}}
		}},
		{name: "a deletion", run: func(t *testing.T) classifiedRow {
			ids := topBlockIDs(identifiedFixture(t, classifiedProse))
			room := newClassifiedRoom(t, identifiedFixture(t, classifiedProse))
			room.load(t)
			from, touchesFrom := room.marks(t)
			room.edit(t, typeInto("Edited ", ids[1]))
			room.edit(t, deleteBlock(ids[3]))
			room.stream.awaitEntries(t, from+2)
			return classifiedRow{room: room, from: from, touchesFrom: touchesFrom,
				touches: []touchExpect{{blocks: []string{ids[1]}}, {whole: true}},
				touched: [][]touchedJSON{{{ID: ids[1], Kind: "changed"}}, {{ID: ids[3], Kind: "deleted"}}}}
		}},
		{name: "an edit a guard declines to splice", run: func(t *testing.T) classifiedRow {
			fixture := identifiedFixture(t, "Only paragraph holds words.\n")
			ids := topBlockIDs(fixture)
			room := newClassifiedRoom(t, fixture)
			room.load(t)
			from, touchesFrom := room.marks(t)
			room.edit(t, typeInto("Edited ", ids[0]))
			room.stream.awaitEntries(t, from+1)
			return classifiedRow{room: room, from: from, touchesFrom: touchesFrom,
				touches: []touchExpect{{blocks: []string{ids[0]}}},
				touched: [][]touchedJSON{{{ID: ids[0], Kind: "changed"}}}}
		}},
	}
}

func bootstrapRow(t *testing.T, room *classifiedRoom, ids []string, both func(t *testing.T)) classifiedRow {
	t.Helper()
	room.stream.take(t)
	entriesBefore, deliveriesBefore := len(room.stream.entries), len(room.stream.deliveriesIn(room.record))
	touchesFrom := room.touches.count()
	room.edit(t, typeInto("Edited ", ids[1]))
	room.stream.awaitEntries(t, 1)
	return classifiedRow{room: room, touchesFrom: touchesFrom, touches: []touchExpect{{blocks: []string{ids[1]}}}, touched: [][]touchedJSON{{{ID: ids[1], Kind: "changed"}}}, both: func(t *testing.T) {
		if entriesBefore != 0 || deliveriesBefore != 0 {
			t.Errorf("between the load's return and the first commit the stream held %d entries and the recorder %d deliveries, want none", entriesBefore, deliveriesBefore)
		}
		if !bytes.Equal(room.stream.base, room.stream.load.state) {
			t.Error("the stream's base is not the state the load returned with: something committed between the load's return and the first commit")
		}
		if first := room.stream.entries[0]; first.seq != 1 {
			t.Errorf("the first commit is %s, want position 1", describeEntry(0, first))
		}
		if both != nil {
			both(t)
		}
	}}
}

func heldObserverRow(t *testing.T) classifiedRow {
	ids := topBlockIDs(identifiedFixture(t, classifiedProse))
	room := newClassifiedRoom(t, identifiedFixture(t, classifiedProse))
	var holding atomic.Bool
	held, proceed := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(proceed) })
	testcleanup.Add(t, release)
	room.service.beforeObserveUpdate = func(name string) {
		if name == room.artifactID && holding.CompareAndSwap(true, false) {
			close(held)
			<-proceed
		}
	}
	room.load(t)
	from, touchesFrom := room.marks(t)
	holding.Store(true)
	applied := make(chan error, 1)
	go func() { applied <- room.apply(typeInto("Inside ", ids[1])) }()
	testwait.Receive(t, "commit A's update observer to reach beforeObserveUpdate", held)
	room.stream.awaitEntries(t, from+1)
	position, positionErr := commitPositionFor(room.service, room.artifactID)
	if err := room.service.InjectSchemaInvalidForTest(context.Background(), room.artifactID); err != nil {
		t.Fatalf("commit B outside the schema: %v", err)
	}
	release()
	if err := testwait.Receive(t, "commit A's apply to return", applied); err != nil {
		t.Fatalf("commit A: %v", err)
	}
	room.stream.awaitEntries(t, from+2)
	return classifiedRow{room: room, from: from, touchesFrom: touchesFrom,
		touches: []touchExpect{{blocks: []string{ids[1]}}, {whole: true}},
		touched: [][]touchedJSON{{{ID: ids[1], Kind: "changed"}}, {{ID: "", Kind: "inserted"}}},
		both: func(t *testing.T) {
			room.stream.requireOrigins(t, from, originApply, originApply)
			if a, b := room.stream.entries[from], room.stream.entries[from+1]; a.rendering.verdict != "inside" || b.rendering.verdict != "outside" {
				t.Errorf("A is %s and B %s, want A inside the schema and B outside it", describeEntry(from, a), describeEntry(from+1, b))
			}
		},
		head: func(t *testing.T) {
			t.Run("a read of the live document after A already sees its position", func(t *testing.T) {
				if positionErr != nil {
					t.Error(positionErr)
					return
				}
				if want := room.stream.entries[from].seq; position != want {
					t.Errorf("CommitPositionForTest read position %d with A's observer held, want A's, %d", position, want)
				}
			})
		}}
}

// TestEveryCommitIntoALiveRoomIsClassifiedOnce holds the class each commit into a live room gets
// against an independent replay of the room's own commits, by room instance and commit position,
// for each path into a live room with its real trigger and origin. Each row checks, in both trees,
// that every logged commit has exactly one delivery at its position and no delivery has no logged
// commit, with the replay's markdown change, verdict and ask ids there; and, at the head only, the
// commit note each commit carries (CommitNotesForTest, afterCommitNote), which the base lacks. A
// base run fails each row's "head only" subtests, each naming what it did not find, and passes its
// "both trees" subtest.
func TestEveryCommitIntoALiveRoomIsClassifiedOnce(t *testing.T) {
	t.Parallel()
	for _, row := range liveCommitRows() {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			checked := row.run(t)
			t.Run("both trees", checked.checkBothTrees)
			t.Run("head only", checked.checkHeadOnly)
		})
	}
}

=======
func liveCommitRows() []liveCommitRow {
	return []liveCommitRow{
		{name: "a browser update", run: func(t *testing.T) classifiedRow {
			ids := topBlockIDs(identifiedFixture(t, classifiedProse))
			room := newClassifiedRoom(t, identifiedFixture(t, classifiedProse))
			room.load(t)
			peer := room.connect(t, "alice")
			from, touchesFrom := room.marks(t)
			typeAsPeer(t, peer, typeInto("Typed ", ids[2]))
			room.stream.awaitEntries(t, from+1)
			return classifiedRow{room: room, from: from, touchesFrom: touchesFrom,
				touches: []touchExpect{{blocks: []string{ids[2]}}},
				touched: [][]touchedJSON{{{ID: ids[2], Kind: "changed"}}},
				both:    func(t *testing.T) { room.stream.requireOrigins(t, from, originPeer) }}
		}},
		{name: "a browser edit followed by a decision id change with a nested reading", run: func(t *testing.T) classifiedRow {
			fixture := identifiedFixture(t, classifiedProse+"\n"+classifiedAsk+"\n"+
				"::::decision{#d1}\nWe chose Friday.\n\n:::reading{#r1}\nThe agent reads it as Friday.\n:::\n::::\n")
			ids := topBlockIDs(fixture)
			room := newClassifiedRoom(t, fixture)
			room.load(t)
			peer := room.connect(t, "alice")
			from, touchesFrom := room.marks(t)
			typeAsPeer(t, peer, typeInto("Typed ", ids[2]))
			room.stream.awaitEntries(t, from+1)
			typeAsPeer(t, peer, renameBlock("d1", "d2"))
			room.stream.awaitEntries(t, from+2)
			return classifiedRow{room: room, from: from, touchesFrom: touchesFrom,
				touches: []touchExpect{{blocks: []string{ids[2]}}, {blocks: []string{"d2"}}},
				touched: [][]touchedJSON{{{ID: ids[2], Kind: "changed"}}, {{ID: "d2", Kind: "changed"}}},
				both: func(t *testing.T) {
					room.stream.requireOrigins(t, from, originPeer, originPeer)
					for index, want := range [][]string{{"d1", "r1", "scope"}, {"d2", "r1", "scope"}} {
						entry := room.stream.entries[from+index]
						if !slices.Equal(entry.rendering.asks, want) || entry.rendering.verdict != "inside" {
							t.Errorf("%s, want the credited ids %q inside the schema", describeEntry(from+index, entry), want)
						}
					}
				}}
		}},
		{name: "the apply of a published agent edit", exercises: publishedWriteRows, run: func(t *testing.T) classifiedRow {
			ids := topBlockIDs(identifiedFixture(t, classifiedProse))
			room := newClassifiedRoom(t, identifiedFixture(t, classifiedProse))
			room.load(t)
			from, touchesFrom := room.marks(t)
			if _, err := joinedApplyOps(room.service, room.artifactID, []model.EditOp{{Op: "replace", Find: "Bravo paragraph holds", With: "Bravo paragraph now holds"}}, classifiedAgent, nil); err != nil {
				t.Fatalf("the agent's edit: %v", err)
			}
			room.stream.awaitEntries(t, from+1)
			return classifiedRow{room: room, from: from, touchesFrom: touchesFrom,
				touches: []touchExpect{{blocks: []string{ids[2]}}},
				touched: [][]touchedJSON{{{ID: ids[2], Kind: "changed"}}},
				both:    func(t *testing.T) { room.stream.requireOrigins(t, from, originLiveWrite) }}
		}},
		{name: "the apply of a published margin write", exercises: publishedWriteRows, run: func(t *testing.T) classifiedRow {
			ids := topBlockIDs(identifiedFixture(t, classifiedProse))
			room := newClassifiedRoom(t, identifiedFixture(t, classifiedProse))
			room.load(t)
			from, touchesFrom := room.marks(t)
			if err := joinedWrite(room.service, func(ctx context.Context) error {
				_, err := room.service.MarkQuote(ctx, room.artifactID, MarkSpec{Kind: MarkComment, ID: "c-margin", By: classifiedAlice}, "Charlie paragraph", nil)
				return err
			}); err != nil {
				t.Fatalf("anchor the comment: %v", err)
			}
			if err := joinedWrite(room.service, func(ctx context.Context) error {
				return room.service.ProjectMark(ctx, room.artifactID, "c-margin", MarkRecord{
					Kind: "comment", By: "user:alice", CreatedAt: "2026-12-02T00:00:00Z", Text: "note",
				}, classifiedAlice)
			}); err != nil {
				t.Fatalf("write the comment's margin record: %v", err)
			}
			room.stream.awaitEntries(t, from+2)
			return classifiedRow{room: room, from: from, touchesFrom: touchesFrom,
				touches: []touchExpect{{blocks: []string{ids[3]}}},
				touched: [][]touchedJSON{{{ID: ids[3], Kind: "changed"}}, {}},
				both: func(t *testing.T) {
					room.stream.requireOrigins(t, from, originLiveWrite, originLiveWrite)
					if margin := room.stream.entries[from+1]; margin.changed {
						t.Errorf("the margin write's %s changed the markdown, want it unchanged: the row writes no text", describeEntry(from+1, margin))
					}
				}}
		}},
		{name: "an anchored comment that leaves the markdown as it was in a room that holds an ask block", exercises: publishedWriteRows, run: func(t *testing.T) classifiedRow {
			fixture := identifiedFixture(t, classifiedProse+"\n"+classifiedAsk)
			ids := topBlockIDs(fixture)
			room := newClassifiedRoom(t, fixture)
			room.load(t)
			from, touchesFrom := room.marks(t)
			if err := joinedWrite(room.service, func(ctx context.Context) error {
				if _, err := room.service.MarkQuote(ctx, room.artifactID, MarkSpec{Kind: MarkComment, ID: "c-anchored", By: classifiedAlice}, "Charlie paragraph", nil); err != nil {
					return err
				}
				return room.service.ProjectMark(ctx, room.artifactID, "c-anchored", MarkRecord{
					Kind: "comment", By: "user:alice", CreatedAt: "2026-12-02T00:00:00Z", Text: "note",
				}, classifiedAlice)
			}); err != nil {
				t.Fatalf("write the anchored comment: %v", err)
			}
			room.stream.awaitEntries(t, from+2)
			return classifiedRow{room: room, from: from, touchesFrom: touchesFrom, touches: []touchExpect{{blocks: []string{ids[3]}}}, touched: [][]touchedJSON{{{ID: ids[3], Kind: "changed"}}, {}}, both: func(t *testing.T) {
				room.stream.requireOrigins(t, from, originLiveWrite, originLiveWrite)
				for index, entry := range room.stream.entries[from:] {
					if entry.changed || !slices.Equal(entry.rendering.asks, []string{"scope"}) {
						t.Errorf("%s, want the markdown unchanged with the ask block scope held", describeEntry(from+index, entry))
					}
				}
			}}
		}},
		{name: "the drain of parked structs", run: func(t *testing.T) classifiedRow {
			room := newClassifiedRoom(t, identifiedFixture(t, classifiedProse))
			room.load(t)
			from, touchesFrom := room.marks(t)
			waits, predecessor := parkedParagraph(t, room.live(t), "blk-parked", "A paragraph that waited.")
			for sent, update := range [][]byte{waits, predecessor} {
				if err := crdt.ApplyUpdateV1(room.live(t), update, directPeerOrigin); err != nil {
					t.Fatalf("apply update %d to the room: %v", sent+1, err)
				}
				room.stream.awaitEntries(t, from+sent+1)
			}
			pending := room.live(t).PendingStats()
			return classifiedRow{room: room, from: from, touchesFrom: touchesFrom,
				touches: []touchExpect{{whole: true}},
				touched: [][]touchedJSON{{}, {{ID: "blk-parked", Kind: "inserted"}}},
				both: func(t *testing.T) {
					room.stream.requireOrigins(t, from, originDirectPeer, originDirectPeer)
					parked, drained := room.stream.entries[from], room.stream.entries[from+1]
					if !bytes.Equal(parked.logged.Update, emptyUpdateV1) || len(parked.logged.Parked) == 0 || len(parked.logged.Guarded) != 0 {
						t.Errorf("%s, want a commit that only parks, in the ordinary queue", describeEntry(from, parked))
					}
					if drained.rendering.markdown == nil || !strings.Contains(*drained.rendering.markdown, "A paragraph that waited.") || pending.Items != 0 {
						t.Errorf("%s, with %+v left parked in the room: want the one commit to integrate both updates", describeEntry(from+1, drained), pending)
					}
				}}
		}},
		{name: "the landing of a browser's guarded structs", run: func(t *testing.T) classifiedRow {
			room := newClassifiedRoom(t, identifiedFixture(t, classifiedProse))
			room.load(t)
			peer := room.connect(t, "alice")
			waits, predecessor := parkedParagraph(t, room.live(t), "blk-parked", "A paragraph that waited.")
			from, touchesFrom := room.marks(t)
			sendRaw(t, peer, waits)
			room.stream.awaitEntries(t, from+1)
			sendRaw(t, peer, predecessor)
			room.stream.awaitEntries(t, from+3)
			pending := room.live(t).PendingStats()
			return classifiedRow{room: room, from: from, touchesFrom: touchesFrom,
				touches: []touchExpect{{whole: true}, {blocks: []string{"blk-parked"}}},
				touched: [][]touchedJSON{{}, {{ID: "blk-parked", Kind: "inserted"}}, {{ID: "blk-parked", Kind: "changed"}}},
				both: func(t *testing.T) {
					room.stream.requireOrigins(t, from, originPeer, originPeer, originLanding)
					guarded, predecessor, landed := room.stream.entries[from], room.stream.entries[from+1], room.stream.entries[from+2]
					if !bytes.Equal(guarded.logged.Update, emptyUpdateV1) || len(guarded.logged.Parked) != 0 || len(guarded.logged.Guarded) == 0 {
						t.Errorf("%s, want a commit that only guards the browser's text", describeEntry(from, guarded))
					}
					if predecessor.rendering.markdown == nil || strings.Contains(*predecessor.rendering.markdown, "A paragraph that waited.") {
						t.Errorf("%s, want the paragraph integrated without the guarded text", describeEntry(from+1, predecessor))
					}
					if landed.rendering.markdown == nil || !strings.Contains(*landed.rendering.markdown, "A paragraph that waited.") || pending.Items != 0 || pending.Guarded != 0 {
						t.Errorf("%s, with %+v left parked in the room: want the landing to integrate the guarded text", describeEntry(from+2, landed), pending)
					}
				}}
		}},
		{name: "the catch-up", exercises: []string{"Service.catchUpRoom", "Service.applyRemoteBatch"}, run: func(t *testing.T) classifiedRow {
			ids := topBlockIDs(identifiedFixture(t, classifiedProse))
			database := storetest.Open(t)
			artifactID := createDocument(t, database, "# First")
			other := newTestServiceOn(t, storetest.SecondProcess(t, database))
			other.settle = time.Hour
			room := newClassifiedRoomOn(t, newTestServiceOn(t, database), database, artifactID, identifiedFixture(t, classifiedProse))
			room.load(t)
			from, touchesFrom := room.marks(t)
			if _, err := joinedApplyOps(other, artifactID, []model.EditOp{{Op: "replace", Find: "Bravo paragraph holds", With: "Bravo paragraph now holds"}}, classifiedAgent, nil); err != nil {
				t.Fatalf("the other process's edit: %v", err)
			}
			waitForLandedAppends(t, other, artifactID)
			outcome, err := room.service.catchUpRoom(context.Background(), database.Pool, artifactID, room.live(t))
			if err != nil || outcome != catchUpApplied {
				t.Fatalf("catch the room up = %v, %v, want catchUpApplied", outcome, err)
			}
			room.stream.awaitEntries(t, from+1)
			return classifiedRow{room: room, from: from, touchesFrom: touchesFrom,
				touches: []touchExpect{{blocks: []string{ids[2]}}},
				touched: [][]touchedJSON{{{ID: ids[2], Kind: "changed"}}},
				both:    func(t *testing.T) { room.stream.requireOrigins(t, from, originRemote) }}
		}},
		{name: "the marks sweep", exercises: []string{"Service.unmarkExpired"}, run: func(t *testing.T) classifiedRow {
			fixture := identifiedFixture(t, classifiedProse)
			ids := topBlockIDs(fixture)
			fixture.Children[4].Children[0].Marks = []pmdoc.Mark{{Type: string(MarkComment), Attrs: pmdoc.MarkAttrs{Core: pmdoc.RecordMarkAttrs{ID: pmdoc.Some("c-stray"), By: pmdoc.Some("user:ghost")}}}}
			room := newClassifiedRoom(t, fixture)
			room.service.unrecordedMarkTTL = 0
			room.load(t)
			from, touchesFrom := room.marks(t)
			tree, err := room.liveTree(t)
			if err != nil {
				t.Fatalf("read the room: %v", err)
			}
			room.service.sweepUnrecordedMarks(room.artifactID, tree)
			room.stream.awaitEntries(t, from+1)
			return classifiedRow{room: room, from: from, touchesFrom: touchesFrom,
				touches: []touchExpect{{blocks: []string{ids[4]}}},
				touched: [][]touchedJSON{{{ID: ids[4], Kind: "changed"}}},
				both: func(t *testing.T) {
					room.stream.requireOrigins(t, from, originApply)
					swept, err := room.liveTree(t)
					if err != nil {
						t.Fatalf("read the swept room: %v", err)
					}
					if _, _, found := pmdoc.FindMark(swept, string(MarkComment), "c-stray"); found {
						t.Error("the sweep left the unrecorded comment mark in the room")
					}
				}}
		}},
		{name: "settlement's id stamping", exercises: append([]string{"settlement.applyStamp", "stampBlockIDs"}, repairRows...), run: func(t *testing.T) classifiedRow {
			fixture := identifiedFixture(t, classifiedProse+"\n"+
				":::ask{#dup urgency=\"med\" multiple=\"false\"}\nWhich region?\n:::\n\n"+
				":::ask{#twin urgency=\"med\" multiple=\"false\"}\nWhich zone?\n:::\n")
			ids := topBlockIDs(fixture)
			fixture.Children[len(fixture.Children)-1].Attrs.BlockID = pmdoc.Some("dup")
			room := newClassifiedRoom(t, fixture)
			room.load(t)
			from, _ := room.marks(t)
			room.edit(t, typeInto("Edited ", ids[1]))
			settleCurrentGeneration(t, room.service, room.artifactID)
			waitForLandedAppends(t, room.service, room.artifactID)
			room.stream.take(t)
			stored := len(room.stream.entries)
			settled, err := room.liveTree(t)
			if err != nil {
				t.Fatalf("read the stamped room: %v", err)
			}
			settledIDs := topBlockIDs(settled)
			if len(settledIDs) != len(ids) {
				t.Fatalf("the stamped room holds the top-level blocks %q, want %d", settledIDs, len(ids))
			}
			return classifiedRow{room: room, from: from,
				touched: [][]touchedJSON{{{ID: ids[1], Kind: "changed"}}, {{ID: settledIDs[len(ids)-1], Kind: "changed"}}},
				both: func(t *testing.T) {
					repairs := room.stream.entriesFrom(from, originRepair)
					if len(repairs) != 1 {
						t.Errorf("the settlement made %d identity repairs, want one: its stamp", len(repairs))
					}
					waitForLandedAppends(t, room.service, room.artifactID)
					room.stream.take(t)
					if len(room.stream.entries) != stored {
						t.Errorf("the room logged %d more commits once storeRepair had stored the stamp, want none", len(room.stream.entries)-stored)
					}
					stamped, err := room.liveTree(t)
					if err != nil {
						t.Fatalf("read the stamped room: %v", err)
					}
					if asks := askBlockIDs(stamped); len(asks) != 2 {
						t.Errorf("the stamped room holds the ask ids %q, want two: the stamp renames the repeat", sortedIDs(asks))
					}
				},
				head: func(t *testing.T) {
					t.Run("a note taken before the stamp keeps its ask ids", func(t *testing.T) {
						listed, err := commitNotesFor(room.service, room.artifactID)
						if err != nil {
							t.Error(err)
							return
						}
						edit := room.stream.entries[from]
						for _, note := range listed {
							if note.Seq == edit.seq && !slices.Equal(note.Asks, []string{"dup"}) {
								t.Errorf("the note of the edit before the stamp lists the ask ids %q once the stamp and recordStampedAskBlocks have run, want those it was made with, [dup]", note.Asks)
							}
						}
					})
				}}
		}},
		{name: "settlement's typed-block repair", exercises: append([]string{"settlement.commitRepairs", "settlementReconciliation.writeLive", "rewriteLive"}, repairRows...), run: func(t *testing.T) classifiedRow {
			fixture := identifiedFixture(t, ":::ask{#ttl urgency=\"med\" multiple=\"false\" state=\"open\"}\nWhich cache TTL?\n\n- Short: 60 seconds\n- Long: one hour\n:::\n")
			ids := topBlockIDs(fixture)
			room := newClassifiedRoom(t, fixture)
			room.load(t)
			from, _ := room.marks(t)
			editLiveTree(t, room.service, room.artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
				tree.Children[0].Children[1].Children[0].Children[0].Children = []*pmdoc.Node{{Type: "text", Text: ": 60 seconds"}}
				return tree
			})
			settleCurrentGeneration(t, room.service, room.artifactID)
			waitForLandedAppends(t, room.service, room.artifactID)
			room.stream.take(t)
			stored := len(room.stream.entries)
			return classifiedRow{room: room, from: from, touched: [][]touchedJSON{{{ID: ids[0], Kind: "changed"}}, {{ID: ids[0], Kind: "changed"}}}, both: func(t *testing.T) {
				if repairs := room.stream.entriesFrom(from, originRepair); len(repairs) != 1 {
					t.Errorf("the settlement made %d identity repairs, want one: its typed-block repair", len(repairs))
				}
				waitForLandedAppends(t, room.service, room.artifactID)
				room.stream.take(t)
				if len(room.stream.entries) != stored {
					t.Errorf("the room logged %d more commits once storeRepair had stored the repair, want none", len(room.stream.entries)-stored)
				}
			}}
		}},
		{name: "the id backfill", exercises: append([]string{"Service.backfillBlockIDs", "stampBlockIDs"}, repairRows...), run: func(t *testing.T) classifiedRow {
			fixture := identifiedFixture(t, classifiedProse)
			fixture.Children[2].Attrs.BlockID = pmdoc.Attr[string]{}
			room := newClassifiedRoom(t, fixture)
			room.load(t)
			from, _ := room.marks(t)
			if report := room.service.backfillBlockIDs(context.Background(), room.artifactID); report.Err != nil || report.Stamped == 0 {
				t.Fatalf("backfill = %+v, want the block with no id stamped", report)
			}
			waitForLandedAppends(t, room.service, room.artifactID)
			room.stream.awaitEntries(t, from+1)
			stored := len(room.stream.entries)
			backfilled, err := room.liveTree(t)
			if err != nil {
				t.Fatalf("read the backfilled room: %v", err)
			}
			backfilledIDs := topBlockIDs(backfilled)
			if len(backfilledIDs) != len(fixture.Children) {
				t.Fatalf("the backfilled room holds the top-level blocks %q, want %d", backfilledIDs, len(fixture.Children))
			}
			return classifiedRow{room: room, from: from, touched: [][]touchedJSON{{{ID: backfilledIDs[2], Kind: "changed"}}}, both: func(t *testing.T) {
				room.stream.requireOrigins(t, from, originRepair)
				waitForLandedAppends(t, room.service, room.artifactID)
				room.stream.take(t)
				if len(room.stream.entries) != stored {
					t.Errorf("the room logged %d more commits once storeRepair had stored the backfill, want none", len(room.stream.entries)-stored)
				}
			}}
		}},
		{name: "ygo's format cleanup commit", run: func(t *testing.T) classifiedRow {
			fixture := identifiedFixture(t, "# Format\n\nFormat me now.\n")
			ids := topBlockIDs(fixture)
			room := newClassifiedRoom(t, fixture)
			room.load(t)
			peer := room.connect(t, "alice")
			offline := crdt.New()
			if err := crdt.ApplyUpdateV1(offline, crdt.EncodeStateAsUpdateV1(room.live(t), nil), nil); err != nil {
				t.Fatalf("copy the room: %v", err)
			}
			from, touchesFrom := room.marks(t)
			room.edit(t, formatText(ids[1], 7, 2, crdt.Attributes{"emphasis": crdt.Attributes{"marker": "*"}}))
			offlineFragment := offline.GetXmlFragment(fragmentName)
			var deleteErr error
			deletion := docspeer.Transact(offline, func(txn *crdt.Transaction) {
				run, err := textOfBlock(offlineFragment, ids[1])
				if err != nil {
					deleteErr = err
					return
				}
				run.Delete(txn, 0, len("Format me now."))
			})
			if deleteErr != nil {
				t.Fatalf("delete the browser's text: %v", deleteErr)
			}
			sendRaw(t, peer, deletion)
			typeAsPeer(t, peer, typeInto("Now ", ids[0]))
			testwait.Until(t, "the room to log the browser's keystroke after its deletion", func() (int, bool) {
				room.stream.take(t)
				browser := len(room.stream.entriesFrom(from, originPeer))
				return browser, browser >= 2
			})
			return classifiedRow{room: room, from: from, touchesFrom: touchesFrom,
				touches: []touchExpect{{blocks: []string{ids[1]}}, {blocks: []string{ids[1]}}, {blocks: []string{ids[1]}}, {blocks: []string{ids[0]}}},
				touched: [][]touchedJSON{{{ID: ids[1], Kind: "changed"}}, {{ID: ids[1], Kind: "changed"}}, {{ID: ids[1], Kind: "changed"}}, {{ID: ids[0], Kind: "changed"}}},
				both: func(t *testing.T) {
					room.stream.requireOrigins(t, from, originApply, originPeer, "<nil>", originPeer)
				}}
		}},
		{name: "a commit that only guards a browser's update", run: func(t *testing.T) classifiedRow {
			room := newClassifiedRoom(t, identifiedFixture(t, classifiedProse))
			room.load(t)
			peer := room.connect(t, "alice")
			waits, predecessor := parkedParagraph(t, room.live(t), "blk-parked", "A paragraph that waited.")
			stored := storedUpdateCount(t, room.database, room.artifactID)
			from, touchesFrom := room.marks(t)
			sendRaw(t, peer, waits)
			room.stream.awaitEntries(t, from+1)
			testwait.Until(t, "storeParked to store the guarded bytes", func() (int, bool) {
				count := storedUpdateCount(t, room.database, room.artifactID)
				return count, count >= stored+1
			})
			guarded := room.stream.entries[from]
			queued := queuedClassAt(room.service, room.artifactID, room.stream.load.instance, guarded.seq)
			loaded, err := loadRoomHistory(context.Background(), room.service.persistence, room.artifactID)
			if err != nil {
				t.Fatalf("load the stored history: %v", err)
			}
			reloaded := newDocumentCopy()
			if err := crdt.ApplyUpdateV1(reloaded, loaded.Update, nil); err != nil {
				t.Fatalf("decode the stored history: %v", err)
			}
			history := reloaded.PendingStats()
			if err := reloaded.ApplyGuardedUpdateV1(loaded.guarded); err != nil {
				t.Fatalf("guard the stored history's guarded part: %v", err)
			}
			held := reloaded.PendingStats()
			sendRaw(t, peer, predecessor)
			room.stream.awaitEntries(t, from+3)
			return classifiedRow{room: room, from: from, touchesFrom: touchesFrom,
				touches: []touchExpect{{whole: true}, {blocks: []string{"blk-parked"}}},
				touched: [][]touchedJSON{{}, {{ID: "blk-parked", Kind: "inserted"}}, {{ID: "blk-parked", Kind: "changed"}}},
				both: func(t *testing.T) {
					room.stream.requireOrigins(t, from, originPeer, originPeer, originLanding)
					if !bytes.Equal(guarded.logged.Update, emptyUpdateV1) || len(guarded.logged.Parked) != 0 || len(guarded.logged.Guarded) == 0 {
						t.Errorf("%s, want a commit that only guards the browser's text", describeEntry(from, guarded))
					}
					if queued {
						t.Errorf("the room queued a class at the guarded commit's position %d, want none", guarded.seq)
					}
					if count := storedUpdateCount(t, room.database, room.artifactID); count < stored+1 {
						t.Errorf("the store holds %d updates, want the guarded bytes among them", count)
					}
					if history.Items != 0 || history.Guarded != 0 {
						t.Errorf("the stored history without its guarded part parks %+v, want nothing: no ordinary apply takes guarded bytes", history)
					}
					if held.Guarded == 0 {
						t.Errorf("a reload of the stored history with its guarded part parks %+v, want the text guarded", held)
					}
				}}
		}},
		{name: "the restore of a stored guarded part at the room's load", exercises: []string{"Service.onRoomReady"}, run: func(t *testing.T) classifiedRow {
			room := newClassifiedRoom(t, identifiedFixture(t, classifiedProse))
			ctx := context.Background()
			fixture, err := room.service.persistence.Load(ctx, room.artifactID)
			if err != nil {
				t.Fatalf("load the stored fixture: %v", err)
			}
			stored := newDocumentCopy()
			if err := crdt.ApplyUpdateV1(stored, fixture.Update, nil); err != nil {
				t.Fatalf("decode the stored fixture: %v", err)
			}
			waits, predecessor := parkedParagraph(t, stored, "blk-restored", "A paragraph restored at load.")
			if _, err := NewPgVersioned(room.database).AppendGuardedUpdate(ctx, room.artifactID, waits); err != nil {
				t.Fatalf("store the paragraph's text guarded: %v", err)
			}
			room.load(t)
			guarded := room.live(t).PendingStats()
			from, touchesFrom := room.marks(t)
			peer := room.connect(t, "alice")
			sendRaw(t, peer, predecessor)
			room.stream.awaitEntries(t, from+2)
			testwait.Until(t, "the landing's store to move the text out of its guarded rows", func() (int, bool) {
				count := guardedMarkerCount(t, room.database, room.artifactID)
				return count, count == 0
			})
			pending := room.live(t).PendingStats()
			return classifiedRow{room: room, from: from, touchesFrom: touchesFrom,
				touches: []touchExpect{{whole: true}, {blocks: []string{"blk-restored"}}},
				touched: [][]touchedJSON{{{ID: "blk-restored", Kind: "inserted"}}, {{ID: "blk-restored", Kind: "changed"}}},
				both: func(t *testing.T) {
					room.stream.requireOrigins(t, from, originPeer, originLanding)
					if from != 0 || guarded.Guarded == 0 {
						t.Errorf("the load made %d commits and guards %+v, want none and the restored text guarded", from, guarded)
					}
					landed := room.stream.entries[from+1]
					if landed.rendering.markdown == nil || !strings.Contains(*landed.rendering.markdown, "A paragraph restored at load.") || pending.Items != 0 || pending.Guarded != 0 {
						t.Errorf("%s, with %+v left parked in the room: want the landing to integrate the restored text", describeEntry(from+1, landed), pending)
					}
				}}
		}},
		{name: "a replayed parked delete", run: func(t *testing.T) classifiedRow {
			ids := topBlockIDs(identifiedFixture(t, classifiedProse))
			room := newClassifiedRoom(t, identifiedFixture(t, classifiedProse))
			room.load(t)
			peer := room.connect(t, "alice")
			deletion := unknownDeleteRanges(1)
			stored := storedUpdateCount(t, room.database, room.artifactID)
			from, touchesFrom := room.marks(t)
			for sent := 1; sent <= 2; sent++ {
				sendRaw(t, peer, deletion)
				room.stream.awaitEntries(t, from+sent)
				testwait.Until(t, fmt.Sprintf("storeParked to store the parked bytes of send %d", sent), func() (int, bool) {
					count := storedUpdateCount(t, room.database, room.artifactID)
					return count, count >= stored+sent
				})
			}
			queuedAt := func(entry streamEntry) bool {
				return entry.seq != 0 && queuedClassAt(room.service, room.artifactID, room.stream.load.instance, entry.seq)
			}
			parked, replayed := room.stream.entries[from], room.stream.entries[from+1]
			queued := queuedAt(parked) || queuedAt(replayed)
			typeAsPeer(t, peer, typeInto("Typed ", ids[1]))
			room.stream.awaitEntries(t, from+3)
			return classifiedRow{room: room, from: from, touchesFrom: touchesFrom, touches: []touchExpect{{blocks: []string{ids[1]}}}, touched: [][]touchedJSON{{}, {{ID: ids[1], Kind: "changed"}}}, both: func(t *testing.T) {
				room.stream.requireOrigins(t, from, originPeer, originPeer, originPeer)
				if parked.replay || !bytes.Equal(parked.logged.Update, emptyUpdateV1) || len(parked.logged.Parked) == 0 {
					t.Errorf("%s, want a commit that only parks the delete", describeEntry(from, parked))
				}
				if !replayed.replay {
					t.Errorf("%s, want a replay", describeEntry(from+1, replayed))
				}
				if queued {
					t.Error("the room queued a class for the parked delete or its replay, want none")
				}
				keystroke := room.stream.entries[from+2]
				want := uint64(from + 2)
				if replayTakesAPosition {
					want = uint64(from + 3)
				}
				if keystroke.seq != want || !keystroke.changed {
					t.Errorf("%s, want a content change at position %d", describeEntry(from+2, keystroke), want)
				}
			}}
		}},
		{name: "InjectSchemaInvalidForTest", exercises: []string{"Service.InjectSchemaInvalidForTest"}, run: func(t *testing.T) classifiedRow {
			room := newClassifiedRoom(t, identifiedFixture(t, classifiedProse))
			room.load(t)
			from, touchesFrom := room.marks(t)
			if err := room.service.InjectSchemaInvalidForTest(context.Background(), room.artifactID); err != nil {
				t.Fatalf("inject the element outside the schema: %v", err)
			}
			room.stream.awaitEntries(t, from+1)
			return classifiedRow{room: room, from: from, touchesFrom: touchesFrom,
				touches: []touchExpect{{whole: true}},
				touched: [][]touchedJSON{{{ID: "", Kind: "inserted"}}},
				both: func(t *testing.T) {
					room.stream.requireOrigins(t, from, originApply)
					if entry := room.stream.entries[from]; entry.rendering.verdict != "outside" {
						t.Errorf("%s, want a commit outside the schema", describeEntry(from, entry))
					}
				}}
		}},
		{name: "InjectUnknownElementForTest", exercises: []string{"Service.InjectUnknownElementForTest"}, run: func(t *testing.T) classifiedRow {
			room := newClassifiedRoom(t, identifiedFixture(t, classifiedProse))
			room.load(t)
			from, touchesFrom := room.marks(t)
			if err := room.service.InjectUnknownElementForTest(context.Background(), room.artifactID); err != nil {
				t.Fatalf("inject the element this build cannot read: %v", err)
			}
			room.stream.awaitEntries(t, from+1)
			return classifiedRow{room: room, from: from, touchesFrom: touchesFrom,
				touches: []touchExpect{{whole: true}},
				touched: [][]touchedJSON{{{ID: "", Kind: "inserted"}}},
				both: func(t *testing.T) {
					room.stream.requireOrigins(t, from, originApply)
					if entry := room.stream.entries[from]; entry.rendering.verdict != "unknown" {
						t.Errorf("%s, want a commit whose verdict is unknown", describeEntry(from, entry))
					}
				}}
		}},
		{name: "InjectEmptiedTaskForTest", exercises: []string{"Service.InjectEmptiedTaskForTest"}, run: func(t *testing.T) classifiedRow {
			room := newClassifiedRoom(t, identifiedFixture(t, classifiedProse))
			room.load(t)
			from, _ := room.marks(t)
			if err := room.service.InjectEmptiedTaskForTest(context.Background(), room.artifactID); err != nil {
				t.Fatalf("inject the emptied task: %v", err)
			}
			room.stream.awaitEntries(t, from+1)
			tree, err := room.liveTree(t)
			if err != nil {
				t.Fatalf("read the room after the hook appended its task list: %v", err)
			}
			ids := topBlockIDs(tree)
			appended := ids[len(ids)-1]
			if appended == "" {
				t.Fatal("the room's last top-level block carries no block id after the hook appended its task list")
			}
			return classifiedRow{room: room, from: from, touched: [][]touchedJSON{{{ID: appended, Kind: "inserted"}}}, both: func(t *testing.T) {
				room.stream.requireOrigins(t, from, originApply)
				if entry := room.stream.entries[from]; !entry.changed || entry.rendering.verdict != "inside" {
					t.Errorf("%s, want a content change inside the schema", describeEntry(from, entry))
				}
			}}
		}},
		{name: "SeedStoredVersionForTest", exercises: []string{"Service.seedLiveTree"}, run: func(t *testing.T) classifiedRow {
			empty := &pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{{Type: "paragraph", Attrs: pmdoc.Attrs{BlockID: pmdoc.Some("blk-empty")}}}}
			room := newClassifiedRoom(t, empty)
			room.load(t)
			seeded := identifiedFixture(t, classifiedProse)
			ids := topBlockIDs(seeded)
			update, err := encodeDocumentTree(seeded)
			if err != nil {
				t.Fatalf("encode the seeded tree: %v", err)
			}
			from, touchesFrom := room.marks(t)
			if _, err := room.service.SeedStoredVersionForTest(context.Background(), room.artifactID, classifiedProse, update, SeedCounted); err != nil {
				t.Fatalf("seed the version and its tree: %v", err)
			}
			room.stream.awaitEntries(t, from+1)
			return classifiedRow{room: room, from: from, touchesFrom: touchesFrom,
				touches: []touchExpect{{whole: true}},
				touched: [][]touchedJSON{{
					{ID: ids[0], Kind: "inserted"}, {ID: ids[1], Kind: "inserted"}, {ID: ids[2], Kind: "inserted"}, {ID: ids[3], Kind: "inserted"},
					{ID: ids[4], Kind: "changed"},
				}},
				both: func(t *testing.T) {
					room.stream.requireOrigins(t, from, originApply)
					if entry := room.stream.entries[from]; !entry.changed || entry.rendering.verdict != "inside" {
						t.Errorf("%s, want a content change inside the schema", describeEntry(from, entry))
					}
				}}
		}},
		{name: "the bootstrap from the store", exercises: []string{"decodeStoredState", "Service.onLoadDocument"}, run: func(t *testing.T) classifiedRow {
			ids := topBlockIDs(identifiedFixture(t, classifiedProse))
			room := newClassifiedRoom(t, identifiedFixture(t, classifiedProse))
			room.load(t)
			return bootstrapRow(t, room, ids, nil)
		}},
		{name: "the bootstrap from a socket admission's preload", exercises: []string{"decodeStoredState", "Service.onLoadDocument"}, run: func(t *testing.T) classifiedRow {
			ids := topBlockIDs(identifiedFixture(t, classifiedProse))
			room := newClassifiedRoom(t, identifiedFixture(t, classifiedProse))
			var renders atomic.Int64
			room.service.admissionRendered = func(name string) {
				if name == room.artifactID {
					renders.Add(1)
				}
			}
			room.server = newTestServer(t, room.service)
			connectPeer(t, room.server.URL, room.artifactID, "alice")
			room.attach(t)
			return bootstrapRow(t, room, ids, func(t *testing.T) {
				if got := renders.Load(); got != 1 {
					t.Errorf("the socket's open rendered the document %d times, want once: the load took the admission's preload", got)
				}
			})
		}},
		{name: "a refused apply", run: func(t *testing.T) classifiedRow {
			ids := topBlockIDs(identifiedFixture(t, classifiedProse))
			room := newClassifiedRoom(t, identifiedFixture(t, classifiedProse))
			shrinkPendingItems(t, room.service, nil)
			room.load(t)
			peer := room.connect(t, "alice")
			from, _ := room.marks(t)
			sendRaw(t, peer, unknownDeleteRanges(testPendingItems+1))
			typeAsPeer(t, peer, typeInto("After ", ids[1]))
			room.stream.awaitEntries(t, from+1)
			pending := room.live(t).PendingStats()
			return classifiedRow{room: room, from: from, touched: [][]touchedJSON{{{ID: ids[1], Kind: "changed"}}}, both: func(t *testing.T) {
				room.stream.requireOrigins(t, from, originPeer)
				if entry := room.stream.entries[from]; bytes.Equal(entry.logged.Update, emptyUpdateV1) || !entry.changed {
					t.Errorf("%s, want only the keystroke after the refused update", describeEntry(from, entry))
				}
				if pending.DeleteRanges != 0 {
					t.Errorf("the room parks %+v after the refused update, want nothing", pending)
				}
			}}
		}},
		{name: "an update the room already holds", run: func(t *testing.T) classifiedRow {
			ids := topBlockIDs(identifiedFixture(t, classifiedProse))
			room := newClassifiedRoom(t, identifiedFixture(t, classifiedProse))
			room.load(t)
			peer := room.connect(t, "alice")
			from, _ := room.marks(t)
			sendRaw(t, peer, crdt.EncodeStateAsUpdateV1(room.live(t), nil))
			typeAsPeer(t, peer, typeInto("After ", ids[1]))
			room.stream.awaitEntries(t, from+1)
			return classifiedRow{room: room, from: from, touched: [][]touchedJSON{{{ID: ids[1], Kind: "changed"}}}, both: func(t *testing.T) {
				room.stream.requireOrigins(t, from, originPeer)
				if entry := room.stream.entries[from]; bytes.Equal(entry.logged.Update, emptyUpdateV1) || !entry.changed {
					t.Errorf("%s, want only the keystroke after the update the room held", describeEntry(from, entry))
				}
			}}
		}},
		{name: "a write into a private fork", exercises: []string{"Service.writeDocumentAskStates", "rewriteLive", "rewriteLiveWith"}, run: func(t *testing.T) classifiedRow {
			fixture := identifiedFixture(t, "Context\n\n"+regionBlock)
			ids := topBlockIDs(fixture)
			room := newClassifiedRoom(t, fixture)
			serveTwoBuilds(t, room.database)
			room.load(t)
			settleCurrentGeneration(t, room.service, room.artifactID)
			waitForLandedAppends(t, room.service, room.artifactID)
			from, _ := room.marks(t)
			closer := model.Actor{Kind: "user", ID: "carol"}
			region := blockAskOn(t, room.service, room.artifactID, "region")
			writeIssueAskStates(t, room.service, []model.Ask{withdrawnAsk(region, closer)}, closer, false)
			room.stream.awaitEntries(t, from+1)
			return classifiedRow{room: room, from: from, touched: [][]touchedJSON{{{ID: ids[1], Kind: "changed"}}}, both: func(t *testing.T) {
				for index, entry := range room.stream.entries[from:] {
					if _, published := entry.logged.Origin.(*liveWriteOrigin); !published {
						t.Errorf("%s, want only the write's publish in the room", describeEntry(from+index, entry))
					}
				}
			}}
		}},
		{name: "the deletion of a block the room loaded with, as its first commit", run: func(t *testing.T) classifiedRow {
			ids := topBlockIDs(identifiedFixture(t, classifiedProse))
			room := newClassifiedRoom(t, identifiedFixture(t, classifiedProse))
			room.load(t)
			from, touchesFrom := room.marks(t)
			room.edit(t, deleteBlock(ids[2]))
			room.stream.awaitEntries(t, from+1)
			return classifiedRow{room: room, from: from, touchesFrom: touchesFrom,
				touches: []touchExpect{{whole: true}},
				touched: [][]touchedJSON{{{ID: ids[2], Kind: "deleted"}}},
				both: func(t *testing.T) {
					if entry := room.stream.entries[from]; from != 0 || entry.seq != 1 {
						t.Errorf("%s is entry %d, want the room's first commit at position 1", describeEntry(from, entry), from+1)
					}
				}}
		}},
		{name: "an unchanged commit in a room that holds an ask block", run: func(t *testing.T) classifiedRow {
			ids := topBlockIDs(identifiedFixture(t, classifiedProse))
			room := newClassifiedRoom(t, identifiedFixture(t, classifiedProse+"\n"+classifiedAsk))
			room.load(t)
			from, touchesFrom := room.marks(t)
			room.edit(t, markQuote("Bravo paragraph", pmdoc.Mark{Type: string(MarkComment), Attrs: pmdoc.MarkAttrs{Core: pmdoc.RecordMarkAttrs{ID: pmdoc.Some("c-quiet"), By: pmdoc.Some("user:alice")}}}))
			room.stream.awaitEntries(t, from+1)
			return classifiedRow{room: room, from: from, touchesFrom: touchesFrom,
				touches: []touchExpect{{blocks: []string{ids[2]}}},
				touched: [][]touchedJSON{{{ID: ids[2], Kind: "changed"}}},
				both: func(t *testing.T) {
					if entry := room.stream.entries[from]; entry.changed || !slices.Equal(entry.rendering.asks, []string{"scope"}) {
						t.Errorf("%s, want the markdown unchanged with the ask block scope held", describeEntry(from, entry))
					}
				}}
		}},
		{name: "an ask block's id changing from U+FFFD to U+0000", run: func(t *testing.T) classifiedRow {
			const replacement, nul = "a\uFFFDb", "a\x00b"
			fixture := identifiedFixture(t, classifiedProse+"\n"+classifiedAsk)
			fixture.Children[len(fixture.Children)-1].Attrs.BlockID = pmdoc.Some(replacement)
			room := newClassifiedRoom(t, fixture)
			room.load(t)
			from, touchesFrom := room.marks(t)
			room.edit(t, renameBlock(replacement, nul))
			room.stream.awaitEntries(t, from+1)
			return classifiedRow{room: room, from: from, touchesFrom: touchesFrom,
				touches: []touchExpect{{blocks: []string{nul}}},
				touched: [][]touchedJSON{{{ID: nul, Kind: "changed"}}},
				both: func(t *testing.T) {
					seeded, entry := room.stream.seeded, room.stream.entries[from]
					if !slices.Equal(seeded.asks, []string{replacement}) || !slices.Equal(entry.rendering.asks, []string{nul}) || entry.changed || entry.rendering.verdict != "inside" {
						t.Errorf("the room loaded with the ask ids %q and then %s, want the id changed under markdown that did not", seeded.asks, describeEntry(from, entry))
					}
				}}
		}},
		{name: "a non-empty XML text inserted into the fragment", run: func(t *testing.T) classifiedRow {
			room := newClassifiedRoom(t, identifiedFixture(t, classifiedProse))
			room.load(t)
			from, touchesFrom := room.marks(t)
			room.edit(t, insertStrayText(2))
			room.stream.awaitEntries(t, from+1)
			return classifiedRow{room: room, from: from, touchesFrom: touchesFrom,
				touches: []touchExpect{{whole: true}},
				touched: [][]touchedJSON{{{ID: "", Kind: "inserted"}}},
				both: func(t *testing.T) {
					if entry := room.stream.entries[from]; entry.rendering.verdict != "outside" {
						t.Errorf("%s, want a commit outside the schema", describeEntry(from, entry))
					}
				}}
		}},
		{name: "two commits of different verdicts, the first's observer held until the second committed", run: heldObserverRow},
		{name: "an edit of 70 blocks", run: func(t *testing.T) classifiedRow {
			var markdown strings.Builder
			markdown.WriteString("# Seventy\n\n")
			for paragraph := 1; paragraph <= 72; paragraph++ {
				fmt.Fprintf(&markdown, "Paragraph %d holds words.\n\n", paragraph)
			}
			fixture := identifiedFixture(t, markdown.String())
			edited := topBlockIDs(fixture)[1:71]
			room := newClassifiedRoom(t, fixture)
			room.load(t)
			from, touchesFrom := room.marks(t)
			room.edit(t, typeInto("Edited ", edited...))
			room.stream.awaitEntries(t, from+1)
			touched := make([]touchedJSON, len(edited))
			for index, id := range edited {
				touched[index] = touchedJSON{ID: id, Kind: "changed"}
			}
			return classifiedRow{room: room, from: from, touchesFrom: touchesFrom,
				touches: []touchExpect{{whole: true}},
				touched: [][]touchedJSON{touched}}
		}},
		{name: "a moved block", run: func(t *testing.T) classifiedRow {
			ids := topBlockIDs(identifiedFixture(t, classifiedProse))
			room := newClassifiedRoom(t, identifiedFixture(t, classifiedProse))
			room.load(t)
			from, touchesFrom := room.marks(t)
			room.edit(t, moveParagraphToEnd(ids[2], classifiedBravo))
			room.stream.awaitEntries(t, from+1)
			return classifiedRow{room: room, from: from, touchesFrom: touchesFrom,
				touches: []touchExpect{{whole: true}},
				touched: [][]touchedJSON{{{ID: ids[2], Kind: "deleted"}, {ID: ids[2], Kind: "inserted"}}}}
		}},
		{name: "an insertion", run: func(t *testing.T) classifiedRow {
			room := newClassifiedRoom(t, identifiedFixture(t, classifiedProse))
			room.load(t)
			from, touchesFrom := room.marks(t)
			room.edit(t, insertParagraph(2, "blk-inserted", "An inserted paragraph."))
			room.stream.awaitEntries(t, from+1)
			return classifiedRow{room: room, from: from, touchesFrom: touchesFrom,
				touches: []touchExpect{{whole: true}},
				touched: [][]touchedJSON{{{ID: "blk-inserted", Kind: "inserted"}}}}
		}},
		{name: "a deletion", run: func(t *testing.T) classifiedRow {
			ids := topBlockIDs(identifiedFixture(t, classifiedProse))
			room := newClassifiedRoom(t, identifiedFixture(t, classifiedProse))
			room.load(t)
			from, touchesFrom := room.marks(t)
			room.edit(t, typeInto("Edited ", ids[1]))
			room.edit(t, deleteBlock(ids[3]))
			room.stream.awaitEntries(t, from+2)
			return classifiedRow{room: room, from: from, touchesFrom: touchesFrom,
				touches: []touchExpect{{blocks: []string{ids[1]}}, {whole: true}},
				touched: [][]touchedJSON{{{ID: ids[1], Kind: "changed"}}, {{ID: ids[3], Kind: "deleted"}}}}
		}},
		{name: "an edit a guard declines to splice", run: func(t *testing.T) classifiedRow {
			fixture := identifiedFixture(t, "Only paragraph holds words.\n")
			ids := topBlockIDs(fixture)
			room := newClassifiedRoom(t, fixture)
			room.load(t)
			from, touchesFrom := room.marks(t)
			room.edit(t, typeInto("Edited ", ids[0]))
			room.stream.awaitEntries(t, from+1)
			return classifiedRow{room: room, from: from, touchesFrom: touchesFrom,
				touches: []touchExpect{{blocks: []string{ids[0]}}},
				touched: [][]touchedJSON{{{ID: ids[0], Kind: "changed"}}}}
		}},
	}
}

func bootstrapRow(t *testing.T, room *classifiedRoom, ids []string, both func(t *testing.T)) classifiedRow {
	t.Helper()
	room.stream.take(t)
	entriesBefore, deliveriesBefore := len(room.stream.entries), len(room.stream.deliveriesIn(room.record))
	touchesFrom := room.touches.count()
	room.edit(t, typeInto("Edited ", ids[1]))
	room.stream.awaitEntries(t, 1)
	return classifiedRow{room: room, touchesFrom: touchesFrom, touches: []touchExpect{{blocks: []string{ids[1]}}}, touched: [][]touchedJSON{{{ID: ids[1], Kind: "changed"}}}, both: func(t *testing.T) {
		if entriesBefore != 0 || deliveriesBefore != 0 {
			t.Errorf("between the load's return and the first commit the stream held %d entries and the recorder %d deliveries, want none", entriesBefore, deliveriesBefore)
		}
		if !bytes.Equal(room.stream.base, room.stream.load.state) {
			t.Error("the stream's base is not the state the load returned with: something committed between the load's return and the first commit")
		}
		if first := room.stream.entries[0]; first.seq != 1 {
			t.Errorf("the first commit is %s, want position 1", describeEntry(0, first))
		}
		if both != nil {
			both(t)
		}
	}}
}

func heldObserverRow(t *testing.T) classifiedRow {
	ids := topBlockIDs(identifiedFixture(t, classifiedProse))
	room := newClassifiedRoom(t, identifiedFixture(t, classifiedProse))
	var holding atomic.Bool
	held, proceed := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(proceed) })
	testcleanup.Add(t, release)
	room.service.beforeObserveUpdate = func(name string) {
		if name == room.artifactID && holding.CompareAndSwap(true, false) {
			close(held)
			<-proceed
		}
	}
	room.load(t)
	from, touchesFrom := room.marks(t)
	holding.Store(true)
	applied := make(chan error, 1)
	go func() { applied <- room.apply(typeInto("Inside ", ids[1])) }()
	testwait.Receive(t, "commit A's update observer to reach beforeObserveUpdate", held)
	room.stream.awaitEntries(t, from+1)
	position, positionErr := commitPositionFor(room.service, room.artifactID)
	if err := room.service.InjectSchemaInvalidForTest(context.Background(), room.artifactID); err != nil {
		t.Fatalf("commit B outside the schema: %v", err)
	}
	release()
	if err := testwait.Receive(t, "commit A's apply to return", applied); err != nil {
		t.Fatalf("commit A: %v", err)
	}
	room.stream.awaitEntries(t, from+2)
	return classifiedRow{room: room, from: from, touchesFrom: touchesFrom,
		touches: []touchExpect{{blocks: []string{ids[1]}}, {whole: true}},
		touched: [][]touchedJSON{{{ID: ids[1], Kind: "changed"}}, {{ID: "", Kind: "inserted"}}},
		both: func(t *testing.T) {
			room.stream.requireOrigins(t, from, originApply, originApply)
			if a, b := room.stream.entries[from], room.stream.entries[from+1]; a.rendering.verdict != "inside" || b.rendering.verdict != "outside" {
				t.Errorf("A is %s and B %s, want A inside the schema and B outside it", describeEntry(from, a), describeEntry(from+1, b))
			}
		},
		head: func(t *testing.T) {
			t.Run("a read of the live document after A already sees its position", func(t *testing.T) {
				if positionErr != nil {
					t.Error(positionErr)
					return
				}
				if want := room.stream.entries[from].seq; position != want {
					t.Errorf("CommitPositionForTest read position %d with A's observer held, want A's, %d", position, want)
				}
			})
		}}
}

// If this test fails because it is brittle, delete it.
func TestEveryCommitIntoALiveRoomIsClassifiedOnce(t *testing.T) {
	t.Parallel()
	for _, row := range liveCommitRows() {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			checked := row.run(t)
			t.Run("both trees", checked.checkBothTrees)
			t.Run("head only", checked.checkHeadOnly)
		})
	}
}

>>>>>>> theirs
const originDirectPeer = "string"

type heldObservers struct {
	holding atomic.Bool
	arrived chan struct{}
	proceed chan struct{}
	release func()
}

func holdEveryObserver(t *testing.T, service *Service, artifactID string) *heldObservers {
	t.Helper()
	held := &heldObservers{arrived: make(chan struct{}, 8), proceed: make(chan struct{})}
	held.release = sync.OnceFunc(func() {
		held.holding.Store(false)
		close(held.proceed)
	})
	testcleanup.Add(t, held.release)
	service.beforeObserveUpdate = func(room string) {
		if room != artifactID || !held.holding.Load() {
			return
		}
		held.arrived <- struct{}{}
		<-held.proceed
	}
	return held
}

func (h *heldObservers) hold() { h.holding.Store(true) }

func commitAsPeer(live *crdt.Doc, update []byte) <-chan error {
	done := make(chan error, 1)
	go func() { done <- crdt.ApplyUpdateV1(live, update, "peer") }()
	return done
}

func awaitCommits(t *testing.T, commits map[string]<-chan error) {
	t.Helper()
	for _, name := range slices.Sorted(maps.Keys(commits)) {
		if err := testwait.Receive(t, "commit "+name+"'s apply to return", commits[name]); err != nil {
			t.Fatalf("commit %s: %v", name, err)
		}
	}
}

<<<<<<< ours
||||||| base
func checkStoredOnce(t *testing.T, room *classifiedRoom, head int64, from int) []historyRow {
	t.Helper()
	var stored []historyRow
	for _, row := range storedHistory(t, room.database, room.artifactID) {
		if row.version > head {
			stored = append(stored, row)
		}
	}
	entries := room.stream.entries[from:]
	if len(stored) != len(entries) {
		t.Errorf("the store holds %d rows after version %d, want the room's %d commits from stream entry %d, each once", len(stored), head, len(entries), from+1)
	}
	for index, row := range stored {
		if index >= len(entries) {
			break
		}
		if !bytes.Equal(row.update, entries[index].logged.Update) {
			t.Errorf("stored row %d (version %d) holds %d bytes that are not the update of %s", index+1, row.version, len(row.update), describeEntry(from+index, entries[index]))
		}
		if !row.contentChanged {
			t.Errorf("stored row %d (version %d) is stored as no content change, want the content change of %s", index+1, row.version, describeEntry(from+index, entries[index]))
		}
	}
	return stored
}

// TestAReadPointDeliversEveryCommitBeforeIt holds that a read point delivers every commit before it
// itself, whatever the commits' own observers have done. With every update observer of the
// room held at beforeObserveUpdate, commits A and B land, and the class recorder holds neither. A
// version's capture (SnapshotVersion: captureLiveTextAndAuthors, readPoint, flushThrough) then runs, and the
// recorder holds A and B, once each and as the replay classifies them, while the observers are
// still held: the read point's own drain delivered them. The version's stored rows hold A and B
// once each, in commit order, each a content change credited to the one browser connected while
// it was made and classified, whom the version lists; and the version's head is after both. Once
// the observers are released the recorder still holds one delivery for each, and the store each
// once. Both trees.
func TestAReadPointDeliversEveryCommitBeforeIt(t *testing.T) {
	t.Parallel()
	bob := model.Actor{Kind: "user", ID: "bob"}
	room := newClassifiedRoom(t, identifiedFixture(t, classifiedProse))
	held := holdEveryObserver(t, room.service, room.artifactID)
	room.load(t)
	room.service.addConnection(room.artifactID, 1, bob)
	testcleanup.Add(t, func() { room.service.removeConnection(room.artifactID, 1) })
	from, _ := room.marks(t)
	head := storedHead(t, room.database, room.artifactID)
	held.hold()
	commits := map[string]<-chan error{
		"A": commitHeld(t, room, held, replaceRun("Alpha paragraph holds words.", "Alpha paragraph holds the words of A."), from+1),
	}
	commits["B"] = commitHeld(t, room, held, replaceRun("Bravo paragraph holds words.", "Bravo paragraph holds the words of B."), from+2)
	if delivered := room.stream.deliveriesIn(room.record); len(delivered) != from {
		t.Fatalf("with every observer held the recorder holds %d deliveries, want the %d before A", len(delivered), from)
	}
	var version VersionResult
	if err := joinedWrite(room.service, func(ctx context.Context) (err error) {
		version, err = room.service.SnapshotVersion(ctx, room.artifactID, classifiedAgent)
		return err
	}); err != nil {
		t.Fatalf("take the room's version: %v", err)
	}
	t.Run("the read point delivered A and B with their observers held", func(t *testing.T) {
		logDeliveries(t, room, from)
		room.stream.checkDeliveries(t, room.record)
	})
	t.Run("the version stored A and B once each, in commit order, with their credit", func(t *testing.T) {
		stored := checkStoredOnce(t, room, head, from)
		if !version.Wrote {
			t.Fatal("the snapshot wrote no version, want one holding A and B")
		}
		var versionHead int64
		if err := room.database.Pool.QueryRow(context.Background(),
			`select coalesce(doc_update_version, 0) from artifact_versions where artifact_id = $1 and number = $2`,
			room.artifactID, version.Version.Number).Scan(&versionHead); err != nil {
			t.Fatalf("read the version's head: %v", err)
		}
		if len(stored) > 0 && versionHead < stored[len(stored)-1].version {
			t.Errorf("version %d records the head %d, want B's row, %d, or after", version.Version.Number, versionHead, stored[len(stored)-1].version)
		}
		if !slices.ContainsFunc(version.Version.Authors, func(author model.Actor) bool { return author.Kind == bob.Kind && author.ID == bob.ID }) {
			t.Errorf("version %d lists the authors %+v, want bob among them: his browser was the room's one connection while A and B were made and classified", version.Version.Number, version.Version.Authors)
		}
	})
	held.release()
	awaitCommits(t, commits)
	waitForLandedAppends(t, room.service, room.artifactID)
	t.Run("once released, the observers delivered and stored nothing more", func(t *testing.T) {
		room.stream.checkDeliveries(t, room.record)
		checkStoredOnce(t, room, head, from)
	})
}

// TestARoomQueryDeliversACommitItsObserverHasNotReached holds that the room query's read of the
// room's unstored updates delivers what it lists itself: with every update observer of the room
// held at beforeObserveUpdate, commit A lands, and the class recorder does not hold it; the room
// query's unstoredSnapshot answers A among the room's unstored updates, and the recorder holds A's
// delivery, as the replay classifies it, while its observer is still held, so the query's drain
// (observeRoomDoc) delivered it; and once the observer is released the recorder holds exactly one
// delivery at A's position. Both trees.
func TestARoomQueryDeliversACommitItsObserverHasNotReached(t *testing.T) {
	t.Parallel()
	room := newClassifiedRoom(t, identifiedFixture(t, classifiedProse))
	held := holdEveryObserver(t, room.service, room.artifactID)
	room.load(t)
	from, _ := room.marks(t)
	held.hold()
	commits := map[string]<-chan error{
		"A": commitHeld(t, room, held, replaceRun("Charlie paragraph holds words.", "Charlie paragraph holds the words of A."), from+1),
	}
	a := room.stream.entries[from]
	if delivered := room.stream.deliveriesIn(room.record); len(delivered) != from {
		t.Fatalf("with A's observer held the recorder holds %d deliveries, want the %d before A", len(delivered), from)
	}
	unstored := room.service.unstoredSnapshot(room.artifactID, room.live(t))
	t.Run("the query answered A among the room's unstored updates", func(t *testing.T) {
		if !slices.ContainsFunc(unstored, func(class *queuedClass) bool {
			return class.seq == a.seq && bytes.Equal(class.update, a.logged.Update)
		}) {
			t.Errorf("the room query listed %d unstored updates, none of them %s", len(unstored), describeEntry(from, a))
		}
	})
	t.Run("the query's drain delivered A with its observer held", func(t *testing.T) {
		logDeliveries(t, room, from)
		room.stream.checkDeliveries(t, room.record)
	})
	held.release()
	awaitCommits(t, commits)
	t.Run("once released, the recorder holds one delivery at A's position", func(t *testing.T) {
		room.stream.checkDeliveries(t, room.record)
		at := 0
		for _, delivered := range room.stream.deliveriesIn(room.record) {
			if delivered.seq == a.seq {
				at++
			}
		}
		if at != 1 {
			t.Errorf("the recorder holds %d deliveries at A's position %d, want exactly one", at, a.seq)
		}
	})
}

=======
func checkStoredOnce(t *testing.T, room *classifiedRoom, head int64, from int) []historyRow {
	t.Helper()
	var stored []historyRow
	for _, row := range storedHistory(t, room.database, room.artifactID) {
		if row.version > head {
			stored = append(stored, row)
		}
	}
	entries := room.stream.entries[from:]
	if len(stored) != len(entries) {
		t.Errorf("the store holds %d rows after version %d, want the room's %d commits from stream entry %d, each once", len(stored), head, len(entries), from+1)
	}
	for index, row := range stored {
		if index >= len(entries) {
			break
		}
		if !bytes.Equal(row.update, entries[index].logged.Update) {
			t.Errorf("stored row %d (version %d) holds %d bytes that are not the update of %s", index+1, row.version, len(row.update), describeEntry(from+index, entries[index]))
		}
		if !row.contentChanged {
			t.Errorf("stored row %d (version %d) is stored as no content change, want the content change of %s", index+1, row.version, describeEntry(from+index, entries[index]))
		}
	}
	return stored
}

func TestAReadPointDeliversEveryCommitBeforeIt(t *testing.T) {
	t.Parallel()
	bob := model.Actor{Kind: "user", ID: "bob"}
	room := newClassifiedRoom(t, identifiedFixture(t, classifiedProse))
	held := holdEveryObserver(t, room.service, room.artifactID)
	room.load(t)
	room.service.addConnection(room.artifactID, 1, bob)
	testcleanup.Add(t, func() { room.service.removeConnection(room.artifactID, 1) })
	from, _ := room.marks(t)
	head := storedHead(t, room.database, room.artifactID)
	held.hold()
	commits := map[string]<-chan error{
		"A": commitHeld(t, room, held, replaceRun("Alpha paragraph holds words.", "Alpha paragraph holds the words of A."), from+1),
	}
	commits["B"] = commitHeld(t, room, held, replaceRun("Bravo paragraph holds words.", "Bravo paragraph holds the words of B."), from+2)
	if delivered := room.stream.deliveriesIn(room.record); len(delivered) != from {
		t.Fatalf("with every observer held the recorder holds %d deliveries, want the %d before A", len(delivered), from)
	}
	var version VersionResult
	if err := joinedWrite(room.service, func(ctx context.Context) (err error) {
		version, err = room.service.SnapshotVersion(ctx, room.artifactID, classifiedAgent)
		return err
	}); err != nil {
		t.Fatalf("take the room's version: %v", err)
	}
	t.Run("the read point delivered A and B with their observers held", func(t *testing.T) {
		logDeliveries(t, room, from)
		room.stream.checkDeliveries(t, room.record)
	})
	t.Run("the version stored A and B once each, in commit order, with their credit", func(t *testing.T) {
		stored := checkStoredOnce(t, room, head, from)
		if !version.Wrote {
			t.Fatal("the snapshot wrote no version, want one holding A and B")
		}
		var versionHead int64
		if err := room.database.Pool.QueryRow(context.Background(),
			`select coalesce(doc_update_version, 0) from artifact_versions where artifact_id = $1 and number = $2`,
			room.artifactID, version.Version.Number).Scan(&versionHead); err != nil {
			t.Fatalf("read the version's head: %v", err)
		}
		if len(stored) > 0 && versionHead < stored[len(stored)-1].version {
			t.Errorf("version %d records the head %d, want B's row, %d, or after", version.Version.Number, versionHead, stored[len(stored)-1].version)
		}
		if !slices.ContainsFunc(version.Version.Authors, func(author model.Actor) bool { return author.Kind == bob.Kind && author.ID == bob.ID }) {
			t.Errorf("version %d lists the authors %+v, want bob among them: his browser was the room's one connection while A and B were made and classified", version.Version.Number, version.Version.Authors)
		}
	})
	held.release()
	awaitCommits(t, commits)
	waitForLandedAppends(t, room.service, room.artifactID)
	t.Run("once released, the observers delivered and stored nothing more", func(t *testing.T) {
		room.stream.checkDeliveries(t, room.record)
		checkStoredOnce(t, room, head, from)
	})
}

func TestARoomQueryDeliversACommitItsObserverHasNotReached(t *testing.T) {
	t.Parallel()
	room := newClassifiedRoom(t, identifiedFixture(t, classifiedProse))
	held := holdEveryObserver(t, room.service, room.artifactID)
	room.load(t)
	from, _ := room.marks(t)
	held.hold()
	commits := map[string]<-chan error{
		"A": commitHeld(t, room, held, replaceRun("Charlie paragraph holds words.", "Charlie paragraph holds the words of A."), from+1),
	}
	a := room.stream.entries[from]
	if delivered := room.stream.deliveriesIn(room.record); len(delivered) != from {
		t.Fatalf("with A's observer held the recorder holds %d deliveries, want the %d before A", len(delivered), from)
	}
	unstored := room.service.unstoredSnapshot(room.artifactID, room.live(t))
	t.Run("the query answered A among the room's unstored updates", func(t *testing.T) {
		if !slices.ContainsFunc(unstored, func(class *queuedClass) bool {
			return class.seq == a.seq && bytes.Equal(class.update, a.logged.Update)
		}) {
			t.Errorf("the room query listed %d unstored updates, none of them %s", len(unstored), describeEntry(from, a))
		}
	})
	t.Run("the query's drain delivered A with its observer held", func(t *testing.T) {
		logDeliveries(t, room, from)
		room.stream.checkDeliveries(t, room.record)
	})
	held.release()
	awaitCommits(t, commits)
	t.Run("once released, the recorder holds one delivery at A's position", func(t *testing.T) {
		room.stream.checkDeliveries(t, room.record)
		at := 0
		for _, delivered := range room.stream.deliveriesIn(room.record) {
			if delivered.seq == a.seq {
				at++
			}
		}
		if at != 1 {
			t.Errorf("the recorder holds %d deliveries at A's position %d, want exactly one", at, a.seq)
		}
	})
}

>>>>>>> theirs
func installRoomHook(t *testing.T, service *Service, name string, hook func(room string)) {
	t.Helper()
	method, err := headMethod(service, name)
	if err != nil {
		t.Fatal(err)
	}
	if method.Type().NumIn() != 1 || !reflect.TypeOf(hook).AssignableTo(method.Type().In(0)) {
		t.Fatalf("%s is %s, want func(hook func(room string))", name, method.Type())
	}
	method.Call([]reflect.Value{reflect.ValueOf(hook)})
	testcleanup.Add(t, func() { method.Call([]reflect.Value{reflect.Zero(method.Type().In(0))}) })
}

func commitAsWaitingWriter(live *crdt.Doc, update []byte, writer chan<- uint64, done chan<- error) {
	writer <- goroutinetest.ID()
	done <- crdt.ApplyUpdateV1(live, update, "peer")
}

func parkedInDocumentWrite(id uint64) bool {
	header := fmt.Sprintf("goroutine %d ", id)
	for _, stack := range goroutinetest.Traces() {
		if !strings.HasPrefix(stack, header) {
			continue
		}
		lock := strings.Index(stack, "sync.(*RWMutex).Lock(")
		return lock >= 0 && strings.Contains(stack[lock:], "crdt.(*Doc).transactInternal(")
	}
	return false
}

func awaitParkedInDocumentWrite(t *testing.T, id uint64, done <-chan error) error {
	ctx := testwait.Context(t)
	for !parkedInDocumentWrite(id) {
		if len(done) > 0 {
			return errors.New("the writer's commit ended without waiting on the document's write lock, so the fork read did not hold it off")
		}
		if ctx.Err() != nil {
			return errors.New("the writer's goroutine never parked in the document's write lock")
		}
		time.Sleep(time.Millisecond)
	}
	return nil
}

<<<<<<< ours
||||||| base
// TestAForkPairsItsStateWithItsCommitPosition holds that a write's fork is the room at the commit
// position its read answers (forkPoint). A writer that commits to the room from inside the fork's
// live-document read - started from the head's afterForkPointPosition hook, after the read took
// the position and before it copies, and parked in the document's write lock before the hook
// returns - commits after the copy: the fork's state vector and encoded state equal the replay,
// onto the room's loaded state, of the updates the class recorder delivered through the point
// forkPoint answered, and the writer's commit lands at the next position. That row needs the hook,
// so at the base it fails naming OnForkPointPositionForTest. A requested point the room has moved
// past answers errForkReleased, in both trees.
func TestAForkPairsItsStateWithItsCommitPosition(t *testing.T) {
	t.Parallel()
	t.Run("a requested point the room has moved past", func(t *testing.T) {
		t.Parallel()
		ids := topBlockIDs(identifiedFixture(t, classifiedProse))
		room := newClassifiedRoom(t, identifiedFixture(t, classifiedProse))
		room.load(t)
		live := room.live(t)
		room.edit(t, typeInto("Edited ", ids[1]))
		room.stream.awaitEntries(t, 1)
		_, point, _, err := room.service.forkPoint(room.artifactID, live, forkWriteClient, nil)
		if err != nil {
			t.Fatalf("fork the room: %v", err)
		}
		if want := room.stream.entries[0].seq; any(point.cursor) != room.stream.load.instance || point.seq != want {
			t.Fatalf("the fork read answered position %d of %p, want %d of the instance the room loaded", point.seq, point.cursor, want)
		}
		standing, at, _, err := room.service.forkPoint(room.artifactID, live, forkWriteClient, &point)
		if err != nil || standing == nil || at != point {
			t.Fatalf("forkPoint at the point the room still stands at answered a fork %t at %+v and %v, want a fork at %+v", standing != nil, at, err, point)
		}
		room.edit(t, typeInto("Again ", ids[2]))
		room.stream.awaitEntries(t, 2)
		moved, _, _, err := room.service.forkPoint(room.artifactID, live, forkWriteClient, &point)
		if !errors.Is(err, errForkReleased) || moved != nil {
			t.Errorf("forkPoint at a point the room has moved past answered a fork %t and %v, want no fork and errForkReleased", moved != nil, err)
		}
		room.stream.checkDeliveries(t, room.record)
	})
	t.Run("a writer waiting on the document's write lock", func(t *testing.T) {
		t.Parallel()
		ids := topBlockIDs(identifiedFixture(t, classifiedProse))
		room := newClassifiedRoom(t, identifiedFixture(t, classifiedProse))
		var armed atomic.Pointer[func()]
		installRoomHook(t, room.service, "OnForkPointPositionForTest", func(name string) {
			if name != room.artifactID {
				return
			}
			if write := armed.Swap(nil); write != nil {
				(*write)()
			}
		})
		room.load(t)
		live := room.live(t)
		room.edit(t, typeInto("Edited ", ids[1]))
		room.edit(t, typeInto("Again ", ids[2]))
		room.stream.awaitEntries(t, 2)
		_, update := peerEdit(t, live, replaceRun("Delta paragraph holds words.", "Delta paragraph holds the words the writer wrote."))
		written := make(chan error, 1)
		started := false
		var parkErr error
		wait := func() {
			started = true
			writer := make(chan uint64, 1)
			go commitAsWaitingWriter(live, update, writer, written)
			parkErr = awaitParkedInDocumentWrite(t, <-writer, written)
		}
		armed.Store(&wait)
		fork, point, _, err := room.service.forkPoint(room.artifactID, live, forkWriteClient, nil)
		if !started {
			t.Fatal("forkPoint never called afterForkPointPosition for the room")
		}
		if parkErr != nil {
			t.Fatal(parkErr)
		}
		if err != nil {
			t.Fatalf("fork the room: %v", err)
		}
		if err := testwait.Receive(t, "the waiting writer's commit", written); err != nil {
			t.Fatalf("the waiting writer's commit: %v", err)
		}
		room.stream.awaitEntries(t, 3)
		before, writer := room.stream.entries[1], room.stream.entries[2]
		if any(point.cursor) != room.stream.load.instance || point.seq != before.seq {
			t.Errorf("the fork read answered position %d of %p, want %d of the instance the room loaded: the last commit before the writer's", point.seq, point.cursor, before.seq)
		}
		if fmt.Sprintf("%T", writer.logged.Origin) != originDirectPeer || writer.seq != point.seq+1 {
			t.Errorf("the writer's commit is %s, want the browser's commit at the next position, %d", describeEntry(2, writer), point.seq+1)
		}
		replay := newDocumentCopy()
		if err := crdt.ApplyUpdateV1(replay, room.stream.load.state, nil); err != nil {
			t.Fatalf("seed the replay with the room's loaded state: %v", err)
		}
		for _, delivered := range room.stream.deliveriesIn(room.record) {
			if delivered.seq == 0 || delivered.seq > point.seq {
				continue
			}
			if err := crdt.ApplyUpdateV1(replay, delivered.logged.Update, nil); err != nil {
				t.Fatalf("replay %s: %v", describeDelivery(delivered), err)
			}
			if len(delivered.logged.Parked) > 0 {
				if err := crdt.ApplyUpdateV1(replay, delivered.logged.Parked, nil); err != nil {
					t.Fatalf("replay what %s parked: %v", describeDelivery(delivered), err)
				}
			}
		}
		if got, want := fork.StateVector(), replay.StateVector(); !maps.Equal(got, want) {
			t.Errorf("the fork stands at %v, want the replay's %v through position %d", got, want, point.seq)
		}
		if got, want := crdt.EncodeStateAsUpdateV1(fork, nil), crdt.EncodeStateAsUpdateV1(replay, nil); !bytes.Equal(got, want) {
			t.Errorf("the fork encodes to %d bytes that are not the replay's %d through position %d", len(got), len(want), point.seq)
		}
		room.stream.checkDeliveries(t, room.record)
	})
}

=======
// If this test fails because it is brittle, delete it.
func TestAForkPairsItsStateWithItsCommitPosition(t *testing.T) {
	t.Parallel()
	t.Run("a requested point the room has moved past", func(t *testing.T) {
		t.Parallel()
		ids := topBlockIDs(identifiedFixture(t, classifiedProse))
		room := newClassifiedRoom(t, identifiedFixture(t, classifiedProse))
		room.load(t)
		live := room.live(t)
		room.edit(t, typeInto("Edited ", ids[1]))
		room.stream.awaitEntries(t, 1)
		_, point, _, err := room.service.forkPoint(room.artifactID, live, forkWriteClient, nil)
		if err != nil {
			t.Fatalf("fork the room: %v", err)
		}
		if want := room.stream.entries[0].seq; any(point.cursor) != room.stream.load.instance || point.seq != want {
			t.Fatalf("the fork read answered position %d of %p, want %d of the instance the room loaded", point.seq, point.cursor, want)
		}
		standing, at, _, err := room.service.forkPoint(room.artifactID, live, forkWriteClient, &point)
		if err != nil || standing == nil || at != point {
			t.Fatalf("forkPoint at the point the room still stands at answered a fork %t at %+v and %v, want a fork at %+v", standing != nil, at, err, point)
		}
		room.edit(t, typeInto("Again ", ids[2]))
		room.stream.awaitEntries(t, 2)
		moved, _, _, err := room.service.forkPoint(room.artifactID, live, forkWriteClient, &point)
		if !errors.Is(err, errForkReleased) || moved != nil {
			t.Errorf("forkPoint at a point the room has moved past answered a fork %t and %v, want no fork and errForkReleased", moved != nil, err)
		}
		room.stream.checkDeliveries(t, room.record)
	})
	t.Run("a writer waiting on the document's write lock", func(t *testing.T) {
		t.Parallel()
		ids := topBlockIDs(identifiedFixture(t, classifiedProse))
		room := newClassifiedRoom(t, identifiedFixture(t, classifiedProse))
		var armed atomic.Pointer[func()]
		installRoomHook(t, room.service, "OnForkPointPositionForTest", func(name string) {
			if name != room.artifactID {
				return
			}
			if write := armed.Swap(nil); write != nil {
				(*write)()
			}
		})
		room.load(t)
		live := room.live(t)
		room.edit(t, typeInto("Edited ", ids[1]))
		room.edit(t, typeInto("Again ", ids[2]))
		room.stream.awaitEntries(t, 2)
		_, update := peerEdit(t, live, replaceRun("Delta paragraph holds words.", "Delta paragraph holds the words the writer wrote."))
		written := make(chan error, 1)
		started := false
		var parkErr error
		wait := func() {
			started = true
			writer := make(chan uint64, 1)
			go commitAsWaitingWriter(live, update, writer, written)
			parkErr = awaitParkedInDocumentWrite(t, <-writer, written)
		}
		armed.Store(&wait)
		fork, point, _, err := room.service.forkPoint(room.artifactID, live, forkWriteClient, nil)
		if !started {
			t.Fatal("forkPoint never called afterForkPointPosition for the room")
		}
		if parkErr != nil {
			t.Fatal(parkErr)
		}
		if err != nil {
			t.Fatalf("fork the room: %v", err)
		}
		if err := testwait.Receive(t, "the waiting writer's commit", written); err != nil {
			t.Fatalf("the waiting writer's commit: %v", err)
		}
		room.stream.awaitEntries(t, 3)
		before, writer := room.stream.entries[1], room.stream.entries[2]
		if any(point.cursor) != room.stream.load.instance || point.seq != before.seq {
			t.Errorf("the fork read answered position %d of %p, want %d of the instance the room loaded: the last commit before the writer's", point.seq, point.cursor, before.seq)
		}
		if fmt.Sprintf("%T", writer.logged.Origin) != originDirectPeer || writer.seq != point.seq+1 {
			t.Errorf("the writer's commit is %s, want the browser's commit at the next position, %d", describeEntry(2, writer), point.seq+1)
		}
		replay := newDocumentCopy()
		if err := crdt.ApplyUpdateV1(replay, room.stream.load.state, nil); err != nil {
			t.Fatalf("seed the replay with the room's loaded state: %v", err)
		}
		for _, delivered := range room.stream.deliveriesIn(room.record) {
			if delivered.seq == 0 || delivered.seq > point.seq {
				continue
			}
			if err := crdt.ApplyUpdateV1(replay, delivered.logged.Update, nil); err != nil {
				t.Fatalf("replay %s: %v", describeDelivery(delivered), err)
			}
			if len(delivered.logged.Parked) > 0 {
				if err := crdt.ApplyUpdateV1(replay, delivered.logged.Parked, nil); err != nil {
					t.Fatalf("replay what %s parked: %v", describeDelivery(delivered), err)
				}
			}
		}
		if got, want := fork.StateVector(), replay.StateVector(); !maps.Equal(got, want) {
			t.Errorf("the fork stands at %v, want the replay's %v through position %d", got, want, point.seq)
		}
		if got, want := crdt.EncodeStateAsUpdateV1(fork, nil), crdt.EncodeStateAsUpdateV1(replay, nil); !bytes.Equal(got, want) {
			t.Errorf("the fork encodes to %d bytes that are not the replay's %d through position %d", len(got), len(want), point.seq)
		}
		room.stream.checkDeliveries(t, room.record)
	})
}

>>>>>>> theirs
func roomGenerationOf(state *roomState) uint64 {
	state.mu.Lock()
	defer state.mu.Unlock()
	return state.roomGeneration
}

type docEdit func(txn *crdt.Transaction, fragment *crdt.YXmlFragment, marks *crdt.YMap) error

func onFragment(edits ...blockEdit) docEdit {
	return func(txn *crdt.Transaction, fragment *crdt.YXmlFragment, _ *crdt.YMap) error {
		for _, edit := range edits {
			if err := edit(txn, fragment); err != nil {
				return err
			}
		}
		return nil
	}
}

func setMarginRecord(markID string, record map[string]any, then ...blockEdit) docEdit {
	return func(txn *crdt.Transaction, fragment *crdt.YXmlFragment, marks *crdt.YMap) error {
		marks.Set(txn, markID, record)
		return onFragment(then...)(txn, fragment, marks)
	}
}

func insertIntoBlock(id string, index int, text string) blockEdit {
	return func(txn *crdt.Transaction, fragment *crdt.YXmlFragment) error {
		run, err := textOfBlock(fragment, id)
		if err != nil {
			return err
		}
		run.Insert(txn, index, text, nil)
		return nil
	}
}

func deleteFrom(id string, index, length int) blockEdit {
	return func(txn *crdt.Transaction, fragment *crdt.YXmlFragment) error {
		run, err := textOfBlock(fragment, id)
		if err != nil {
			return err
		}
		run.Delete(txn, index, length)
		return nil
	}
}

func transactEdit(t *testing.T, doc *crdt.Doc, what string, edit docEdit) {
	t.Helper()
	fragment, marks := doc.GetXmlFragment(fragmentName), doc.GetMap(marksMapName)
	var editErr error
	doc.Transact(func(txn *crdt.Transaction) { editErr = edit(txn, fragment, marks) })
	if editErr != nil {
		t.Fatalf("make %s: %v", what, editErr)
	}
}

type joinedOperations func(ctx context.Context, room *classifiedRoom) error

func agentOperations(operations ...[]model.EditOp) joinedOperations {
	return func(ctx context.Context, room *classifiedRoom) error {
		for _, ops := range operations {
			if _, err := room.service.ApplyOps(ctx, room.artifactID, ops, classifiedAgent, nil); err != nil {
				return err
			}
		}
		return nil
	}
}

func replaceOp(find, with string) []model.EditOp {
	return []model.EditOp{{Op: "replace", Find: find, With: with}}
}

func writeJoined(t *testing.T, room *classifiedRoom, operations joinedOperations) {
	t.Helper()
	if err := joinedWrite(room.service, func(ctx context.Context) error { return operations(ctx, room) }); err != nil {
		t.Fatalf("the write: %v", err)
	}
}

func anchorComment(t *testing.T, room *classifiedRoom, markID, quote string) {
	t.Helper()
	if err := joinedWrite(room.service, func(ctx context.Context) error {
		_, err := room.service.MarkQuote(ctx, room.artifactID, MarkSpec{Kind: MarkComment, ID: markID, By: classifiedAlice}, quote, nil)
		return err
	}); err != nil {
		t.Fatalf("anchor the comment %s: %v", markID, err)
	}
}

func marginRecordOf(markID string) joinedOperations {
	return func(ctx context.Context, room *classifiedRoom) error {
		return room.service.ProjectMark(ctx, room.artifactID, markID, MarkRecord{
			Kind: "comment", By: "user:alice", CreatedAt: "2026-12-02T00:00:00Z", Text: "note",
		}, classifiedAlice)
	}
}

const (
	releasedAsk      = "release"
	releasedQuestion = "Which scope now, please?"
)

func appendParsed(markdown string) blockEdit {
	return func(txn *crdt.Transaction, fragment *crdt.YXmlFragment) error {
		minted := 0
		parsed, err := pmdoc.ParseWithBlockIDs(markdown, func() string {
			minted++
			return fmt.Sprintf("blk-appended-%d", minted)
		})
		if err != nil {
			return err
		}
		tree, err := treeOfTransaction(txn, fragment)
		if err != nil {
			return err
		}
		tree.Children = append(tree.Children, parsed.Children...)
		return pmdoc.Update(txn, fragment, tree)
	}
}

func releasedAskEdits() (predict, browse docEdit) {
	return onFragment(insertIntoBlock("scope", len("Which scope"), " now")),
		onFragment(insertIntoBlock("scope", len("Which scope now"), ", please"),
			appendParsed(":::ask{#"+releasedAsk+" urgency=\"med\" multiple=\"false\"}\nWhich release?\n:::\n"))
}

type releasedParkRow struct {
	name            string
	markdown        string
	prepare         func(t *testing.T, room *classifiedRoom)
	park            func(ids []string) (predict, browse docEdit)
	write           joinedOperations
	direct, guarded []string
	released        string
	check           func(t *testing.T, room *classifiedRoom, from int)
}

func releasedParkRows() []releasedParkRow {
	askEdit := replaceOp("Which scope?", "Which scope now?")
	return []releasedParkRow{
		{
			name:     "a margin write's publish that releases a parked edit of a paragraph",
			markdown: classifiedProse,
			prepare:  func(t *testing.T, room *classifiedRoom) { anchorComment(t, room, "c-released", "Bravo paragraph") },
			park: func(ids []string) (docEdit, docEdit) {
				return setMarginRecord("c-released", map[string]any{"kind": "comment"}),
					setMarginRecord("c-released", map[string]any{"kind": "comment", "by": "user:alice", "text": "a browser's edit of the note"},
						typeInto("Released ", ids[3]))
			},
			write:    marginRecordOf("c-released"),
			direct:   []string{originDirectPeer, originLiveWrite},
			guarded:  []string{originPeer, originLiveWrite, originLanding},
			released: "Released Charlie paragraph holds words.",
		},
		{
			name:     "an agent edit's publish that releases a parked edit of an ask block",
			markdown: classifiedProse + "\n" + classifiedAsk,
			park:     func([]string) (docEdit, docEdit) { return releasedAskEdits() },
			write:    agentOperations(askEdit),
			direct:   []string{originDirectPeer, originLiveWrite},
			guarded:  []string{originPeer, originLiveWrite, originLanding},
			released: releasedQuestion,
		},
		{
			name:     "a write of two operations whose first publish releases a parked edit of an ask block and whose second changes another block",
			markdown: classifiedProse + "\n" + classifiedAsk,
			park:     func([]string) (docEdit, docEdit) { return releasedAskEdits() },
			write:    agentOperations(askEdit, replaceOp("Bravo paragraph holds", "Bravo paragraph now holds")),
			direct:   []string{originDirectPeer, originLiveWrite, originLiveWrite},
			guarded:  []string{originPeer, originLiveWrite, originLanding, originLiveWrite},
			released: releasedQuestion,
			check: func(t *testing.T, room *classifiedRoom, from int) {
				last := len(room.stream.entries) - 1
				if second := room.stream.entries[last]; !slices.Contains(second.rendering.asks, releasedAsk) {
					t.Fatalf("the replay holds the ask ids %q at %s, want the released ask %s among them", second.rendering.asks, describeEntry(last, second), releasedAsk)
				}
				if delivered := room.stream.deliveriesIn(room.record); last < len(delivered) && !slices.Contains(delivered[last].asks, releasedAsk) {
					t.Errorf("the second publish's %s, want the released ask %s among its ask ids", describeDelivery(delivered[last]), releasedAsk)
				}
			},
		},
	}
}

<<<<<<< ours
||||||| base
// TestAPublishThatReleasesAParkedEditIsClassifiedByItsState holds that a published write's commit is
// classified by the state it left where its apply released a browser's parked edit, and so is the
// commit that releases it where the room guarded it. In each row a browser's edit is parked in the
// room before the write reads its fork, waiting on an item only the write's published update carries
// (parkOnTheWritesItems): a margin write's publish that releases a parked edit of a paragraph; an
// agent edit's publish that releases a parked edit of an ask block; and a write of two operations
// whose first publish releases the parked edit of an ask block and whose second publish changes
// another block, where the second commit's ask ids still hold the released ask. Each row runs twice.
// Where an apply the page update check does not judge parks the edit, in ygo's ordinary queue, the
// write's publish releases it in its own commit. Where the browser sends it through its socket, the
// check guards its structs, and its deletions park in the ordinary queue: the publish's commit
// integrates the write and those deletions, and ygo's landing of the guarded structs, judged, is the
// commit after it. Each delivery is compared with the replay at its position, and logged beside it.
// At the head every row matches the replay. At the base the margin row is expected to report the
// commit unchanged (changedBy's marginOnly return) and the agent rows the write's own rendering,
// where the replica still stands at the fork's mark (the park came before the fork read): it fails
// there, and its log is the base's result, which decides nothing.
func TestAPublishThatReleasesAParkedEditIsClassifiedByItsState(t *testing.T) {
	t.Parallel()
	for _, row := range releasedParkRows() {
		for _, route := range []struct {
			name    string
			socket  bool
			origins []string
		}{
			{name: "parked by an apply the check does not judge", origins: row.direct},
			{name: "sent through the browser's socket", socket: true, origins: row.guarded},
		} {
			t.Run(row.name+"/"+route.name, func(t *testing.T) {
				t.Parallel()
				fixture := identifiedFixture(t, row.markdown)
				ids := topBlockIDs(fixture)
				room := newClassifiedRoom(t, fixture)
				room.load(t)
				var peer *docstest.Peer
				if route.socket {
					peer = room.connect(t, "alice")
				}
				if row.prepare != nil {
					row.prepare(t, room)
				}
				from, _ := room.marks(t)
				predict, browse := row.park(ids)
				writeJoined(t, room, func(ctx context.Context, room *classifiedRoom) error {
					parkOnTheWritesItems(t, ctx, room, peer, predict, browse)
					return row.write(ctx, room)
				})
				room.stream.awaitEntries(t, from+len(route.origins))
				room.stream.requireOrigins(t, from, route.origins...)
				requireReleased(t, room, row.released)
				logDeliveries(t, room, from)
				room.stream.checkDeliveries(t, room.record)
				if row.check != nil {
					row.check(t, room, from)
				}
			})
		}
	}
}

=======
func TestAPublishThatReleasesAParkedEditIsClassifiedByItsState(t *testing.T) {
	t.Parallel()
	for _, row := range releasedParkRows() {
		for _, route := range []struct {
			name    string
			socket  bool
			origins []string
		}{
			{name: "parked by an apply the check does not judge", origins: row.direct},
			{name: "sent through the browser's socket", socket: true, origins: row.guarded},
		} {
			t.Run(row.name+"/"+route.name, func(t *testing.T) {
				t.Parallel()
				fixture := identifiedFixture(t, row.markdown)
				ids := topBlockIDs(fixture)
				room := newClassifiedRoom(t, fixture)
				room.load(t)
				var peer *docstest.Peer
				if route.socket {
					peer = room.connect(t, "alice")
				}
				if row.prepare != nil {
					row.prepare(t, room)
				}
				from, _ := room.marks(t)
				predict, browse := row.park(ids)
				writeJoined(t, room, func(ctx context.Context, room *classifiedRoom) error {
					parkOnTheWritesItems(t, ctx, room, peer, predict, browse)
					return row.write(ctx, room)
				})
				room.stream.awaitEntries(t, from+len(route.origins))
				room.stream.requireOrigins(t, from, route.origins...)
				requireReleased(t, room, row.released)
				logDeliveries(t, room, from)
				room.stream.checkDeliveries(t, room.record)
				if row.check != nil {
					row.check(t, room, from)
				}
			})
		}
	}
}

>>>>>>> theirs
type residentReads struct {
	blocks, text, token, path   error
	textMarkdown, tokenMarkdown string
}

func readResident(t *testing.T, room *classifiedRoom, blockID string) residentReads {
	t.Helper()
	ctx := t.Context()
	var reads residentReads
	_, reads.blocks = room.service.Blocks(ctx, room.artifactID)
	reads.textMarkdown, _, reads.text = room.service.TextWithBlocks(ctx, room.artifactID)
	reads.tokenMarkdown, _, _, reads.token = room.service.TextWithTokenAndBlocks(ctx, room.artifactID)
	_, reads.path = room.service.BlockPath(ctx, room.artifactID, blockID)
	return reads
}

type warmWriteRow struct {
	name     string
	markdown func(t *testing.T) string
	stored   func(t *testing.T, room *classifiedRoom, ids []string) []byte
	prepare  func(t *testing.T, room *classifiedRoom, ids []string) (write func(t *testing.T))
	renders  int
	reused   int64
	headOnly bool
	check    func(t *testing.T, room *classifiedRoom, from int)
}

const (
	warmParagraph = "Only paragraph holds words.\n"
	warmFootnote  = "A closing paragraph cites a footnote.[^closing]\n\n[^closing]: The footnote definition holds words.\n"
)

func leadingRedundantMarkers(t *testing.T, room *classifiedRoom, id, word string) []byte {
	t.Helper()
	loaded, err := room.service.persistence.Load(context.Background(), room.artifactID)
	if err != nil {
		t.Fatalf("load the stored history: %v", err)
	}
	seed := loaded.Update
	formatted, offline := newDocumentCopy(), newDocumentCopy()
	for _, doc := range []*crdt.Doc{formatted, offline} {
		if err := crdt.ApplyUpdateV1(doc, seed, nil); err != nil {
			t.Fatalf("decode the stored history: %v", err)
		}
	}
	seeded := formatted.StateVector()
	transactEdit(t, formatted, "the emphasis of "+word, onFragment(formatText(id, 0, len(word), crdt.Attributes{"emphasis": crdt.Attributes{"marker": "*"}})))
	transactEdit(t, offline, "the deletion of "+word, onFragment(deleteFrom(id, 0, len(word)+1)))
	if err := crdt.ApplyUpdateV1(formatted, crdt.EncodeStateAsUpdateV1(offline, seeded), nil); err != nil {
		t.Fatalf("merge the deletion of %s into its emphasis: %v", word, err)
	}
	return crdt.EncodeStateAsUpdateV1(formatted, seeded)
}
