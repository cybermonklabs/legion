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
