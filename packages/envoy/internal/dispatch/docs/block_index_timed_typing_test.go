//go:build testhooks

package docs

import (
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func init() {
	lockRows = append(lockRows, lockRow{name: "2d", batches: true, run: (*lockHolds).newBlocksBesideAPersonAndAnAgent})
}

const letterPause = 100 * time.Millisecond

func (h *lockHolds) newBlocksBesideAPersonAndAnAgent(t *testing.T, run int) {
	document := h.written(t, h.service, fmt.Sprintf("typed-%d", run), editableBreaks())
	var batches, largest atomic.Int64
	h.service.afterBlockIndexWrite = func(_ string, writes int, _ bool) error {
		batches.Add(1)
		largest.Store(max(largest.Load(), int64(writes)))
		return nil
	}
	defer func() { h.service.afterBlockIndexWrite = nil }()
	edits := h.writer(h.service, document, editPause, pairedEdits(), storedByAgent)
	made := lockMeasurement{row: "2d", run: run, what: "every block new, beside a letter every 100 ms and an agent's edit every 2 s", limit: lockHoldLimit}
	h.passBeside(t, made, document, 5*time.Minute, func(stop <-chan struct{}) []madeEdit {
		letters := make(chan int, 1)
		go func() { letters <- h.types(t, document, stop) }()
		agent := edits(stop)
		say("LETTERS of run %d: %d, and %d batches of the index, the largest of %d rows and links", run, <-letters, batches.Load(), largest.Load())
		return agent
	})
}

func (h *lockHolds) types(t *testing.T, document string, stop <-chan struct{}) (letters int) {
	connection := h.service.nextConnection.Add(1)
	h.service.addConnection(document, connection, lockHoldsPerson)
	defer func() {
		h.service.removeConnection(document, connection)
		settleNow(h.service, document)
	}()
	letter := time.NewTicker(letterPause)
	defer letter.Stop()
	for ; ; letters++ {
		select {
		case <-stop:
			return letters
		case <-letter.C:
		}
		editLiveTree(t, h.service, document, func(tree *pmdoc.Node) *pmdoc.Node {
			paragraphs := paragraphNodes(tree)
			text := paragraphs[len(paragraphs)-1].Children[0]
			text.Text += "a"
			return tree
		})
	}
}
