//go:build testhooks

package docs

import (
	"encoding/json"
	"slices"
	"strings"
	"sync/atomic"

	"github.com/reearth/ygo/crdt"
)

type commitHooks struct {
	afterCommitNote            atomic.Pointer[func(room string, note []byte)]
	afterClassDelivered        atomic.Pointer[func(room string, cursor *roomCursor, seq uint64, logged crdt.LoggedUpdate, note *commitNote)]
	afterClassQueued           atomic.Pointer[func(room string, cursor *roomCursor, seq uint64, contentChanged, stored bool)]
	afterForkPointPosition     atomic.Pointer[func(room string)]
	afterColdForkDecoded       atomic.Pointer[func(room string)]
	beforeOpenRead             atomic.Pointer[func(room string)]
	aroundStep                 atomic.Pointer[func(step *liveStep) (ended func())]
	inStep                     atomic.Pointer[func(room string, txn *crdt.Transaction) (wrote func())]
	afterDifferenceTaken       atomic.Pointer[func(room string, bytes int)]
	beforeReadPointDrain       atomic.Pointer[func(room string)]
	beforeResidentBuildPublish atomic.Pointer[func(room string)]
	beforeStoredTextCounts     atomic.Pointer[func(room string)]
	beforeWriteSchemaCheck     atomic.Pointer[func()]
	beforeWriteStep            atomic.Pointer[func(*Ledger)]
}

type commitNotes [][]byte

func (notes *commitNotes) keep(r *roomRendering, note *commitNote) {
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
	*notes = append(*notes, raw)
	(*hook)(r.room, raw)
}

func (h *commitHooks) classDelivered(room string, cursor *roomCursor, seq uint64, logged crdt.LoggedUpdate, note *commitNote) {
	if h == nil {
		return
	}
	if hook := h.afterClassDelivered.Load(); hook != nil {
		(*hook)(room, cursor, seq, logged, note)
	}
}

func (h *commitHooks) classQueued(room string, cursor *roomCursor, seq uint64, contentChanged, stored bool) {
	if hook := h.afterClassQueued.Load(); hook != nil {
		(*hook)(room, cursor, seq, contentChanged, stored)
	}
}

func (h *commitHooks) forkPointPosition(room string) {
	if hook := h.afterForkPointPosition.Load(); hook != nil {
		(*hook)(room)
	}
}

func (h *commitHooks) coldForkDecoded(room string) {
	if hook := h.afterColdForkDecoded.Load(); hook != nil {
		(*hook)(room)
	}
}

func (h *commitHooks) openRead(room string) {
	if hook := h.beforeOpenRead.Load(); hook != nil {
		(*hook)(room)
	}
}

func (h *commitHooks) stepBegins(step *liveStep) (ended func()) {
	if hook := h.aroundStep.Load(); hook != nil {
		return (*hook)(step)
	}
	return func() {}
}

func (h *commitHooks) writesInStep(room string, txn *crdt.Transaction) (wrote func()) {
	if hook := h.inStep.Load(); hook != nil {
		return (*hook)(room, txn)
	}
	return func() {}
}

func (h *commitHooks) differenceTaken(room string, bytes int) {
	if hook := h.afterDifferenceTaken.Load(); hook != nil {
		(*hook)(room, bytes)
	}
}

func (h *commitHooks) readPointDrain(room string) {
	if hook := h.beforeReadPointDrain.Load(); hook != nil {
		(*hook)(room)
	}
}

func (h *commitHooks) residentBuildPublish(room string) {
	if h == nil {
		return
	}
	if hook := h.beforeResidentBuildPublish.Load(); hook != nil {
		(*hook)(room)
	}
}

func (h *commitHooks) storedTextCounts(room string) {
	if hook := h.beforeStoredTextCounts.Load(); hook != nil {
		(*hook)(room)
	}
}

func (h *commitHooks) writeSchemaCheck() {
	if hook := h.beforeWriteSchemaCheck.Load(); hook != nil {
		(*hook)()
	}
}

func (h *commitHooks) writeStep(ledger *Ledger) {
	if hook := h.beforeWriteStep.Load(); hook != nil {
		(*hook)(ledger)
	}
}

func (v schemaVerdict) String() string {
	switch v {
	case verdictInsideSchema:
		return "inside"
	case verdictOutsideSchema:
		return "outside"
	}
	return "unknown"
}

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

func (n *commitNote) MarshalJSON() ([]byte, error) {
	type touchedJSON struct {
		ID   string `json:"id"`
		Kind string `json:"kind"`
	}
	asks := make([]string, 0, len(n.asks.ids))
	if n.verdict == verdictInsideSchema {
		for id := range n.asks.ids {
			asks = append(asks, id)
		}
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
