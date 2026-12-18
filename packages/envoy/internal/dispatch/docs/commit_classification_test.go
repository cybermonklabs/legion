package docs

// The commit classification tests: every commit a live room makes is classified once, by room
// instance and commit position, as an independent whole-render replay of the room's own commits
// says. The test records each class as it is delivered (recordDeliveries, delivery_record_test.go)
// and each commit the room makes (an update log of its own on the room's document, commitStream),
// both set up by wrapping the service's load hook, so they are in place the moment each load
// returns and before ygo hands the room to anyone. The assertions that need a seam only the head
// has find it by reflection (headMethod), so this file names no identifier the base lacks and runs
// in both trees.

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"net/http/httptest"
	"path/filepath"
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

// queuedClassFlags is the class one delivery queued, as the head's queue hook reports it
// (OnClassQueuedForTest): whether it changed the content, and whether it was queued already stored.
type queuedClassFlags struct{ contentChanged, stored bool }

// deliveredClass is one delivery, copied at the moment it happened.
type deliveredClass struct {
	// instance is the room instance's *roomCursor.
	instance any
	// seq is the delivery's commit position by this tree's rule (replayTakesAPosition); 0 for the
	// delivery of a replay that takes no position.
	seq uint64
	// logged is the delivered entry: Update, Parked and Origin copied (the byte slices cloned), and
	// Note as the log held it.
	logged crdt.LoggedUpdate
	// contentChanged is the queued class's where the head queued one, and otherwise the delivery's
	// own flag (the commit note's at head, the classifier's argument at base).
	contentChanged bool
	// asks are the sorted ask block ids of the state the commit left; empty for a replay at head.
	asks []string
	// verdict is the commit's schema verdict: "inside", "outside" or "unknown".
	verdict string
	// queued is the class the delivery queued, at the head (OnClassQueuedForTest); nil at the base.
	queued *queuedClassFlags
	// note is the commit note's JSON at the head; nil at the base and for a replay.
	note []byte
}

// recordedLoad is one room instance's load as the wrapper of service.srv.OnLoadDocument saw it.
type recordedLoad struct {
	// instance is the room instance's *roomCursor.
	instance any
	// state is the room's document, encoded once the wrapped load returned.
	state []byte
	// bootstrap are the entries of an update log the wrapper opened before the wrapped load and
	// closed once it returned: the commits the load made inside itself.
	bootstrap []crdt.LoggedUpdate
	// stream is the test's own update log, opened on the document once the wrapped load returned,
	// which the test drains itself (commitStream).
	stream *crdt.UpdateLog
	// classified reports whether the room instance has classified every commit it took: no drain
	// holds its deliver and its log holds no commit (roomRendering.allClassified). A drain hands
	// each entry to the delivery hook before the room's classifier queues the entry's class
	// (roomRendering.takeEntries), so a delivery read while its drain still runs can lack the class
	// the drain is about to queue. nil where the tree's recorder records each delivery from inside
	// the classifier, as the base's does.
	classified func() bool
}

// deliveryRecord is what recordDeliveries saw, guarded by mu: each delivery in delivery order, and
// each load of the room in load order.
type deliveryRecord struct {
	mu        sync.Mutex
	delivered []deliveredClass
	loaded    []recordedLoad
}

// deliver records one delivery.
func (r *deliveryRecord) deliver(delivered deliveredClass) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.delivered = append(r.delivered, delivered)
}

// deliveries is a copy of every delivery recorded so far, in delivery order.
func (r *deliveryRecord) deliveries() []deliveredClass {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.delivered)
}

// loads is every load of the room recorded so far, in load order.
func (r *deliveryRecord) loads() []recordedLoad {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.loaded)
}

// cloneLoggedUpdate is logged with its byte slices copied, so what a recorder keeps is its own.
func cloneLoggedUpdate(logged crdt.LoggedUpdate) crdt.LoggedUpdate {
	logged.Update = bytes.Clone(logged.Update)
	logged.Parked = bytes.Clone(logged.Parked)
	logged.Guarded = bytes.Clone(logged.Guarded)
	return logged
}

// cloneLoggedUpdates is each of logged cloned (cloneLoggedUpdate).
func cloneLoggedUpdates(logged []crdt.LoggedUpdate) []crdt.LoggedUpdate {
	cloned := make([]crdt.LoggedUpdate, len(logged))
	for index, entry := range logged {
		cloned[index] = cloneLoggedUpdate(entry)
	}
	return cloned
}

// verdictName is the word the class recorder and the head's commit note give verdict.
func verdictName(verdict schemaVerdict) string {
	switch verdict {
	case verdictInsideSchema:
		return "inside"
	case verdictOutsideSchema:
		return "outside"
	}
	return "unknown"
}

// replayRendering is what a whole render of a replayed state gives: its markdown (nil where the
// state does not render), its schema verdict, and its ask block ids, sorted.
type replayRendering struct {
	markdown *string
	verdict  string
	asks     []string
}

// renderReplay renders doc whole, as a read of the document does (treeOf, documentSchemaError),
// without counting the render (countDocumentRender): a test that counts a write's renders replays
// the room beside it.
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

// samePending reports whether two documents hold the same parked structs and deletions, as
// PendingStats counts them.
func samePending(a, b crdt.PendingStats) bool {
	return a.Items == b.Items && a.DeleteRanges == b.DeleteRanges && a.ContentBytes == b.ContentBytes &&
		slices.Equal(a.MissingFor, b.MissingFor)
}

// streamEntry is one entry of a room instance's commit stream (commitStream), with what the
// replay made of it.
type streamEntry struct {
	// logged is the entry as the stream's log handed it over, its byte slices the stream's own.
	logged crdt.LoggedUpdate
	// replay says the entry commits nothing of the document's state: its update is the empty
	// update (emptyUpdateV1), it guards no struct (crdt.LoggedUpdate.Guarded), and its update and
	// parked bytes, applied to the replay, change neither the replay's encoded state nor what it
	// holds parked. ygo logs one, with no note, for a commit that changed nothing and parked only
	// delete ranges the document already held parked (crdt/live_document_test.go, "parked delete
	// without new clocks"). A commit that guards a page's structs (crdt.Doc.SetGuardedParking,
	// installPageUpdateCheck) parks something new, and ygo notes it.
	replay bool
	// seq is the entry's commit position by this tree's rule (replayTakesAPosition): the count of
	// the instance's entries since its load that take one. A replay that takes none has 0, and so
	// has the delivery of one.
	seq uint64
	// rendering is the replay's whole render after the entry, and changed whether its markdown
	// differs from the render before it. A state that does not render, before or after, counts as
	// changed, as the room counts a commit whose state it cannot render.
	rendering replayRendering
	changed   bool
}

// commitStream is the test's own record of the commits one room instance made since its load: the
// update log the class recorder opened on the room's document once its load returned
// (recordedLoad.stream), which ygo appends every logged commit to under the document's lock, in
// commit order, and which the test drains itself, so its entries are the commits the room made,
// counted apart from any delivery. It applies each entry, its update and then its parked bytes, to
// a replay of its own seeded with the stream's base, and renders the replay whole after each. It
// never applies an entry's guarded bytes: ygo restores those only through a landing of its own
// (crdt.GuardedLanding), whose commit's update carries what it landed.
type commitStream struct {
	load recordedLoad
	// mu guards taken against a commit note hook, which reads under the document's lock how many
	// entries the log has had appended (logged).
	mu    sync.Mutex
	taken int

	// base is the room's state just before the first transaction after the load (the log's base),
	// seeded the replay's whole render of base, replay the test's own copy moved through every
	// entry, and current its render after the latest.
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

// logged is how many entries the stream's log has had appended: those taken and those it still
// holds. A commit note hook calls it under the document's lock, which a committing transaction
// holds until ygo has appended its entry, so it counts every commit before the note's own and not
// that one.
func (s *commitStream) logged() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.taken + s.load.stream.Pending()
}

// take drains the stream's log and moves the replay through what it handed over, in commit order.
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

// add replays logged, the stream's next entry.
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

// awaitEntries waits until the stream holds at least n entries.
func (s *commitStream) awaitEntries(t *testing.T, n int) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the room to log %d commits since its load", n), func() (int, bool) {
		s.take(t)
		return len(s.entries), len(s.entries) >= n
	})
}

// deliveriesIn is record's deliveries to this stream's room instance, in delivery order.
func (s *commitStream) deliveriesIn(record *deliveryRecord) []deliveredClass {
	var mine []deliveredClass
	for _, delivered := range record.deliveries() {
		if delivered.instance == s.load.instance {
			mine = append(mine, delivered)
		}
	}
	return mine
}

// delivered waits until record holds a delivery to this room instance for every entry the stream
// has logged by then, and until the room says it has classified every commit it took where the
// recorder asks it (recordedLoad.classified), and answers those deliveries. Every entry is
// delivered in both trees, a replay too: the base's drain classifies every entry it takes, and the
// head hands each one, replays included, to its delivery hook. A head drain records a delivery
// before its classifier queues the delivery's class, so a count of deliveries alone is met while
// the last drain is between the two, and a read then finds that delivery with no queued class. It
// takes the stream's entries, then asks the room, then reads the deliveries: a room that answered
// yes had ended the drain of every entry taken before, so each read delivery of those entries holds
// whatever class its drain queued.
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

// describeEntry names entry for a failure.
func describeEntry(index int, entry streamEntry) string {
	return fmt.Sprintf("stream entry %d (origin %T, %d update bytes, %d parked bytes, %d guarded bytes, replay %t, position %d, changed %t, verdict %s, asks %q)",
		index+1, entry.logged.Origin, len(entry.logged.Update), len(entry.logged.Parked), len(entry.logged.Guarded), entry.replay, entry.seq,
		entry.changed, entry.rendering.verdict, entry.rendering.asks)
}

// describeDelivery names delivered for a failure.
func describeDelivery(delivered deliveredClass) string {
	return fmt.Sprintf("delivery at position %d (origin %T, %d update bytes, changed %t, verdict %s, asks %q)",
		delivered.seq, delivered.logged.Origin, len(delivered.logged.Update), delivered.contentChanged, delivered.verdict, delivered.asks)
}

// sameOrigin reports whether a and b are one origin: of one type, and equal where the type can be
// compared.
func sameOrigin(a, b any) bool {
	if reflect.TypeOf(a) != reflect.TypeOf(b) {
		return false
	}
	if a == nil || !reflect.TypeOf(a).Comparable() {
		return true
	}
	return a == b
}

// checkDeliveries holds the room instance's deliveries against its stream and the replay, by
// position and never by update bytes (a browser deletion can carry a repair's bytes): each entry
// has exactly one delivery, of that entry's commit, at its position by this tree's rule, and no
// delivery has no entry; and each delivery of a commit that takes a position has the replay's
// contentChanged, verdict and ask ids at that position, for a commit that changed the markdown and
// for one that did not. The k-th delivery is the k-th entry's: one drainer at a time takes the
// room's log, and it delivers what it took in log order.
func (s *commitStream) checkDeliveries(t *testing.T, record *deliveryRecord) {
	t.Helper()
	delivered := s.delivered(t, record)
	for index, entry := range s.entries {
		got := delivered[index]
		if !bytes.Equal(got.logged.Update, entry.logged.Update) || !bytes.Equal(got.logged.Parked, entry.logged.Parked) || !bytes.Equal(got.logged.Guarded, entry.logged.Guarded) || !sameOrigin(got.logged.Origin, entry.logged.Origin) {
			t.Errorf("delivery %d is of another commit than its stream entry: %s, want %s", index+1, describeDelivery(got), describeEntry(index, entry))
			continue
		}
		if got.seq != entry.seq {
			t.Errorf("%s was delivered at position %d, want %d", describeEntry(index, entry), got.seq, entry.seq)
		}
		if entry.replay && !replayTakesAPosition {
			continue
		}
		if got.contentChanged != entry.changed {
			t.Errorf("%s: its delivery says the markdown changed %t, the replay %t", describeEntry(index, entry), got.contentChanged, entry.changed)
		}
		if got.verdict != entry.rendering.verdict {
			t.Errorf("%s: its delivery's verdict is %s, the replay's %s", describeEntry(index, entry), got.verdict, entry.rendering.verdict)
		}
		if !slices.Equal(got.asks, entry.rendering.asks) {
			t.Errorf("%s: its delivery's ask ids are %q, the replay's %q", describeEntry(index, entry), got.asks, entry.rendering.asks)
		}
	}
	for index := len(s.entries); index < len(delivered); index++ {
		t.Errorf("%s has no stream entry", describeDelivery(delivered[index]))
	}
}

// requireOrigins checks that the stream's entries from from on are exactly as many as origins, and
// that each one's origin has the named type (fmt's %T; "<nil>" for none).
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

// entriesFrom is the stream's entries from from on whose origin has the named type.
func (s *commitStream) entriesFrom(from int, origin string) []streamEntry {
	var matched []streamEntry
	for _, entry := range s.entries[from:] {
		if fmt.Sprintf("%T", entry.logged.Origin) == origin {
			matched = append(matched, entry)
		}
	}
	return matched
}

// commitNoteJSON is the head's commit note as its JSON says it, decoded into a type of the test's
// own, so this file names no type only the head has. touched is sorted by (kind, id).
type commitNoteJSON struct {
	Seq            uint64        `json:"seq"`
	ContentChanged bool          `json:"contentChanged"`
	Asks           []string      `json:"asks"`
	Verdict        string        `json:"verdict"`
	Touched        []touchedJSON `json:"touched"`
}

// touchedJSON is one top-level block a commit touched: its block id ("" for none) and whether the
// commit changed, inserted or deleted it.
type touchedJSON struct {
	ID   string `json:"id"`
	Kind string `json:"kind"`
}

// sortTouched sorts touched by (kind, id), the note's order.
func sortTouched(touched []touchedJSON) []touchedJSON {
	sorted := slices.Clone(touched)
	slices.SortFunc(sorted, func(a, b touchedJSON) int {
		return cmp.Or(strings.Compare(a.Kind, b.Kind), strings.Compare(a.ID, b.ID))
	})
	return sorted
}

// commitNoteFields are the fields of the note's JSON, every one of which a note carries and no
// other.
var commitNoteFields = []string{"seq", "contentChanged", "asks", "verdict", "touched"}

// decodeCommitNote decodes raw as a commit note object of exactly the contract's shape, or says
// what raw is instead: the base's note is its fragment generation, a bare number.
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

// noteOf is the commit note entry carries, as json.Marshal writes its LoggedUpdate.Note.
func noteOf(entry streamEntry) (commitNoteJSON, error) {
	raw, err := json.Marshal(entry.logged.Note)
	if err != nil {
		return commitNoteJSON{}, fmt.Errorf("a note that does not marshal: %v", err)
	}
	return decodeCommitNote(raw)
}

// headMethod is service's method name, a seam only the head has, found by reflection; at the base
// it is missing, and the error names it.
func headMethod(service *Service, name string) (reflect.Value, error) {
	method := reflect.ValueOf(service).MethodByName(name)
	if !method.IsValid() {
		return method, fmt.Errorf("%s: no such method on *Service (a head-only seam)", name)
	}
	return method, nil
}

// commitNotesFor is the notes the head's CommitNotesForTest lists for artifactID's resident room,
// in commit order.
func commitNotesFor(service *Service, artifactID string) ([]commitNoteJSON, error) {
	method, err := headMethod(service, "CommitNotesForTest")
	if err != nil {
		return nil, err
	}
	var listed []json.RawMessage
	if err := json.Unmarshal(method.Call([]reflect.Value{reflect.ValueOf(artifactID)})[0].Bytes(), &listed); err != nil {
		return nil, fmt.Errorf("CommitNotesForTest answered no JSON array: %v", err)
	}
	notes := make([]commitNoteJSON, len(listed))
	for index, raw := range listed {
		if notes[index], err = decodeCommitNote(raw); err != nil {
			return nil, fmt.Errorf("CommitNotesForTest's note %d: %v", index+1, err)
		}
	}
	return notes, nil
}

// commitPositionFor is the commit position the head's CommitPositionForTest reads in one read of
// artifactID's live document.
func commitPositionFor(service *Service, artifactID string) (uint64, error) {
	method, err := headMethod(service, "CommitPositionForTest")
	if err != nil {
		return 0, err
	}
	out := method.Call([]reflect.Value{reflect.ValueOf(artifactID)})
	if failed, _ := out[1].Interface().(error); failed != nil {
		return 0, failed
	}
	return out[0].Uint(), nil
}

// noteHook is what the head's commit note hook (OnCommitNoteForTest) saw of one room's commits:
// each note's JSON as the hook was handed it, under the document's write lock, and how many
// entries the room instance's stream had logged by then.
type noteHook struct {
	// err is the seam missing, or not of the contract's signature.
	err    error
	stream atomic.Pointer[commitStream]

	mu   sync.Mutex
	seen []seenNote
}

type seenNote struct {
	note   []byte
	logged int
}

// installNoteHook sets the head's commit note hook on service for artifactID's rooms, before any
// of them loads: while it is set, the head also lists every note for CommitNotesForTest.
func installNoteHook(t testing.TB, service *Service, artifactID string) *noteHook {
	t.Helper()
	hook := &noteHook{}
	method, err := headMethod(service, "OnCommitNoteForTest")
	if err != nil {
		hook.err = err
		return hook
	}
	saw := func(room string, note []byte) {
		if room != artifactID {
			return
		}
		logged := -1
		if stream := hook.stream.Load(); stream != nil {
			logged = stream.logged()
		}
		hook.mu.Lock()
		hook.seen = append(hook.seen, seenNote{note: bytes.Clone(note), logged: logged})
		hook.mu.Unlock()
	}
	if method.Type().NumIn() != 1 || !reflect.TypeOf(saw).AssignableTo(method.Type().In(0)) {
		hook.err = fmt.Errorf("OnCommitNoteForTest is %s, want func(hook func(room string, note []byte))", method.Type())
		return hook
	}
	method.Call([]reflect.Value{reflect.ValueOf(saw)})
	testcleanup.Add(t, func() { method.Call([]reflect.Value{reflect.Zero(method.Type().In(0))}) })
	return hook
}

// seenNotes is a copy of what the hook saw, in the order it saw it.
func (h *noteHook) seenNotes() []seenNote {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.seen)
}

// checkNotes holds the head's commit notes against the stream and the replay, in subtests of their
// own: each fails at the base naming what it did not find.
func (s *commitStream) checkNotes(t *testing.T, service *Service, artifactID string, record *deliveryRecord, hook *noteHook) {
	t.Helper()
	delivered := s.delivered(t, record)
	t.Run("each commit carries its note on the stream", func(t *testing.T) {
		for index, entry := range s.entries {
			if entry.replay {
				if entry.logged.Note != nil {
					t.Errorf("%s is a replay and carries the note %v, want none", describeEntry(index, entry), entry.logged.Note)
				}
				continue
			}
			note, err := noteOf(entry)
			if err != nil {
				t.Errorf("%s carries %v", describeEntry(index, entry), err)
				continue
			}
			if note.Seq != entry.seq || note.ContentChanged != entry.changed || note.Verdict != entry.rendering.verdict || !slices.Equal(note.Asks, entry.rendering.asks) {
				t.Errorf("%s carries the note %+v, want its position, the replay's change, verdict and ask ids", describeEntry(index, entry), note)
			}
			if index < len(delivered) {
				if got, err := decodeCommitNote(delivered[index].note); err != nil || !reflect.DeepEqual(got, note) {
					t.Errorf("the delivery of %s carries %+v (%v), want its commit's note %+v", describeEntry(index, entry), got, err, note)
				}
			}
		}
	})
	t.Run("CommitNotesForTest lists each note at its position", func(t *testing.T) {
		listed, err := commitNotesFor(service, artifactID)
		if err != nil {
			t.Error(err)
			return
		}
		var want []commitNoteJSON
		for _, entry := range s.entries {
			if entry.replay {
				continue
			}
			note, err := noteOf(entry)
			if err != nil {
				t.Errorf("the stream's note to compare with: %v", err)
				return
			}
			want = append(want, note)
		}
		if !reflect.DeepEqual(listed, want) {
			t.Errorf("CommitNotesForTest lists %+v, want the stream's notes %+v", listed, want)
		}
	})
	t.Run("afterCommitNote saw each note complete under the lock", func(t *testing.T) {
		if hook.err != nil {
			t.Error(hook.err)
			return
		}
		seen := hook.seenNotes()
		next := 0
		for index, entry := range s.entries {
			if entry.replay {
				continue
			}
			if next >= len(seen) {
				t.Errorf("afterCommitNote never saw the note of %s", describeEntry(index, entry))
				continue
			}
			got, err := decodeCommitNote(seen[next].note)
			want, wantErr := noteOf(entry)
			if err != nil || wantErr != nil || !reflect.DeepEqual(got, want) {
				t.Errorf("afterCommitNote saw %+v (%v) for %s, which carries %+v (%v)", got, err, describeEntry(index, entry), want, wantErr)
			}
			if seen[next].logged != index {
				t.Errorf("afterCommitNote saw the note of %s with %d entries logged, want %d: it ran past the document's lock, once ygo had logged the commit",
					describeEntry(index, entry), seen[next].logged, index)
			}
			next++
		}
		if next < len(seen) {
			t.Errorf("afterCommitNote saw %d notes for %d logged commits: notes of no logged commit", len(seen), next)
		}
	})
	t.Run("each delivery queued the note's class", func(t *testing.T) {
		if _, err := headMethod(service, "OnClassQueuedForTest"); err != nil {
			t.Errorf("%v: no delivery's queued class was seen where it was queued", err)
			return
		}
		for index, entry := range s.entries {
			if index >= len(delivered) {
				break
			}
			queued := delivered[index].queued
			if entry.replay || bytes.Equal(entry.logged.Update, emptyUpdateV1) {
				if queued != nil {
					t.Errorf("%s queued the class %+v, want none: it commits no update the room's persistence takes", describeEntry(index, entry), *queued)
				}
				continue
			}
			if queued == nil {
				t.Errorf("%s queued no class", describeEntry(index, entry))
				continue
			}
			switch entry.logged.Origin.(type) {
			case *liveWriteOrigin, *remoteUpdateOrigin, *identityClosureOrigin:
				if !queued.stored {
					t.Errorf("%s queued its class unstored, want it queued stored: its writer stores it", describeEntry(index, entry))
				}
			default:
				if queued.stored {
					t.Errorf("%s queued its class stored, want it unstored: only the room holds it", describeEntry(index, entry))
				}
			}
			if note, err := noteOf(entry); err == nil && queued.contentChanged != note.ContentChanged {
				t.Errorf("%s queued contentChanged %t, its note says %t", describeEntry(index, entry), queued.contentChanged, note.ContentChanged)
			}
		}
	})
}

// touchWatch records, for each transaction of a room's document, what noteChangedTypes - kept with
// its base signature in both trees - records over it: the top-level blocks it changed, or that it
// is to be rendered whole. Transactions that touched nothing of the fragment are left out.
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

// touchExpect is a touchRecord as a row expects it: the block ids it records, sorted, or whole.
type touchExpect struct {
	blocks []string
	whole  bool
}

// watchTouches registers the watch on live, outside any transaction.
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

// check holds the records from from on against want, once as many are recorded, reading each
// block's id in one read of the live document.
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

// classifiedRoom is one row's room: a service holding its rooms resident, whose settlement waits an
// hour, with the class recorder and the head's note hook set before the room loads, and once it
// has loaded the room instance's stream and its touch watch. peers are the browsers connected to
// it (connect), in the order they connected.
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

// identifiedFixture parses markdown with a block id from a counter of the test's own on every block
// that names none, since the head's note names the blocks a commit touched by their ids.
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

// topBlockIDs is the block id of each of tree's top-level blocks, in order.
func topBlockIDs(tree *pmdoc.Node) []string {
	ids := make([]string, len(tree.Children))
	for index, child := range tree.Children {
		ids[index] = child.ID()
	}
	return ids
}

// storeFixture stores fixture as artifactID's whole stored history, one update, as a new
// document's seed is stored.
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

// load loads the room from the store and attaches to it.
func (r *classifiedRoom) load(t *testing.T) {
	t.Helper()
	if err := r.service.warmLiveDocument(context.Background(), r.artifactID); err != nil {
		t.Fatalf("load the room: %v", err)
	}
	r.attach(t)
}

// attach takes the stream of the room instance that loaded last and watches its transactions.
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

// live is the room's resident document.
func (r *classifiedRoom) live(t *testing.T) *crdt.Doc {
	t.Helper()
	live := r.service.srv.GetDoc(r.artifactID)
	if live == nil {
		t.Fatal("the room is not resident although its service holds its rooms")
	}
	return live
}

// marks is where the row's own commits start: the stream's entries and the touch watch's records
// so far.
func (r *classifiedRoom) marks(t *testing.T) (entries, touches int) {
	t.Helper()
	r.stream.take(t)
	return len(r.stream.entries), r.touches.count()
}

// blockEdit is one change of the test's own, made inside a transaction: the room's
// (classifiedRoom.edit) or a browser's (typeAsPeer). It finds what it changes inside the
// transaction, which holds the document's lock.
type blockEdit func(txn *crdt.Transaction, fragment *crdt.YXmlFragment) error

// apply makes edit in the room through Server.Apply, in one transaction of the room's.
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

// edit is apply, failing the test on an error.
func (r *classifiedRoom) edit(t *testing.T, edit blockEdit) {
	t.Helper()
	if err := r.apply(edit); err != nil {
		t.Fatalf("edit the room: %v", err)
	}
}

// connect connects login's browser to the room through the document websocket, and waits until it
// holds the room's document.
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

// landAppends returns once every append of the room's updates has landed: what each connected
// browser sent has been taken whole, its parked bytes stored on its own read loop
// (onPeerUpdate, storeParked) - the room answers a connection's messages in order
// (requireRoomAnswers) - and every update the room counted is durable (waitForLandedAppends),
// which asks a lingering append to go at once. An append raises the stored head as it commits
// and takes that version into the room instance's cursor only after (appendRoomTx), and a read
// between the two answers the stored document merged with the room's updates
// (heldDocument, storedWithUpdates) and renders it; and the room's own append of a browser's
// update stores the update's class, which a live write's shadow measures then (storedClasses),
// either at once or, where it read its batch before a publish queued its suppression slot,
// roomAppendLinger of real time later (roomBatchThrough). Both land at a moment the scheduler
// picks, so a reader that counts renders waits for them first.
func (r *classifiedRoom) landAppends(t *testing.T) {
	t.Helper()
	for _, peer := range r.peers {
		requireRoomAnswers(t, peer, "the room's answer to the browser once its updates are taken")
	}
	waitForLandedAppends(t, r.service, r.artifactID)
}

// typeAsPeer sends the room edit as peer's keystroke, made in one transaction of peer's document.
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

// sendRaw sends the room update as peer's, exactly those bytes.
func sendRaw(t *testing.T, peer *docstest.Peer, update []byte) {
	t.Helper()
	if err := peer.Write(ygsync.EncodeUpdate(update)); err != nil {
		t.Fatalf("send the browser's update: %v", err)
	}
}

// elementOfBlock is fragment's top-level element whose block id is id, and its index.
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

// textOfBlock is the first text node of the top-level block id names.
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

// childCount is how many children fragment holds.
func childCount(fragment *crdt.YXmlFragment) int {
	count := 0
	fragment.EachChild(func(int, crdt.XMLNode) bool {
		count++
		return true
	})
	return count
}

// typeInto types text at the start of each of the blocks ids name.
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

// deleteBlock deletes the top-level block id names.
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

// insertParagraphIn inserts at index of fragment a paragraph with block id id holding text.
func insertParagraphIn(txn *crdt.Transaction, fragment *crdt.YXmlFragment, index int, id, text string) {
	paragraph := crdt.NewYXmlElement("paragraph")
	fragment.InsertElement(txn, index, paragraph)
	paragraph.SetAttribute(txn, pmdoc.BlockIDAttr, id)
	run := crdt.NewYXmlText()
	paragraph.InsertText(txn, 0, run)
	run.Insert(txn, 0, text, nil)
}

// insertParagraph inserts a paragraph at index.
func insertParagraph(index int, id, text string) blockEdit {
	return func(txn *crdt.Transaction, fragment *crdt.YXmlFragment) error {
		insertParagraphIn(txn, fragment, index, id, text)
		return nil
	}
}

// moveParagraphToEnd moves the paragraph id names, which holds text, to the end of the document:
// in Yjs a delete of the block and an insert of one with its id and its text.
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

// renameBlock gives the top-level block old names the id renamed.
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

// markQuote writes mark over quote, read in the transaction's tree.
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

// insertStrayText inserts a non-empty XML text directly into the fragment at index, which no
// document inside the Proof schema holds.
func insertStrayText(index int) blockEdit {
	return func(txn *crdt.Transaction, fragment *crdt.YXmlFragment) error {
		text := crdt.NewYXmlText()
		fragment.InsertText(txn, index, text)
		text.Insert(txn, 0, "A stray text.", nil)
		return nil
	}
}

// formatText formats length characters of the block id names' first text from index.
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

// parkedParagraph is a browser's two updates to a document holding live's state: predecessor, a
// paragraph with block id id appended, and waits, text typed into that paragraph, which a room
// lacking predecessor parks.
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

// queuedClassAt reports whether the room's queue holds a class at position seq of instance.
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

// classifiedRow is what one row of TestEveryCommitIntoALiveRoomIsClassifiedOnce leaves to check.
type classifiedRow struct {
	room *classifiedRoom
	// from is the first stream entry of the commits the row is about, and touchesFrom the first
	// touch record of their transactions.
	from, touchesFrom int
	// touches is what noteChangedTypes records over the row's transactions, from touchesFrom on;
	// nil leaves it unchecked.
	touches []touchExpect
	// touched is the blocks the head's note of each of the row's commits touched, by commit from
	// from on, replays left out, each taken from the test's own transaction: one list for each
	// commit that takes a note, empty for a commit that touched no top-level block. Every row
	// states it, empty for a row whose commits take no note; nil fails the row's check.
	touched [][]touchedJSON
	// both and head are the row's own assertions: those that hold in both trees, and those only
	// the head passes.
	both, head func(t *testing.T)
}

// checkBothTrees runs the row's assertions that hold in both trees.
func (row classifiedRow) checkBothTrees(t *testing.T) {
	t.Helper()
	room := row.room
	room.stream.checkDeliveries(t, room.record)
	for index, loaded := range room.record.loads() {
		if len(loaded.bootstrap) == 0 {
			t.Errorf("the bootstrap log of load %d holds no entry, want the load's decode of its stored state", index+1)
		}
		for entry, logged := range loaded.bootstrap {
			if logged.Note != nil {
				t.Errorf("bootstrap entry %d of load %d carries the note %v, want none: the room arms its note after its bootstrap", entry+1, index+1, logged.Note)
			}
		}
	}
	if row.touches != nil {
		room.touches.check(t, row.touchesFrom, row.touches)
	}
	if row.both != nil {
		row.both(t)
	}
}

// checkHeadOnly runs the row's assertions that only the head passes.
func (row classifiedRow) checkHeadOnly(t *testing.T) {
	t.Helper()
	room := row.room
	room.stream.checkNotes(t, room.service, room.artifactID, room.record, room.notes)
	t.Run("each note names the blocks its commit touched", func(t *testing.T) {
		if row.touched == nil {
			t.Error("the row names no touched blocks: want one list for each of its commits that takes a note")
			return
		}
		taken := 0
		for index, entry := range room.stream.entries[row.from:] {
			if entry.replay {
				continue
			}
			taken++
			if taken > len(row.touched) {
				t.Errorf("%s takes a note past the %d commits the row names touched blocks for", describeEntry(row.from+index, entry), len(row.touched))
				continue
			}
			want := row.touched[taken-1]
			if want == nil {
				t.Errorf("the row names no touched blocks for %s: want a list, empty where it touched none", describeEntry(row.from+index, entry))
				continue
			}
			note, err := noteOf(entry)
			if err != nil {
				t.Errorf("%s carries %v", describeEntry(row.from+index, entry), err)
				continue
			}
			if got := note.Touched; !reflect.DeepEqual(got, sortTouched(want)) {
				t.Errorf("%s: its note touched %+v, want %+v", describeEntry(row.from+index, entry), got, sortTouched(want))
			}
		}
		if taken != len(row.touched) {
			t.Errorf("the row made %d commits that take a note, want %d", taken, len(row.touched))
		}
	})
	if row.head != nil {
		row.head(t)
	}
}

// liveCommitRow is one row of TestEveryCommitIntoALiveRoomIsClassifiedOnce: its name, the functions
// of the package it exercises that commit into a room (TestEveryLiveCommitSiteHasARow), and what
// it does.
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
	// classifiedProse is the rows' document: a heading and four paragraphs.
	classifiedProse = "# Classification\n\nAlpha paragraph holds words.\n\nBravo paragraph holds words.\n\nCharlie paragraph holds words.\n\nDelta paragraph holds words.\n"
	// classifiedAsk is an ask block the rows that need one append to classifiedProse.
	classifiedAsk = ":::ask{#scope urgency=\"med\" multiple=\"false\"}\nWhich scope?\n:::\n"
	// classifiedBravo is the text of classifiedProse's third block.
	classifiedBravo = "Bravo paragraph holds words."
	// originPeer is ygo's origin for a browser's update its websocket applies (the room's peer).
	originPeer = "*websocket.peer"
	// originLiveWrite, originRemote and originRepair are a published live write's, a catch-up's
	// and an identity repair's origins, and originApply Server.Apply's.
	originLiveWrite = "*docs.liveWriteOrigin"
	originRemote    = "*docs.remoteUpdateOrigin"
	originRepair    = "*docs.identityClosureOrigin"
	originApply     = "*websocket.applyOriginSentinel"
	// originLanding is ygo's origin for its judged landing of guarded structs, a commit of its
	// own once what they waited for is in the room (crdt.GuardedLanding).
	originLanding = "*crdt.GuardedLanding"
	// directPeerOrigin is the origin a test applies an update to the room itself under, as
	// editAsPeer does: an origin the page update check does not judge (judgedOrigin), so what the
	// update waits for parks in ygo's ordinary queue, as a trusted apply's does. Its type is
	// originDirectPeer.
	directPeerOrigin = "peer"
)

// publishedWriteRows is what the rows of a published live write exercise.
var publishedWriteRows = []string{"Service.publishLiveWrite", "Service.publishLiveUpdate", "Service.applyCaptured"}

// repairRows is what every repair row exercises: applySuppressed and its applyCaptured, and the
// rewrite under it (rewriteLiveWith, which a row names beside rewriteLive where its repair writes
// through rewriteLive).
var repairRows = []string{"Service.applySuppressed", "Service.applyCaptured", "rewriteLiveWith"}

// bootstrapRow checks a room that has just loaded, from the store or from a socket admission's
// preload, then makes its first commit: the load's decode is in the bootstrap log (checkBothTrees),
// and the stream holds no entry and the recorder no delivery between the load's return and that
// commit, which is position 1 of a stream whose base is the state the load returned with.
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

// commitCallNames are the calls that commit into a document by name: the service's writers into a
// room, the rewrites under its repairs, and ygo's restore of guarded structs, whose landing commits
// what it restored once its group is complete (crdt.Doc.ApplyGuardedUpdateV1).
var commitCallNames = []string{"applyCaptured", "applySuppressed", "applyRemoteBatch", "publishLiveUpdate", "rewriteLive", "rewriteLiveWith", "ApplyGuardedUpdateV1"}

// transactionCallNames are ygo's transactions (crdt/doc.go, Transact, TransactE and the
// TransactContext forms).
var transactionCallNames = []string{"Transact", "TransactE", "TransactContext", "TransactContextE"}

// nonRoomCommitSites are the functions of the package whose commit calls commit into a document
// that is no room's, with the document and where it comes from. A function named here that the
// tree lacks is no failure: the production commits change the list.
var nonRoomCommitSites = map[string]string{
	"storedHistoryHolds":         "a document of the stored history it folds",
	"stateTree":                  "a fresh copy of a read point's encoded state",
	"refuseUndecodable":          "a fresh copy of the write's fork's encoded state",
	"Service.rebuildFork":        "the write's fork it rebuilds",
	"lostWithSharedUpdates":      "a scratch document of the write's base and the answers",
	"Service.mergedSinceRead":    "a scratch document merging the write's fork with the stored state",
	"Service.applyLiveOperation": "the write's fork",
	"Service.applyMargin":        "the margin write's fork",
	// The decisions step's three writes rewrite the fork applyDecisionsStep's applyLiveOperation
	// hands their callback; the room takes the write's publish (publishLiveWrite).
	"issueRestore.writeDecisionsDocument":         "the decisions step's write's fork (applyDecisionsStep)",
	"issueRestore.writeSpec":                      "the decisions step's write's fork (applyDecisionsStep)",
	"issueRestore.writePresentDocuments":          "the decisions step's write's fork (applyDecisionsStep)",
	"Service.ReplaceText":                         "a scratch document of the replacement",
	"Service.storedWithUpdates":                   "a stored document's decode with the room's unstored updates",
	"refuseUpdateItemCap":                         "a fresh copy of the update it checks",
	"roomShadow.applyLocked":                      "a write's shadow, a fork of the room",
	"renderedReplica.takeLocked":                  "the base's rendered replica, a copy of the room (the base tree only)",
	"renderedReplica.start":                       "the base's rendered replica, a copy of the room (the base tree only)",
	"snapshotDocument":                            "a copy of the room (the base tree only)",
	"Service.lostAtStoredHead":                    "a stored document's decode",
	"AppendRenderOnlySchemaViolationForTest":      "a fresh document whose update it appends to the store",
	"AppendStoredChangeForTest":                   "a stored document's decode, written back to the store",
	"appendSchemaInvalidUpdate":                   "a fresh document whose update it appends to the store",
	"appendTextEmbed":                             "a stored document's decode, written back to the store",
	"encodeDocumentTreeHolding":                   "a fresh document it encodes a tree from",
	"servicePersistenceAdapter.StoreUpdateStored": "a fresh copy of the update it checks",
	"restoreGuardedScratch":                       "a scratch copy of a stored history that a read materializes with its guarded part",
}

// commitNothingApplies are the functions whose Server.Apply commits nothing to the room: each
// callback leaves its transaction parameter unnamed and makes no transaction, no apply and no
// call of a writer (TestEveryLiveCommitSiteHasARow reads each).
var commitNothingApplies = []string{
	"Service.warmLiveDocument", "settlement.take", "Service.docTree", "Service.VerifyMark",
	"Service.captureLiveTextAndAuthors", "Service.closeRoomInstance", "Service.retireSettlementRoom",
}

// commitNothingTransactions are the functions whose Transact call commits nothing to the room:
// each callback is an empty function literal leaving its transaction parameter unnamed.
var commitNothingTransactions = []string{
	"roomRendering.dropLogBase",
}

// commitSite is one call that can commit into a document: which call, in which function, where.
type commitSite struct {
	call     string
	function string
	position string
	expr     *ast.CallExpr
}

// commitCallOf names call when it is one that can commit into a document, and is "" otherwise.
func commitCallOf(call *ast.CallExpr) string {
	switch fun := call.Fun.(type) {
	case *ast.Ident:
		if slices.Contains(commitCallNames, fun.Name) {
			return fun.Name
		}
	case *ast.SelectorExpr:
		name := fun.Sel.Name
		if inner, ok := fun.X.(*ast.SelectorExpr); ok && name == "Apply" && inner.Sel.Name == "srv" {
			return "srv.Apply"
		}
		if pkg, ok := fun.X.(*ast.Ident); ok && pkg.Name == "crdt" && strings.HasPrefix(name, "ApplyUpdate") {
			return "crdt." + name
		}
		if slices.Contains(commitCallNames, name) || slices.Contains(transactionCallNames, name) {
			return name
		}
	}
	return ""
}

// calledName is the name call calls: a function's, or a method's.
func calledName(call *ast.CallExpr) string {
	switch fun := call.Fun.(type) {
	case *ast.Ident:
		return fun.Name
	case *ast.SelectorExpr:
		return fun.Sel.Name
	}
	return ""
}

// declName is decl's name as the lists name it: Receiver.Method for a method, the bare name for a
// function.
func declName(decl *ast.FuncDecl) string {
	if decl.Recv == nil || len(decl.Recv.List) == 0 {
		return decl.Name.Name
	}
	receiver := decl.Recv.List[0].Type
	for {
		switch typed := receiver.(type) {
		case *ast.StarExpr:
			receiver = typed.X
			continue
		case *ast.IndexExpr:
			receiver = typed.X
			continue
		case *ast.IndexListExpr:
			receiver = typed.X
			continue
		case *ast.Ident:
			return typed.Name + "." + decl.Name.Name
		}
		return decl.Name.Name
	}
}

// liveCommitSites parses the package's non-test files in dir, its test-hook files among them, and
// lists each call that can commit into a document, by enclosing function.
func liveCommitSites(t *testing.T, dir string) []commitSite {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(dir, "*.go"))
	if err != nil {
		t.Fatalf("list the package's files: %v", err)
	}
	files := token.NewFileSet()
	var sites []commitSite
	for _, path := range paths {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(files, path, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatalf("parse %s: %v", path, err)
		}
		if file.Name.Name != "docs" {
			continue
		}
		for _, decl := range file.Decls {
			function := "package scope"
			if funcDecl, ok := decl.(*ast.FuncDecl); ok {
				function = declName(funcDecl)
			}
			ast.Inspect(decl, func(node ast.Node) bool {
				call, ok := node.(*ast.CallExpr)
				if !ok {
					return true
				}
				if name := commitCallOf(call); name != "" {
					position := files.Position(call.Pos())
					sites = append(sites, commitSite{call: name, function: function, position: fmt.Sprintf("%s:%d", filepath.Base(position.Filename), position.Line), expr: call})
				}
				return true
			})
		}
	}
	return sites
}

// applyCallbackWrites says why site's Server.Apply callback may commit into the room, or "" when it
// commits nothing: its transaction parameter unnamed, and no transaction, apply or writer called
// in its body.
func applyCallbackWrites(site commitSite, writers []string) string {
	if len(site.expr.Args) < 3 {
		return "its callback is no argument the test can read"
	}
	callback, ok := site.expr.Args[2].(*ast.FuncLit)
	if !ok {
		return "its callback is no function literal the test can read"
	}
	var names []string
	for _, field := range callback.Type.Params.List {
		if len(field.Names) == 0 {
			names = append(names, "")
		}
		for _, name := range field.Names {
			names = append(names, name.Name)
		}
	}
	if len(names) > 1 && names[1] != "" && names[1] != "_" {
		return fmt.Sprintf("its callback names its transaction parameter %q", names[1])
	}
	reason := ""
	ast.Inspect(callback.Body, func(node ast.Node) bool {
		call, ok := node.(*ast.CallExpr)
		if !ok || reason != "" {
			return reason == ""
		}
		if name := commitCallOf(call); name != "" {
			reason = "its callback calls " + name
		} else if name := calledName(call); slices.Contains(writers, name) {
			reason = "its callback calls the writer " + name
		}
		return reason == ""
	})
	return reason
}

// emptyTransactionWrites says why site's Transact callback may commit into the room, or "" when it
// is an empty function literal whose transaction parameter is unnamed.
func emptyTransactionWrites(site commitSite) string {
	if len(site.expr.Args) < 1 {
		return "its callback is no argument the test can read"
	}
	callback, ok := site.expr.Args[0].(*ast.FuncLit)
	if !ok {
		return "its callback is no function literal the test can read"
	}
	for _, field := range callback.Type.Params.List {
		for _, name := range field.Names {
			if name.Name != "" && name.Name != "_" {
				return fmt.Sprintf("its callback names its transaction parameter %q", name.Name)
			}
		}
	}
	if callback.Body != nil && len(callback.Body.List) > 0 {
		return "its callback body is not empty"
	}
	return ""
}

// The read point, fork and publish tests: what a read point delivers itself (atPoint, readPoint,
// forkPoint, treePoint, and the room query's drain), and which state a published write's commit is
// classified by. Each holds the room's deliveries against the room's own update log and its replay
// (commitStream.checkDeliveries), as TestEveryCommitIntoALiveRoomIsClassifiedOnce does, and finds
// each seam only the head has by reflection (headMethod).

// originDirectPeer is the origin of a browser's update a test applies to the room itself, as
// editAsPeer and holdPeerEdit apply it: the string "peer".
const originDirectPeer = "string"

// heldObservers holds every update observer of one room at beforeObserveUpdate while it holds
// (hold): each one that reaches the hook says so on arrived and waits there until release. ygo runs
// a commit's update observers on the goroutine that committed, once the commit has released the
// document, so a held observer holds that goroutine alone, and nothing has drained the room's log
// for its commit.
type heldObservers struct {
	holding atomic.Bool
	arrived chan struct{}
	proceed chan struct{}
	release func()
}

// holdEveryObserver sets service's beforeObserveUpdate for artifactID's rooms. It is called before
// the room loads, so the hook is set before any observer reads it; it holds nothing until hold, and
// releases every held observer when the test ends, before the service's shutdown.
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

// hold holds every observer that reaches the hook from now on, until release.
func (h *heldObservers) hold() { h.holding.Store(true) }

// commitAsPeer applies update to live as a browser's update reaches the room (editAsPeer), on a
// goroutine of its own, and answers the channel the apply's result comes on.
func commitAsPeer(live *crdt.Doc, update []byte) <-chan error {
	done := make(chan error, 1)
	go func() { done <- crdt.ApplyUpdateV1(live, update, "peer") }()
	return done
}

// commitHeld makes edit as a browser's update to the room (commitAsPeer) while held holds the
// room's observers, and returns once the room has logged entries commits since its load and the
// commit's observer is held. done is the commit's result, which comes once held is released.
func commitHeld(t *testing.T, room *classifiedRoom, held *heldObservers, edit func(*pmdoc.Node) *pmdoc.Node, entries int) (done <-chan error) {
	t.Helper()
	live := room.live(t)
	_, update := peerEdit(t, live, edit)
	done = commitAsPeer(live, update)
	testwait.Receive(t, fmt.Sprintf("commit %d's update observer to reach beforeObserveUpdate", entries), held.arrived)
	room.stream.awaitEntries(t, entries)
	return done
}

// awaitCommits waits for each held commit's apply to return, failing the test on its error.
func awaitCommits(t *testing.T, commits map[string]<-chan error) {
	t.Helper()
	for _, name := range slices.Sorted(maps.Keys(commits)) {
		if err := testwait.Receive(t, "commit "+name+"'s apply to return", commits[name]); err != nil {
			t.Fatalf("commit %s: %v", name, err)
		}
	}
}

// checkStoredOnce holds the document's stored rows after version head (storedHead) as the room's
// commits from stream entry from on: each stored once, in commit order, as a content change.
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

// installRoomHook sets the head's room hook whose setter is name, of the contract's signature
// func(hook func(room string)), to hook, and clears it when the test ends. At the base the setter
// does not exist, and the test fails naming it: nothing that needs the hook can run without it.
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

// commitAsWaitingWriter applies update to live as a browser's commit, publishing its own goroutine
// id on writer first (parkedInDocumentWrite finds it by that id) and its result on done.
func commitAsWaitingWriter(live *crdt.Doc, update []byte, writer chan<- uint64, done chan<- error) {
	writer <- goroutinetest.ID()
	done <- crdt.ApplyUpdateV1(live, update, "peer")
}

// parkedInDocumentWrite reports whether the goroutine with this id waits for a document's write
// lock: its stack shows sync.(*RWMutex).Lock called under ygo's transactInternal, which takes the
// document's lock for every transaction. It picks that one goroutine's stack out of the dump of
// every goroutine (goroutinetest.Traces) by its id, rather than any goroutine running a named
// function, so a test that drives this interleave says nothing about a test beside it doing the
// same.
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

// awaitParkedInDocumentWrite waits until the goroutine with this id waits for a document's write
// lock (parkedInDocumentWrite), where done receives that goroutine's commit result
// (commitAsWaitingWriter). It answers an error at once if the commit ends first - a commit that
// takes no write lock, or one the caller's read does not hold off - and at the test's deadline
// (testwait.Context) if neither happens. done must hold that one result without blocking (a
// buffer of one), since it is read only by its length here. Its caller is a fork read's hook,
// which holds the document's read lock, so it fails nothing itself and leaves the verdict to its
// test.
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

// roomGenerationOf is state's room generation, which every arming of the room's settlement moves
// (scheduleSettleAfterLocked).
func roomGenerationOf(state *roomState) uint64 {
	state.mu.Lock()
	defer state.mu.Unlock()
	return state.roomGeneration
}

// docEdit is one change of the test's own to a document of its own, made inside one of the
// document's transactions, on its fragment or its marks map, both taken before the transaction
// (GetXmlFragment and GetMap take the document's lock).
type docEdit func(txn *crdt.Transaction, fragment *crdt.YXmlFragment, marks *crdt.YMap) error

// onFragment is edits, made one after the other on the fragment.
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

// setMarginRecord sets markID's margin record in the marks map, as a margin write (applyMargin) or
// a browser sets one, and then makes then on the fragment.
func setMarginRecord(markID string, record map[string]any, then ...blockEdit) docEdit {
	return func(txn *crdt.Transaction, fragment *crdt.YXmlFragment, marks *crdt.YMap) error {
		marks.Set(txn, markID, record)
		return onFragment(then...)(txn, fragment, marks)
	}
}

// insertIntoBlock inserts text at index of the first text of the top-level block id names.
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

// deleteFrom deletes length characters of the first text of the top-level block id names, from
// index.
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

// transactEdit makes edit in one transaction of doc, failing the test on its error.
func transactEdit(t *testing.T, doc *crdt.Doc, what string, edit docEdit) {
	t.Helper()
	fragment, marks := doc.GetXmlFragment(fragmentName), doc.GetMap(marksMapName)
	var editErr error
	doc.Transact(func(txn *crdt.Transaction) { editErr = edit(txn, fragment, marks) })
	if editErr != nil {
		t.Fatalf("make %s: %v", what, editErr)
	}
}

// parkOnTheWritesItems parks in the room a browser's update that waits on what the joined
// transaction's write to the room's document is to make, before that write's first operation reads
// its fork (forkLive). It opens the write (JoinWrite), whose client id each of its operations
// authors its items under (openLiveWrite, warmFork); makes on scratch - the room's state decoded as
// that client, as a fork's decode is built (buildFork) - what the write's operations will make
// (predict), whose items are the write's own, of the same ids, since an operation's change is the
// same on the same state; and makes the browser's edit (browse) on a copy holding scratch. The
// update carries what browse made alone, and the room parks all of it: a struct that waits on the
// write's items and every later struct of the browser's, since a client's structs integrate in
// clock order, and a deletion of the write's items. Sent through peer, the page update check judges
// the update, so the room guards its structs (crdt.LoggedUpdate.Guarded) and parks its deletions in
// ygo's ordinary queue (installPageUpdateCheck); with peer nil, the update is applied to the room
// itself under directPeerOrigin, which the check does not judge, and all of it parks in the
// ordinary queue. It returns once the room has logged the commit that parked it.
func parkOnTheWritesItems(t *testing.T, ctx context.Context, room *classifiedRoom, peer *docstest.Peer, predict, browse docEdit) {
	t.Helper()
	if err := room.service.JoinWrite(ctx, room.artifactID); err != nil {
		t.Fatalf("open the transaction's write: %v", err)
	}
	write := joinedLiveWrite(ctx, room.artifactID)
	if write == nil {
		t.Fatal("the transaction holds no write to the document once JoinWrite returned")
	}
	scratch, err := buildFork(write.clientID, crdt.EncodeStateAsUpdateV1(room.live(t), nil))
	if err != nil {
		t.Fatalf("decode the room as the write's client: %v", err)
	}
	if scratch.ClientID() != write.clientID {
		t.Fatalf("the room decoded as the write's client %d authors as %d", write.clientID, scratch.ClientID())
	}
	transactEdit(t, scratch, "what the write is to make", predict)
	browser := newDocumentCopy()
	if err := crdt.ApplyUpdateV1(browser, crdt.EncodeStateAsUpdateV1(scratch, nil), nil); err != nil {
		t.Fatalf("give the browser what the write is to make: %v", err)
	}
	predicted := browser.StateVector()
	transactEdit(t, browser, "the browser's edit", browse)
	room.stream.take(t)
	parks := len(room.stream.entries)
	update := crdt.EncodeStateAsUpdateV1(browser, predicted)
	origin := originPeer
	if peer == nil {
		origin = originDirectPeer
		if err := crdt.ApplyUpdateV1(room.live(t), update, directPeerOrigin); err != nil {
			t.Fatalf("apply the browser's update to the room: %v", err)
		}
	} else {
		sendRaw(t, peer, update)
	}
	room.stream.awaitEntries(t, parks+1)
	parked := room.stream.entries[parks]
	// The socket's park holds its structs guarded and its deletions in the ordinary queue; the
	// direct apply's holds all of it in the ordinary queue and guards nothing.
	held := len(parked.logged.Parked) > 0 || len(parked.logged.Guarded) > 0
	if peer == nil {
		held = len(parked.logged.Parked) > 0 && len(parked.logged.Guarded) == 0
	}
	if fmt.Sprintf("%T", parked.logged.Origin) != origin || !bytes.Equal(parked.logged.Update, emptyUpdateV1) || !held {
		t.Fatalf("%s, want the browser's update parked whole, waiting on the write's items", describeEntry(parks, parked))
	}
}

// requireReleased fails the test unless the room holds nothing parked or guarded once the write
// has published and the replay of the room's commits renders released: the publish, or the guarded
// landing it let run, released the browser's edit.
func requireReleased(t *testing.T, room *classifiedRoom, released string) {
	t.Helper()
	if pending := room.live(t).PendingStats(); pending.Items != 0 || pending.Guarded != 0 || pending.DeleteRanges != 0 {
		t.Fatalf("the room parks %+v once the write has published, want nothing: the browser's edit was not released", pending)
	}
	room.stream.take(t)
	if current := room.stream.current.markdown; current == nil || !strings.Contains(*current, released) {
		t.Fatalf("the replay of the room's commits renders %s, want %q in it", describeMarkdown(current), released)
	}
}

// logDeliveries logs each of the room's commits from stream entry from on beside its delivery, so
// a run shows what its tree delivered against what the replay gave, whether or not they agree.
func logDeliveries(t *testing.T, room *classifiedRoom, from int) {
	t.Helper()
	delivered := room.stream.delivered(t, room.record)
	for index := from; index < len(room.stream.entries); index++ {
		entry := room.stream.entries[index]
		if index >= len(delivered) {
			t.Logf("the replay: %s; delivered: nothing", describeEntry(index, entry))
			continue
		}
		t.Logf("the replay: %s; delivered: %s", describeEntry(index, entry), describeDelivery(delivered[index]))
	}
}

// joinedOperations is a write's operations, made in the joined transaction ctx carries.
type joinedOperations func(ctx context.Context, room *classifiedRoom) error

// agentOperations is the agent's write of one operation for each of operations, each one ApplyOps
// call, in one transaction.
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

// replaceOp is one replace of find with with.
func replaceOp(find, with string) []model.EditOp {
	return []model.EditOp{{Op: "replace", Find: find, With: with}}
}

// writeJoined makes operations in one joined transaction, failing the test on its error.
func writeJoined(t *testing.T, room *classifiedRoom, operations joinedOperations) {
	t.Helper()
	if err := joinedWrite(room.service, func(ctx context.Context) error { return operations(ctx, room) }); err != nil {
		t.Fatalf("the write: %v", err)
	}
}

// anchorComment anchors comment markID on quote, a write of its own.
func anchorComment(t *testing.T, room *classifiedRoom, markID, quote string) {
	t.Helper()
	if err := joinedWrite(room.service, func(ctx context.Context) error {
		_, err := room.service.MarkQuote(ctx, room.artifactID, MarkSpec{Kind: MarkComment, ID: markID, By: classifiedAlice}, quote, nil)
		return err
	}); err != nil {
		t.Fatalf("anchor the comment %s: %v", markID, err)
	}
}

// marginRecordOf is markID's margin record as ProjectMark writes it, the write of its own a margin
// write is.
func marginRecordOf(markID string) joinedOperations {
	return func(ctx context.Context, room *classifiedRoom) error {
		return room.service.ProjectMark(ctx, room.artifactID, markID, MarkRecord{
			Kind: "comment", By: "user:alice", CreatedAt: "2026-12-02T00:00:00Z", Text: "note",
		}, classifiedAlice)
	}
}

const (
	// releasedAsk is the id of the ask block the browser's parked edit appends to the document.
	releasedAsk = "release"
	// releasedQuestion is classifiedAsk's question once the write's edit and the browser's released
	// edit are both in it: the write inserts " now" before its "?", and the browser ", please" after
	// the write's "w".
	releasedQuestion = "Which scope now, please?"
)

// appendParsed appends markdown's blocks to the fragment's tree, read in the transaction, each
// block that names no id given one of the test's own, and writes that tree as pmdoc.Update writes
// one: the blocks are new structs alone, with no deletion of anything the document holds.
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

// releasedAskEdits are what a write that inserts " now" into classifiedAsk's question makes, and the
// browser's edit that waits on it: a text inserted after the write's, and then an ask block of its
// own appended, releasedAsk, which the ask ids of every commit from its release on hold. The edit
// deletes nothing, since a deletion of what the room holds would land at once, parked or not.
func releasedAskEdits() (predict, browse docEdit) {
	return onFragment(insertIntoBlock("scope", len("Which scope"), " now")),
		onFragment(insertIntoBlock("scope", len("Which scope now"), ", please"),
			appendParsed(":::ask{#"+releasedAsk+" urgency=\"med\" multiple=\"false\"}\nWhich release?\n:::\n"))
}

// releasedParkRow is one row of TestAPublishThatReleasesAParkedEditIsClassifiedByItsState.
type releasedParkRow struct {
	name     string
	markdown string
	// prepare runs before the measured write.
	prepare func(t *testing.T, room *classifiedRoom)
	// park is what the write is to make and the browser's edit that waits on it
	// (parkOnTheWritesItems), for the fixture's top-level block ids.
	park func(ids []string) (predict, browse docEdit)
	// write is the write's operations, made once the browser's edit is parked.
	write joinedOperations
	// direct are the origins of the measured commits where an apply the page update check does not
	// judge parks the browser's edit in ygo's ordinary queue: the park, then the write's publishes,
	// the first of which releases it. guarded are their origins where the browser sends the edit
	// through its socket, so the room guards its structs: the park, then the write's publishes, with
	// ygo's landing of the guarded structs after the first publish, which the landing waited on.
	direct, guarded []string
	// released is a text the replay renders once a publish released the browser's edit.
	released string
	// check is the row's own assertions, of the room's commits from stream entry from on.
	check func(t *testing.T, room *classifiedRoom, from int)
}

// releasedParkRows are the rows of TestAPublishThatReleasesAParkedEditIsClassifiedByItsState.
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

// residentReads is what the four resident reads of a version answered (TestAResidentRoomRendersOncePerVersion):
// each one's error, and the markdown TextWithBlocks and TextWithTokenAndBlocks answered.
type residentReads struct {
	blocks, text, token, path   error
	textMarkdown, tokenMarkdown string
}

// readResident makes the four resident reads of the room: Blocks, TextWithBlocks,
// TextWithTokenAndBlocks, and BlockPath of blockID.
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

// check holds the reads as the replay of the room's commits: each answered, and the markdown each
// answered is the replay's whole render.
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

// warmWriteRow is one row of TestAWarmWritesPublishTakesItsRenderingOnlyOnItsForksState.
type warmWriteRow struct {
	name string
	// markdown is the row's document.
	markdown func(t *testing.T) string
	// stored, where set, is an update the row's document stores after its fixture, made on what
	// the store holds before the room loads.
	stored func(t *testing.T, room *classifiedRoom, ids []string) []byte
	// prepare readies the loaded room before the renders are counted, and answers the row's
	// write, which they count.
	prepare func(t *testing.T, room *classifiedRoom, ids []string) (write func(t *testing.T))
	// renders is the most renders the write, the wait for the room's appends after it
	// (classifiedRoom.landAppends) and the four resident reads after that make: one for each
	// operation of the write where each publish takes its rendering; and, where one takes none, the
	// note's whole render on top of the write's for each commit since the fork read, and the two
	// renders of the write's fork by its shadow for a foreign commit the shadow measures
	// (roomShadow.measure), which the room's append of that commit makes inside the wait.
	renders int
	// reused is how many of the write's publishes take their rendering (noteReused).
	reused int64
	// headOnly says the row's assertions hold at the head alone: the base takes the write's
	// rendering where the room's state is not the fork's.
	headOnly bool
	// check is the row's own assertions, of the room's commits from stream entry from on.
	check func(t *testing.T, room *classifiedRoom, from int)
}

const (
	// warmParagraph is a one-paragraph document, whose splice declines (pmdoc.Layout.Splice
	// declines a document of fewer than two blocks).
	warmParagraph = "Only paragraph holds words.\n"
	// warmFootnote is the footnote appended to proseFixture100KiB, whose definition's edit a
	// splice guard declines.
	warmFootnote = "A closing paragraph cites a footnote.[^closing]\n\n[^closing]: The footnote definition holds words.\n"
)

// leadingRedundantMarkers is an update to the room's stored state that leaves the first text of the
// block id names opening with two format markers and no text between them, word and the space
// after it gone: one copy of the stored state emphasizes the text's first word while another,
// which has not seen that, deletes it. Neither copy runs ygo's format cleanup (newDocumentCopy),
// nor does the room as it loads its stored history (bootstrapLoadedState), so the loaded room
// holds both markers; its cleanup after the next remote apply that formats that text deletes them
// (ygo's cleanupYTextFormatting cleans the markers before a text's first content), in a commit of
// its own with no origin. It is called before the room loads.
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

// warmWriteRows are the rows of TestAWarmWritesPublishTakesItsRenderingOnlyOnItsForksState.
func warmWriteRows() []warmWriteRow {
	paragraph := func(*testing.T) string { return warmParagraph }
	agentEdit := agentOperations(replaceOp("Only paragraph holds", "Only paragraph now holds"))
	// writing is a row whose write is operations alone, with nothing readied before it.
	writing := func(operations joinedOperations) func(*testing.T, *classifiedRoom, []string) func(*testing.T) {
		return func(_ *testing.T, room *classifiedRoom, _ []string) func(*testing.T) {
			return func(t *testing.T) { writeJoined(t, room, operations) }
		}
	}
	origins := func(origins ...string) func(*testing.T, *classifiedRoom, int) {
		return func(t *testing.T, room *classifiedRoom, from int) { room.stream.requireOrigins(t, from, origins...) }
	}
	// parkedPeer connects a browser that sends the room a paragraph's text before the paragraph,
	// which the room guards (installPageUpdateCheck), and then, where integrate says so, the
	// paragraph, which integrates, and after which ygo lands the guarded text in a commit of its
	// own (parkedParagraph).
	parkedPeer := func(t *testing.T, room *classifiedRoom, integrate bool) {
		t.Helper()
		peer := room.connect(t, "alice")
		waits, predecessor := parkedParagraph(t, room.live(t), "blk-parked", "A paragraph that waited.")
		room.stream.take(t)
		sent := len(room.stream.entries)
		sendRaw(t, peer, waits)
		room.stream.awaitEntries(t, sent+1)
		if integrate {
			sendRaw(t, peer, predecessor)
			room.stream.awaitEntries(t, sent+3)
			room.stream.requireOrigins(t, sent, originPeer, originPeer, originLanding)
		}
		if pending := room.live(t).PendingStats(); (pending.Items+pending.Guarded > 0) == integrate {
			t.Fatalf("the room parks %+v before the write, want the paragraph's text parked %t", pending, !integrate)
		}
	}
	// parkedOnTheWrite is a row whose write's publish meets the browser's edit browse makes of the
	// paragraph id names, parked before the write's fork read and waiting on the agent edit's own
	// items: "now " inserted into the paragraph (parkOnTheWritesItems). The browser sends it
	// through its socket where socket says so, and the room guards its structs; otherwise an
	// apply the page update check does not judge parks it in ygo's ordinary queue.
	parkedOnTheWrite := func(socket bool, browse func(id string) blockEdit) func(*testing.T, *classifiedRoom, []string) func(*testing.T) {
		return func(t *testing.T, room *classifiedRoom, ids []string) func(*testing.T) {
			var peer *docstest.Peer
			if socket {
				peer = room.connect(t, "alice")
			}
			predict := onFragment(insertIntoBlock(ids[0], len("Only paragraph "), "now "))
			return func(t *testing.T) {
				writeJoined(t, room, func(ctx context.Context, room *classifiedRoom) error {
					parkOnTheWritesItems(t, ctx, room, peer, predict, onFragment(browse(ids[0])))
					return agentEdit(ctx, room)
				})
			}
		}
	}
	return []warmWriteRow{
		{
			name:     "an agent edit of a one-paragraph document",
			markdown: paragraph, prepare: writing(agentEdit), renders: 1, reused: 1,
			check: origins(originLiveWrite),
		},
		{
			name: "an agent edit of the footnote definition of the 100 KiB prose fixture",
			markdown: func(t *testing.T) string {
				return proseFixture100KiB(t) + warmFootnote
			},
			prepare: writing(agentOperations(replaceOp("The footnote definition holds words.", "The footnote definition holds edited words."))),
			renders: 1, reused: 1,
			check: origins(originLiveWrite),
		},
		{
			name:     "a write of two operations on a one-paragraph document",
			markdown: paragraph,
			prepare:  writing(agentOperations(replaceOp("Only paragraph holds", "Only paragraph now holds"), replaceOp("holds words.", "holds more words."))),
			renders:  2, reused: 2,
			check: origins(originLiveWrite, originLiveWrite),
		},
		{
			name:     "an agent edit of a one-paragraph document in a room that parked a peer's update and integrated it before the fork read",
			markdown: paragraph,
			prepare: func(t *testing.T, room *classifiedRoom, ids []string) func(*testing.T) {
				parkedPeer(t, room, true)
				return writing(agentEdit)(t, room, ids)
			},
			renders: 1, reused: 1,
			check: origins(originLiveWrite),
		},
		{
			name:     "an agent edit of a one-paragraph document in a room that holds a peer's parked struct the publish leaves parked",
			markdown: paragraph,
			prepare: func(t *testing.T, room *classifiedRoom, ids []string) func(*testing.T) {
				parkedPeer(t, room, false)
				return writing(agentEdit)(t, room, ids)
			},
			renders: 1, reused: 1,
			check: func(t *testing.T, room *classifiedRoom, from int) {
				room.stream.requireOrigins(t, from, originLiveWrite)
				if pending := room.live(t).PendingStats(); pending.Items+pending.Guarded == 0 {
					t.Errorf("the room parks %+v after the write, want the peer's text still guarded: it waits on the peer's own paragraph", pending)
				}
			},
		},
		{
			name:     "a margin write on a one-paragraph document",
			markdown: paragraph,
			prepare: func(t *testing.T, room *classifiedRoom, ids []string) func(*testing.T) {
				anchorComment(t, room, "c-warm", "Only paragraph")
				return writing(marginRecordOf("c-warm"))(t, room, ids)
			},
			renders: 1, reused: 0,
			check: func(t *testing.T, room *classifiedRoom, from int) {
				room.stream.requireOrigins(t, from, originLiveWrite)
				if margin := room.stream.entries[from]; margin.changed {
					t.Errorf("the margin write's %s changed the markdown, want it unchanged", describeEntry(from, margin))
				}
			},
		},
		{
			name:     "a browser keystroke between the write's fork read and its publish",
			markdown: paragraph,
			prepare: func(_ *testing.T, room *classifiedRoom, _ []string) func(*testing.T) {
				return func(t *testing.T) {
					// The keystroke lands once the write has committed and before its publish, as
					// TestStoredOrderEditBetweenCommitAndPublishIntoADeletedParagraph places it.
					room.service.afterLiveCommit = onFirst(room.artifactID, func() {
						editAsPeer(t, room.service, room.artifactID, replaceRun("words.", "words, typed."))
					})
					defer func() { room.service.afterLiveCommit = nil }()
					writeJoined(t, room, agentEdit)
				}
			},
			// The write's render; the two renders of the write's fork by its shadow, which
			// measures the keystroke's class there, before it and after it, as the room's append
			// stores the keystroke inside the wait (roomShadow.measure, classifiedRoom.landAppends);
			// and the whole renders of the keystroke's commit and of the publish after it.
			renders: 5, reused: 0,
			check: origins(originDirectPeer, originLiveWrite),
		},
		{
			name:     "a write of two operations whose first publish is followed by ygo's format cleanup commit",
			markdown: paragraph,
			stored: func(t *testing.T, room *classifiedRoom, ids []string) []byte {
				return leadingRedundantMarkers(t, room, ids[0], "Only")
			},
			// The first operation emphasizes a word, so the room's apply of its publish formats
			// the paragraph's text, and ygo's cleanup deletes the redundant markers it opens with.
			prepare: writing(agentOperations(replaceOp("holds words.", "holds *words*."), replaceOp("paragraph holds", "paragraph now holds"))),
			// The write's two renders; the two renders of the write's fork by its shadow, which
			// measures the cleanup commit's class there, before it and after it, as the room's
			// append stores that commit inside the wait (roomShadow.measure,
			// classifiedRoom.landAppends); and the whole renders of the cleanup commit and of the
			// second publish after it.
			renders: 6, reused: 1,
			check: origins(originLiveWrite, "<nil>", originLiveWrite),
		},
		{
			name:     "an agent edit of a one-paragraph document whose publish releases a struct an unjudged apply parked on the write's own item",
			markdown: paragraph,
			prepare: parkedOnTheWrite(false, func(id string) blockEdit {
				return insertIntoBlock(id, len("Only paragraph now "), "really ")
			}),
			// The write's render, and the note's whole render of the state its publish left.
			renders: 2, reused: 0, headOnly: true,
			check: func(t *testing.T, room *classifiedRoom, from int) {
				room.stream.requireOrigins(t, from, originDirectPeer, originLiveWrite)
				requireReleased(t, room, "Only paragraph now really holds words.")
			},
		},
		{
			name:     "an agent edit of a one-paragraph document whose publish lets ygo land a browser's struct the room guarded on the write's own item",
			markdown: paragraph,
			prepare: parkedOnTheWrite(true, func(id string) blockEdit {
				return insertIntoBlock(id, len("Only paragraph now "), "really ")
			}),
			// The publish leaves the guarded struct out of the room's state, which is the fork's,
			// so it takes the write's rendering; the write's render, and the note's render of the
			// landing's commit after the publish.
			renders: 2, reused: 1, headOnly: true,
			check: func(t *testing.T, room *classifiedRoom, from int) {
				room.stream.requireOrigins(t, from, originPeer, originLiveWrite, originLanding)
				requireReleased(t, room, "Only paragraph now really holds words.")
			},
		},
		{
			name:     "an agent edit of a one-paragraph document in a room that holds a parked delete range of the write's own items at the fork read",
			markdown: paragraph,
			prepare: parkedOnTheWrite(true, func(id string) blockEdit {
				return deleteFrom(id, len("Only paragraph "), len("now "))
			}),
			// The write's render, and the note's whole render of the state its publish left.
			renders: 2, reused: 0, headOnly: true,
			check: func(t *testing.T, room *classifiedRoom, from int) {
				room.stream.requireOrigins(t, from, originPeer, originLiveWrite)
				// The publish integrates the write's items, and the parked deletion of them with
				// them, so its commit leaves the markdown as it was.
				requireReleased(t, room, "Only paragraph holds words.")
				if publish := room.stream.entries[len(room.stream.entries)-1]; publish.changed {
					t.Errorf("the publish's %s changed the markdown, want it unchanged: the parked deletion took what it inserted", describeEntry(len(room.stream.entries)-1, publish))
				}
			},
		},
	}
}
