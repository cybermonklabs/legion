package docs

// The commit classification tests of dispatch://INFRA-7452 (its plan, sections 3 and 10): every
// commit a live room makes is classified once, by room instance and commit position, as an
// independent whole-render replay of the room's own commits says. The test records each class as
// it is delivered (recordDeliveries, delivery_record_test.go) and each commit the room makes (an
// update log of its own on the room's document, commitStream), both set up by wrapping the
// service's load hook, so they are in place the moment each load returns and before ygo hands
// the room to anyone. The assertions that need a seam only the head has find it by reflection
// (headMethod), so this file names no identifier the base lacks and runs in both trees.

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
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// cloneLoggedUpdate is logged with its byte slices copied, so what a recorder keeps is its own.
func cloneLoggedUpdate(logged crdt.LoggedUpdate) crdt.LoggedUpdate {
	logged.Update = bytes.Clone(logged.Update)
	logged.Parked = bytes.Clone(logged.Parked)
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
	// update (emptyUpdateV1), and its update and parked bytes, applied to the replay, change
	// neither the replay's encoded state nor what it holds parked. ygo logs one, with no note,
	// for a commit that changed nothing and parked only delete ranges the document already held
	// parked (crdt/live_document_test.go, "parked delete without new clocks").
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
// a replay of its own seeded with the stream's base, and renders the replay whole after each.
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
	entry.replay = empty && bytes.Equal(before, crdt.EncodeStateAsUpdateV1(s.replay, nil)) && samePending(pending, s.replay.PendingStats())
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
// has logged by then, and answers those deliveries. Every entry is delivered in both trees, a
// replay too: the base's drain classifies every entry it takes, and the head hands each one,
// replays included, to its delivery hook.
func (s *commitStream) delivered(t *testing.T, record *deliveryRecord) []deliveredClass {
	t.Helper()
	var mine []deliveredClass
	testwait.Until(t, "a delivery of every commit the room logged", func() (string, bool) {
		s.take(t)
		mine = s.deliveriesIn(record)
		return fmt.Sprintf("%d deliveries of %d logged commits", len(mine), len(s.entries)), len(mine) >= len(s.entries)
	})
	return mine
}

// describeEntry names entry for a failure.
func describeEntry(index int, entry streamEntry) string {
	return fmt.Sprintf("stream entry %d (origin %T, %d update bytes, %d parked bytes, replay %t, position %d, changed %t, verdict %s, asks %q)",
		index+1, entry.logged.Origin, len(entry.logged.Update), len(entry.logged.Parked), entry.replay, entry.seq,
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
	if len(delivered) != len(s.entries) {
		t.Errorf("the room delivered %d classes for %d logged commits, want one for each", len(delivered), len(s.entries))
	}
	for index, entry := range s.entries {
		if index >= len(delivered) {
			t.Errorf("%s has no delivery", describeEntry(index, entry))
			continue
		}
		got := delivered[index]
		if !bytes.Equal(got.logged.Update, entry.logged.Update) || !bytes.Equal(got.logged.Parked, entry.logged.Parked) || !sameOrigin(got.logged.Origin, entry.logged.Origin) {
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

// commitNoteJSON is the head's commit note as its JSON says it (local://infra7452-contract.md,
// "The note's JSON"), decoded into a type of the test's own, so this file names no type only the
// head has. touched is sorted by (kind, id).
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
	delivered := s.deliveriesIn(record)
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
// has loaded the room instance's stream and its touch watch.
type classifiedRoom struct {
	service    *Service
	database   *store.Store
	artifactID string
	record     *deliveryRecord
	notes      *noteHook
	stream     *commitStream
	touches    *touchWatch
	server     *httptest.Server
}

// newClassifiedRoom is a room of fixture on a database and a service of its own. No room holds it
// yet.
func newClassifiedRoom(t *testing.T, fixture *pmdoc.Node) *classifiedRoom {
	t.Helper()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "# First")
	service := newTestServiceOn(t, database)
	return newClassifiedRoomOn(t, service, database, artifactID, fixture)
}

// newClassifiedRoomOn is newClassifiedRoom on service, which no room of artifactID has loaded.
func newClassifiedRoomOn(t *testing.T, service *Service, database *store.Store, artifactID string, fixture *pmdoc.Node) *classifiedRoom {
	t.Helper()
	service.settle = time.Hour
	holdRoomsResident(t, service)
	storeFixture(t, database, artifactID, fixture)
	return &classifiedRoom{
		service: service, database: database, artifactID: artifactID,
		record: recordDeliveries(t, service, artifactID),
		notes:  installNoteHook(t, service, artifactID),
	}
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
		ids[index], _ = child.Attrs[pmdoc.BlockIDAttr].(string)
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
	peer := connectPeer(t, r.server.URL, r.artifactID, login)
	if err := peer.AwaitText(t, peerMarkdown, roomMarkdown(t, r.service, r.artifactID)); err != nil {
		t.Fatalf("the browser never held the room's document: %v", err)
	}
	return peer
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

// firstTextOf is the first text node under element, in document order.
func firstTextOf(element *crdt.YXmlElement) *crdt.YXmlText {
	var found *crdt.YXmlText
	element.EachChild(func(_ int, child crdt.XMLNode) bool {
		switch node := child.(type) {
		case *crdt.YXmlText:
			found = node
		case *crdt.YXmlElement:
			found = firstTextOf(node)
		}
		return found == nil
	})
	return found
}

// textOfBlock is the first text node of the top-level block id names.
func textOfBlock(fragment *crdt.YXmlFragment, id string) (*crdt.YXmlText, error) {
	element, _, err := elementOfBlock(fragment, id)
	if err != nil {
		return nil, err
	}
	if text := firstTextOf(element); text != nil {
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
	// from on, replays left out, each taken from the test's own transaction; nil leaves it
	// unchecked.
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
	if row.touched != nil {
		t.Run("each note names the blocks its commit touched", func(t *testing.T) {
			next := 0
			for index, entry := range room.stream.entries[row.from:] {
				if entry.replay {
					continue
				}
				if next >= len(row.touched) {
					break
				}
				want := row.touched[next]
				next++
				if want == nil {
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
			if next < len(row.touched) {
				t.Errorf("the row made %d commits that take a note, want %d", next, len(row.touched))
			}
		})
	}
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
)

// publishedWriteRows is what the rows of a published live write exercise.
var publishedWriteRows = []string{"Service.publishLiveWrite", "Service.publishLiveUpdate", "Service.applyCaptured"}

// repairRows is what every repair row exercises: applySuppressed and its applyCaptured, and the
// rewrite under it (rewriteLive).
var repairRows = []string{"Service.applySuppressed", "Service.applyCaptured", "rewriteLive"}

// liveCommitRows are the rows of TestEveryCommitIntoALiveRoomIsClassifiedOnce: one for each path
// into a live room with its real trigger and origin, the room's bootstrap, the negative rows, and
// the rows that hold the classification at one position each.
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
				both:    func(t *testing.T) { room.stream.requireOrigins(t, from, originPeer) }}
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
			return classifiedRow{room: room, from: from, touchesFrom: touchesFrom, touches: []touchExpect{{blocks: []string{ids[3]}}}, both: func(t *testing.T) {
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
			peer := room.connect(t, "alice")
			waits, predecessor := parkedParagraph(t, room.live(t), "blk-parked", "A paragraph that waited.")
			from, touchesFrom := room.marks(t)
			sendRaw(t, peer, waits)
			room.stream.awaitEntries(t, from+1)
			sendRaw(t, peer, predecessor)
			room.stream.awaitEntries(t, from+2)
			pending := room.live(t).PendingStats()
			return classifiedRow{room: room, from: from, touchesFrom: touchesFrom,
				touches: []touchExpect{{whole: true}},
				both: func(t *testing.T) {
					room.stream.requireOrigins(t, from, originPeer, originPeer)
					parked, drained := room.stream.entries[from], room.stream.entries[from+1]
					if !bytes.Equal(parked.logged.Update, emptyUpdateV1) || len(parked.logged.Parked) == 0 {
						t.Errorf("%s, want a commit that only parks", describeEntry(from, parked))
					}
					if drained.rendering.markdown == nil || !strings.Contains(*drained.rendering.markdown, "A paragraph that waited.") || pending.Items != 0 {
						t.Errorf("%s, with %+v left parked in the room: want the one commit to integrate both updates", describeEntry(from+1, drained), pending)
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
				both:    func(t *testing.T) { room.stream.requireOrigins(t, from, originRemote) }}
		}},
		{name: "the marks sweep", exercises: []string{"Service.unmarkExpired"}, run: func(t *testing.T) classifiedRow {
			fixture := identifiedFixture(t, classifiedProse)
			ids := topBlockIDs(fixture)
			fixture.Children[4].Children[0].Marks = []pmdoc.Mark{{Type: string(MarkComment), Attrs: pmdoc.Attrs{"id": "c-stray", "by": "user:ghost"}}}
			room := newClassifiedRoom(t, fixture)
			// Every unrecorded mark has aged past the TTL at its first sighting.
			room.service.unrecordedMarkTTL = 0
			room.load(t)
			from, touchesFrom := room.marks(t)
			tree, err := room.service.liveTree(room.artifactID, room.live(t))
			if err != nil {
				t.Fatalf("read the room: %v", err)
			}
			room.service.sweepUnrecordedMarks(room.artifactID, tree)
			room.stream.awaitEntries(t, from+1)
			return classifiedRow{room: room, from: from, touchesFrom: touchesFrom,
				touches: []touchExpect{{blocks: []string{ids[4]}}},
				both: func(t *testing.T) {
					room.stream.requireOrigins(t, from, originApply)
					swept, err := room.service.liveTree(room.artifactID, room.live(t))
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
			// The second ask repeats the first's id, which settlement's stamp renames.
			fixture.Children[len(fixture.Children)-1].Attrs[pmdoc.BlockIDAttr] = "dup"
			room := newClassifiedRoom(t, fixture)
			room.load(t)
			from, _ := room.marks(t)
			room.edit(t, typeInto("Edited ", ids[1]))
			settleCurrentGeneration(t, room.service, room.artifactID)
			waitForLandedAppends(t, room.service, room.artifactID)
			room.stream.take(t)
			stored := len(room.stream.entries)
			return classifiedRow{room: room, from: from,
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
					stamped, err := room.service.liveTree(room.artifactID, room.live(t))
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
		{name: "settlement's typed-block repair", exercises: append([]string{"settlement.commitRepairs", "settlementReconciliation.writeLive"}, repairRows...), run: func(t *testing.T) classifiedRow {
			room := newClassifiedRoom(t, identifiedFixture(t, ":::ask{#ttl urgency=\"med\" multiple=\"false\" state=\"open\"}\nWhich cache TTL?\n\n- Short: 60 seconds\n- Long: one hour\n:::\n"))
			room.load(t)
			from, _ := room.marks(t)
			// A browser leaves the first option without a label: settlement repairs the block.
			editLiveTree(t, room.service, room.artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
				tree.Children[0].Children[1].Children[0].Children[0].Children = []*pmdoc.Node{{Type: "text", Text: ": 60 seconds"}}
				return tree
			})
			settleCurrentGeneration(t, room.service, room.artifactID)
			waitForLandedAppends(t, room.service, room.artifactID)
			room.stream.take(t)
			stored := len(room.stream.entries)
			return classifiedRow{room: room, from: from, both: func(t *testing.T) {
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
			// The one block of the row's fixture with no id: the backfill stamps it.
			delete(fixture.Children[2].Attrs, pmdoc.BlockIDAttr)
			room := newClassifiedRoom(t, fixture)
			room.load(t)
			from, _ := room.marks(t)
			if report := room.service.backfillBlockIDs(context.Background(), room.artifactID); report.Err != nil || report.Stamped == 0 {
				t.Fatalf("backfill = %+v, want the block with no id stamped", report)
			}
			waitForLandedAppends(t, room.service, room.artifactID)
			room.stream.awaitEntries(t, from+1)
			stored := len(room.stream.entries)
			return classifiedRow{room: room, from: from, both: func(t *testing.T) {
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
			// The browser deletes the paragraph's text on a copy that has not seen the room's
			// format, so its update reaches formatted text the room holds: ygo cleans the room's
			// markers up in a commit of its own, after the browser's (TestUnit_UpdateLog_FormatCleanupIsLogged).
			offline := crdt.New()
			if err := crdt.ApplyUpdateV1(offline, crdt.EncodeStateAsUpdateV1(room.live(t), nil), nil); err != nil {
				t.Fatalf("copy the room: %v", err)
			}
			from, touchesFrom := room.marks(t)
			room.edit(t, formatText(ids[1], 7, 2, crdt.Attributes{"emphasis": crdt.Attributes{"marker": "*"}}))
			offlineFragment := offline.GetXmlFragment(fragmentName)
			var deleteErr error
			deletion := docstest.Transact(offline, func(txn *crdt.Transaction) {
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
			// A keystroke after it, on the same connection, which the room applies after the
			// deletion and its cleanup.
			typeAsPeer(t, peer, typeInto("Now ", ids[0]))
			testwait.Until(t, "the room to log the browser's keystroke after its deletion", func() (int, bool) {
				room.stream.take(t)
				browser := len(room.stream.entriesFrom(from, originPeer))
				return browser, browser >= 2
			})
			return classifiedRow{room: room, from: from, touchesFrom: touchesFrom,
				// The room's format, the browser's deletion and ygo's cleanup each change the
				// paragraph's text, and the keystroke the heading's.
				touches: []touchExpect{{blocks: []string{ids[1]}}, {blocks: []string{ids[1]}}, {blocks: []string{ids[1]}}, {blocks: []string{ids[0]}}},
				both: func(t *testing.T) {
					room.stream.requireOrigins(t, from, originApply, originPeer, "<nil>", originPeer)
				}}
		}},
		{name: "a commit that only parks", run: func(t *testing.T) classifiedRow {
			room := newClassifiedRoom(t, identifiedFixture(t, classifiedProse))
			room.load(t)
			peer := room.connect(t, "alice")
			waits, predecessor := parkedParagraph(t, room.live(t), "blk-parked", "A paragraph that waited.")
			stored := storedUpdateCount(t, room.database, room.artifactID)
			from, touchesFrom := room.marks(t)
			sendRaw(t, peer, waits)
			room.stream.awaitEntries(t, from+1)
			testwait.Until(t, "storeParked to store the parked bytes", func() (int, bool) {
				count := storedUpdateCount(t, room.database, room.artifactID)
				return count, count >= stored+1
			})
			parked := room.stream.entries[from]
			queued := queuedClassAt(room.service, room.artifactID, room.stream.load.instance, parked.seq)
			loaded, err := room.service.persistence.Load(context.Background(), room.artifactID)
			if err != nil {
				t.Fatalf("load the stored history: %v", err)
			}
			reloaded := newDocumentCopy()
			if err := crdt.ApplyUpdateV1(reloaded, loaded.Update, nil); err != nil {
				t.Fatalf("decode the stored history: %v", err)
			}
			held := reloaded.PendingStats()
			// The update the parked commit waited for: the commit that integrates it is classified
			// as the replay says, as every other.
			sendRaw(t, peer, predecessor)
			room.stream.awaitEntries(t, from+2)
			// The commit that only parks changes no type: only the one that integrates it is recorded.
			return classifiedRow{room: room, from: from, touchesFrom: touchesFrom, touches: []touchExpect{{whole: true}}, both: func(t *testing.T) {
				room.stream.requireOrigins(t, from, originPeer, originPeer)
				if !bytes.Equal(parked.logged.Update, emptyUpdateV1) || len(parked.logged.Parked) == 0 {
					t.Errorf("%s, want a commit that only parks", describeEntry(from, parked))
				}
				if queued {
					t.Errorf("the room queued a class at the parked commit's position %d, want none", parked.seq)
				}
				if count := storedUpdateCount(t, room.database, room.artifactID); count < stored+1 {
					t.Errorf("the store holds %d updates, want the parked bytes among them", count)
				}
				if held.Items == 0 {
					t.Errorf("a reload of the stored history parks %+v, want the parked text", held)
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
			// The parked delete and its replay change no type: only the keystroke is recorded.
			return classifiedRow{room: room, from: from, touchesFrom: touchesFrom, touches: []touchExpect{{blocks: []string{ids[1]}}}, both: func(t *testing.T) {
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
				both: func(t *testing.T) {
					room.stream.requireOrigins(t, from, originApply)
					if entry := room.stream.entries[from]; entry.rendering.verdict != "unknown" {
						t.Errorf("%s, want a commit whose verdict is unknown", describeEntry(from, entry))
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
			// The socket's admission reads and renders the cold room, and offers both to the
			// room's load, which takes them (takePreload) and renders nothing itself.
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
			// More delete ranges than the room's pending queue takes: refused, and rolled back.
			sendRaw(t, peer, unknownDeleteRanges(testPendingItems+1))
			typeAsPeer(t, peer, typeInto("After ", ids[1]))
			room.stream.awaitEntries(t, from+1)
			pending := room.live(t).PendingStats()
			return classifiedRow{room: room, from: from, both: func(t *testing.T) {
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
			return classifiedRow{room: room, from: from, both: func(t *testing.T) {
				room.stream.requireOrigins(t, from, originPeer)
				if entry := room.stream.entries[from]; bytes.Equal(entry.logged.Update, emptyUpdateV1) || !entry.changed {
					t.Errorf("%s, want only the keystroke after the update the room held", describeEntry(from, entry))
				}
			}}
		}},
		{name: "a write into a private fork", exercises: []string{"Service.writeDocumentAskStates", "rewriteLive"}, run: func(t *testing.T) classifiedRow {
			room := newClassifiedRoom(t, identifiedFixture(t, "Context\n\n"+regionBlock))
			serveTwoBuilds(t, room.database)
			room.load(t)
			settleCurrentGeneration(t, room.service, room.artifactID)
			waitForLandedAppends(t, room.service, room.artifactID)
			from, _ := room.marks(t)
			closer := model.Actor{Kind: "user", ID: "carol"}
			region := blockAskOn(t, room.service, room.artifactID, "region")
			writeIssueAskStates(t, room.service, []model.Ask{withdrawnAsk(region, closer)}, closer, false)
			room.stream.awaitEntries(t, from+1)
			return classifiedRow{room: room, from: from, both: func(t *testing.T) {
				// The rewrite commits into the write's fork, with no origin; the room takes only
				// the write's publish.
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
			room.edit(t, markQuote("Bravo paragraph", pmdoc.Mark{Type: string(MarkComment), Attrs: pmdoc.Attrs{"id": "c-quiet", "by": "user:alice"}}))
			room.stream.awaitEntries(t, from+1)
			return classifiedRow{room: room, from: from, touchesFrom: touchesFrom,
				touches: []touchExpect{{blocks: []string{ids[2]}}},
				both: func(t *testing.T) {
					if entry := room.stream.entries[from]; entry.changed || !slices.Equal(entry.rendering.asks, []string{"scope"}) {
						t.Errorf("%s, want the markdown unchanged with the ask block scope held", describeEntry(from, entry))
					}
				}}
		}},
		{name: "an ask block's id changing from U+FFFD to U+0000", run: func(t *testing.T) classifiedRow {
			const replacement, nul = "a\uFFFDb", "a\x00b"
			fixture := identifiedFixture(t, classifiedProse+"\n"+classifiedAsk)
			fixture.Children[len(fixture.Children)-1].Attrs[pmdoc.BlockIDAttr] = replacement
			room := newClassifiedRoom(t, fixture)
			room.load(t)
			from, touchesFrom := room.marks(t)
			room.edit(t, renameBlock(replacement, nul))
			room.stream.awaitEntries(t, from+1)
			return classifiedRow{room: room, from: from, touchesFrom: touchesFrom,
				touches: []touchExpect{{blocks: []string{nul}}},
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
			// Splice declines a document of fewer than two blocks (pmdoc.Layout.Splice), so the
			// base renders this edit whole.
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
	return classifiedRow{room: room, touchesFrom: touchesFrom, touches: []touchExpect{{blocks: []string{ids[1]}}}, both: func(t *testing.T) {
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

// heldObserverRow is two commits with different verdicts, A inside the schema and B outside it
// (InjectSchemaInvalidForTest), A's update observer held at beforeObserveUpdate until B has
// committed: B's drain classifies A against the state A left, not the state B left.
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
// for each path into a live room with its real trigger and origin (dispatch://INFRA-7452/spec, R2;
// its plan, section 10). Each row checks, in both trees, that every logged commit has exactly one
// delivery at its position and no delivery has no logged commit, with the replay's markdown change,
// verdict and ask ids there; and, at the head only, the commit note each commit carries
// (CommitNotesForTest, afterCommitNote), which the base lacks. A base run fails each row's "head
// only" subtests, each naming what it did not find, and passes its "both trees" subtest.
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

// commitCallNames are the calls that commit into a document by name: the service's writers into a
// room and the rewrite under its repairs.
var commitCallNames = []string{"applyCaptured", "applySuppressed", "applyRemoteBatch", "publishLiveUpdate", "rewriteLive"}

// transactionCallNames are ygo's transactions (crdt/doc.go, Transact, TransactE and the
// TransactContext forms).
var transactionCallNames = []string{"Transact", "TransactE", "TransactContext", "TransactContextE"}

// nonRoomCommitSites are the functions of the package whose commit calls commit into a document
// that is no room's, with the document and where it comes from. A function named here that the
// tree lacks is no failure: the production commits change the list.
var nonRoomCommitSites = map[string]string{
	"storedHistoryHolds":                           "a document of the stored history it folds",
	"stateTree":                                    "a fresh copy of a read point's encoded state",
	"refuseUndecodable":                            "a fresh copy of the write's fork's encoded state",
	"Service.rebuildFork":                          "the write's fork it rebuilds",
	"lostWithSharedUpdates":                        "a scratch document of the write's base and the answers",
	"Service.mergedSinceRead":                      "a scratch document merging the write's fork with the stored state",
	"Service.applyLiveOperation":                   "the write's fork",
	"Service.applyMargin":                          "the margin write's fork",
	"Service.ReplaceText":                          "a scratch document of the replacement",
	"Service.storedWithUpdates":                    "a stored document's decode with the room's unstored updates",
	"refuseUpdateItemCap":                          "a fresh copy of the update it checks",
	"renderedReplica.takeLocked":                   "the base's rendered replica, a copy of the room",
	"renderedReplica.start":                        "the base's rendered replica, a copy of the room",
	"roomShadow.applyLocked":                       "a write's shadow, a fork of the room",
	"Service.lostAtStoredHead":                     "a stored document's decode",
	"AppendRenderOnlySchemaViolationForTest":       "a fresh document whose update it appends to the store",
	"AppendStoredChangeForTest":                    "a stored document's decode, written back to the store",
	"appendSchemaInvalidUpdate":                    "a fresh document whose update it appends to the store",
	"appendTextEmbed":                              "a stored document's decode, written back to the store",
	"encodeDocumentTreeHolding":                    "a fresh document it encodes a tree from",
	"snapshotDocument":                             "a copy of the room",
	"servicePersistenceAdapter.StoreUpdateContext": "a fresh copy of the update it checks",
}

// commitNothingApplies are the functions whose Server.Apply commits nothing to the room: each
// callback leaves its transaction parameter unnamed and makes no transaction, no apply and no
// call of a writer (TestEveryLiveCommitSiteHasARow reads each).
var commitNothingApplies = []string{
	"Service.warmLiveDocument", "settlement.take", "Service.docTree", "Service.VerifyMark",
	"Service.captureLiveTextAndAuthors", "Service.closeRoomInstance", "Service.retireSettlementRoom",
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

// TestEveryLiveCommitSiteHasARow lists, by enclosing function, every call in the package's
// non-test files that can commit into a document - Server.Apply, applyCaptured, applySuppressed,
// applyRemoteBatch, publishLiveUpdate, rewriteLive, crdt.ApplyUpdateV1 and every ygo transaction -
// and fails naming each one that is no row of TestEveryCommitIntoALiveRoomIsClassifiedOnce (each
// row names the functions it exercises), no call on a document that is no room's
// (nonRoomCommitSites), and no Server.Apply that commits nothing (commitNothingApplies, whose
// callback it reads).
func TestEveryLiveCommitSiteHasARow(t *testing.T) {
	t.Parallel()
	exercised := map[string][]string{}
	for _, row := range liveCommitRows() {
		for _, function := range row.exercises {
			exercised[function] = append(exercised[function], row.name)
		}
	}
	writers := slices.Concat(commitCallNames, transactionCallNames)
	for function := range exercised {
		writers = append(writers, function[strings.LastIndex(function, ".")+1:])
	}
	sites := liveCommitSites(t, ".")
	if len(sites) == 0 {
		t.Fatal("the package's files hold no call that commits into a document: the parse read nothing")
	}
	for _, site := range sites {
		if rows := exercised[site.function]; len(rows) > 0 {
			t.Logf("%s: %s in %s: the rows %q", site.position, site.call, site.function, rows)
			continue
		}
		if document := nonRoomCommitSites[site.function]; document != "" {
			t.Logf("%s: %s in %s: %s, no room's", site.position, site.call, site.function, document)
			continue
		}
		if site.call == "srv.Apply" && slices.Contains(commitNothingApplies, site.function) {
			reason := applyCallbackWrites(site, writers)
			if reason == "" {
				t.Logf("%s: %s in %s: commits nothing", site.position, site.call, site.function)
				continue
			}
			t.Errorf("%s: the call of %s in %s is listed as one that commits nothing, but %s", site.position, site.call, site.function, reason)
			continue
		}
		t.Errorf("%s: the call of %s in %s maps to no row of TestEveryCommitIntoALiveRoomIsClassifiedOnce, no listed document that is no room's, and no listed call that commits nothing",
			site.position, site.call, site.function)
	}
}
