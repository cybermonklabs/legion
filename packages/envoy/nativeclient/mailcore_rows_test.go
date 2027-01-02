package nativeclient

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

func TestMailCore_GP10_ALossThatTheRecordsNameAnewIsToldOnce(t *testing.T) {
	t.Parallel()
	const at = 41
	w := signedCoreAt(t, at-1)
	w.c.box.readWanted = true
	w.pump()
	w.c.beats(followBeat{list: listNumber{logTwo, 4}, answers: w.c.list.answers, sent: w.now}, boxBeat{at: w.now, store: storeOne, newest: at - 1}, w.now)
	w.pump()
	before, anew := caseGap(1), caseGap(2)
	before.LastLost, anew.LastLost = at, at
	w.page(coreGapPage(at, before))
	stored := coreList(native.SessionListStatusStored, 110)
	stored.List.LogID = logTwo
	w.answer(stored)
	w.persist()
	w.page(coreGapPage(at, anew))
	w.hasGiven(gapKey(anew.GapID))
	w.handles(gapKey(anew.GapID))
	if last := w.receipts[len(w.receipts)-1]; last.Places[me].Seq != at {
		t.Fatalf("the last receipt is %+v, want %d once the loss is handled", last, at)
	}
	w.confirmReceipt()
	w.c.box.readWanted = true
	w.pump()
	w.page(pageOf(at))
	w.hasGiven(gapKey(anew.GapID))
}
