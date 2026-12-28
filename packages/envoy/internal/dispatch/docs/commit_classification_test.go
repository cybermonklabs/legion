package docs

import (
	"bytes"
	"context"
	"errors"
	"fmt"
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

	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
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

func (s *commitStream) take(t testing.TB) {
	t.Helper()
	s.mu.Lock()
	base, updates := s.load.stream.Drain()
	s.taken += len(updates)
	s.mu.Unlock()
	if base != nil && s.replay == nil {
		s.base = bytes.Clone(base)
		s.replay = newDocumentCopy()
		if err := crdt.ApplyUpdateV1(s.replay, base, nil); err != nil {
			t.Fatalf("seed the replay with the stream's base: %v", err)
		}
		s.seeded = renderReplay(s.replay)
		s.current = s.seeded
	}
	for _, logged := range updates {
		if s.replay == nil {
			t.Fatal("the room logged a commit before its log recorded a base")
		}
		s.add(t, cloneLoggedUpdate(logged))
	}
}

func (s *commitStream) add(t testing.TB, logged crdt.LoggedUpdate) {
	t.Helper()
	number := len(s.entries) + 1
	empty := bytes.Equal(logged.Update, emptyUpdateV1)
	var before []byte
	var pending crdt.PendingStats
	if empty {
		before, pending = crdt.EncodeStateAsUpdateV1(s.replay, nil), s.replay.PendingStats()
	}
	if err := crdt.ApplyUpdateV1(s.replay, logged.Update, nil); err != nil {
		t.Errorf("apply stream entry %d's update to the replay: %v", number, err)
	}
	if len(logged.Parked) > 0 {
		if err := crdt.ApplyUpdateV1(s.replay, logged.Parked, nil); err != nil {
			t.Errorf("apply stream entry %d's parked bytes to the replay: %v", number, err)
		}
	}
	entry := streamEntry{logged: logged}
	entry.replay = empty && len(logged.Guarded) == 0 && bytes.Equal(before, crdt.EncodeStateAsUpdateV1(s.replay, nil)) && samePending(pending, s.replay.PendingStats())
	if !entry.replay || replayTakesAPosition {
		s.position++
		entry.seq = s.position
	}
	rendered := renderReplay(s.replay)
	entry.changed = rendered.markdown == nil || s.current.markdown == nil || *rendered.markdown != *s.current.markdown
	entry.rendering, s.current = rendered, rendered
	s.entries = append(s.entries, entry)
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

func (s *commitStream) delivered(t *testing.T, record *deliveryRecord) []deliveredClass {
	t.Helper()
	var mine []deliveredClass
	testwait.Until(t, "a delivery of every commit the room logged, with the room's classification of each", func() (string, bool) {
		s.take(t)
		classified := s.load.classified == nil || s.load.classified()
		mine = s.deliveriesIn(record)
		return fmt.Sprintf("%d deliveries of %d logged commits, every commit classified %t", len(mine), len(s.entries), classified),
			classified && len(mine) >= len(s.entries)
	})
	return mine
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

func (r *classifiedRoom) marks(t *testing.T) (entries, touches int) {
	t.Helper()
	r.stream.take(t)
	return len(r.stream.entries), r.touches.count()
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

func (r *classifiedRoom) landAppends(t *testing.T) {
	t.Helper()
	for _, peer := range r.peers {
		requireRoomAnswers(t, peer, "the room's answer to the browser once its updates are taken")
	}
	waitForLandedAppends(t, r.service, r.artifactID)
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

func (reads residentReads) check(t *testing.T, room *classifiedRoom) {
	t.Helper()
	for _, read := range []struct {
		name string
		err  error
	}{{"Blocks", reads.blocks}, {"TextWithBlocks", reads.text}, {"TextWithTokenAndBlocks", reads.token}, {"BlockPath", reads.path}} {
		if read.err != nil {
			t.Errorf("the resident read %s after the write: %v", read.name, read.err)
		}
	}
	room.stream.take(t)
	want := room.stream.current.markdown
	if want == nil {
		t.Fatal("the replay of the room's commits renders nothing")
	}
	if reads.text == nil && reads.textMarkdown != *want {
		t.Errorf("TextWithBlocks answered %q after the write, want the replay's %q", reads.textMarkdown, *want)
	}
	if reads.token == nil && reads.tokenMarkdown != *want {
		t.Errorf("TextWithTokenAndBlocks answered %q after the write, want the replay's %q", reads.tokenMarkdown, *want)
	}
}
