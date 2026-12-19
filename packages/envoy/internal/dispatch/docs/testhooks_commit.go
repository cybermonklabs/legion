//go:build testhooks

package docs

import (
	"encoding/json"
	"slices"
	"strings"
	"sync/atomic"

	"github.com/reearth/ygo/crdt"
)

// commitHooks are the service's test hooks of the rooms' commit notes, deliveries and queued
// classes. A test sets each before the room loads, and may clear it while rooms commit, so each
// is held atomically. The production build's twin is empty.
type commitHooks struct {
	// afterCommitNote runs inside the note, under the document's write lock, once the note is
	// complete, with the note's JSON. While it is set every note is also recorded for
	// CommitNotesForTest.
	afterCommitNote atomic.Pointer[func(room string, note []byte)]
	// afterClassDelivered runs under deliver for each entry a drain hands over, a replay too,
	// before the room's classifier queues it, with the room instance's cursor, the entry's
	// position (0 for a replay), the entry and its note (nil for a replay).
	afterClassDelivered atomic.Pointer[func(room string, cursor *roomCursor, seq uint64, logged crdt.LoggedUpdate, note *commitNote)]
	// afterClassQueued runs in queueUpdateClass, under the room state's lock, with the class it
	// queues.
	afterClassQueued atomic.Pointer[func(room string, cursor *roomCursor, seq uint64, contentChanged, stored bool)]
	// afterForkPointPosition runs inside forkPoint's live-document read, after it has read the
	// commit position and before it copies the document.
	afterForkPointPosition atomic.Pointer[func(room string)]
	// beforeReadPointDrain runs in atPoint after its live-document read has returned and before
	// its drain under deliver.
	beforeReadPointDrain atomic.Pointer[func(room string)]
	// beforeResidentBuildPublish runs in residentRead on the build's leader after live.View has
	// returned (with the snapshot taken) and before it installs its entry.
	beforeResidentBuildPublish atomic.Pointer[func(room string)]
	// beforeStoredTextCounts runs in storedText after allClassified and before the unstored counts.
	beforeStoredTextCounts atomic.Pointer[func(room string)]
}

// commitNotes holds the JSON of the notes made while a test's commit note hook is set
// (CommitNotesForTest), written in the note and read inside a View. Its production twin is empty.
type commitNotes struct {
	raw [][]byte
}

// noted runs the test's commit note hook, still under the write lock, and records the note's JSON
// for CommitNotesForTest while a hook is set.
func (r *roomRendering) noted(note *commitNote) {
	if r.hooks == nil {
		return
	}
	hook := r.hooks.afterCommitNote.Load()
	if hook == nil {
		return
	}
	raw, err := json.Marshal(note)
	if err != nil {
		logTo(r.logger).Error("dispatch: encode a commit note for a test", "room", r.room, "error", err)
		return
	}
	r.notes.raw = append(r.notes.raw, raw)
	(*hook)(r.room, raw)
}

// classDelivered hands the test each drained entry before the room's classifier takes it.
func (h *commitHooks) classDelivered(room string, cursor *roomCursor, seq uint64, logged crdt.LoggedUpdate, note *commitNote) {
	if h == nil {
		return
	}
	if hook := h.afterClassDelivered.Load(); hook != nil {
		(*hook)(room, cursor, seq, logged, note)
	}
}

// classQueued hands the test the class just queued, under the room state's lock.
func (h *commitHooks) classQueued(room string, cursor *roomCursor, seq uint64, contentChanged, stored bool) {
	if hook := h.afterClassQueued.Load(); hook != nil {
		(*hook)(room, cursor, seq, contentChanged, stored)
	}
}

// forkPointPosition runs the test's hook after the position read and before the document copy.
func (h *commitHooks) forkPointPosition(room string) {
	if hook := h.afterForkPointPosition.Load(); hook != nil {
		(*hook)(room)
	}
}

// readPointDrain runs the test's hook between the live-document read and its drain.
func (h *commitHooks) readPointDrain(room string) {
	if hook := h.beforeReadPointDrain.Load(); hook != nil {
		(*hook)(room)
	}
}

// residentBuildPublish runs the test's hook on the build's leader after its snapshot read.
func (h *commitHooks) residentBuildPublish(room string) {
	if h == nil {
		return
	}
	if hook := h.beforeResidentBuildPublish.Load(); hook != nil {
		(*hook)(room)
	}
}

// storedTextCounts runs the test's hook after classification and before the unstored counts.
func (h *commitHooks) storedTextCounts(room string) {
	if hook := h.beforeStoredTextCounts.Load(); hook != nil {
		(*hook)(room)
	}
}

// String is the word a commit note's JSON gives the verdict.
func (v schemaVerdict) String() string {
	switch v {
	case verdictInsideSchema:
		return "inside"
	case verdictOutsideSchema:
		return "outside"
	}
	return "unknown"
}

// String is the word a commit note's JSON gives the touch.
func (k blockTouch) String() string {
	switch k {
	case blockTouchChanged:
		return "changed"
	case blockTouchInserted:
		return "inserted"
	case blockTouchDeleted:
		return "deleted"
	}
	return ""
}

// MarshalJSON writes the note as {"seq", "contentChanged", "asks", "verdict", "touched"}: asks
// sorted, touched sorted by kind and then id, and each an array even when empty.
func (n *commitNote) MarshalJSON() ([]byte, error) {
	type touchedJSON struct {
		ID   string `json:"id"`
		Kind string `json:"kind"`
	}
	asks := make([]string, 0, len(n.asks))
	for id := range n.asks {
		asks = append(asks, id)
	}
	slices.Sort(asks)
	touched := make([]touchedJSON, len(n.touched))
	for index, block := range n.touched {
		touched[index] = touchedJSON{ID: block.id, Kind: block.kind.String()}
	}
	slices.SortFunc(touched, func(a, b touchedJSON) int {
		if order := strings.Compare(a.Kind, b.Kind); order != 0 {
			return order
		}
		return strings.Compare(a.ID, b.ID)
	})
	return json.Marshal(struct {
		Seq            uint64        `json:"seq"`
		ContentChanged bool          `json:"contentChanged"`
		Asks           []string      `json:"asks"`
		Verdict        string        `json:"verdict"`
		Touched        []touchedJSON `json:"touched"`
	}{n.seq, n.contentChanged, asks, n.verdict.String(), touched})
}
