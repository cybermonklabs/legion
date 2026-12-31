package nativeclient

import (
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

type coreOrder struct {
	*coreCase
	gap         native.SessionMailPageGap
	inForce     uint64
	began       int
	beganSaved  bool
	answered    int
	sent        int
	isConfirmed bool
	isPassed    bool
}

var coreEvents = []string{
	"the list is answered", "the page comes", "the host saves", "the host cannot save", "the host handles what it has", "the receipt is answered",
	"a heartbeat is answered", "the connection breaks", "the program starts again", "5 seconds pass",
}

func newCoreOrder(t *testing.T) *coreOrder {
	t.Helper()
	w := &coreOrder{coreCase: newCoreCase(t, coreSaved(90)), gap: caseGap(1), inForce: 120}
	w.recovers()
	r := coreList(native.SessionListStatusStored, w.inForce)
	r.Gap = &w.gap
	w.answer(r)
	return w
}

func (w *coreOrder) isSaved() bool { return len(w.disk.gaps) > 0 }

func (w *coreOrder) happens(event string) (happened bool) {
	w.now = w.now.Add(time.Second)
	switch event {
	case "the list is answered":
		if w.list == nil {
			return false
		}
		if *w.list.Base == listAt(90) {
			r := coreList(native.SessionListStatusChanged, w.inForce)
			r.Gap = &w.gap
			w.answer(r)
			break
		}
		w.inForce++
		w.answer(coreList(native.SessionListStatusStored, w.inForce))
	case "the page comes":
		if w.read == nil {
			return false
		}
		p := pageOf(1)
		if !w.isPassed {
			p = pageOf(1, 1)
		}
		if !w.isConfirmed {
			p.Gaps = []native.SessionMailPageGap{w.gap}
		}
		w.page(p)
	case "the host saves":
		if w.save == nil {
			return false
		}
		w.persist()
	case "the host cannot save":
		if w.save == nil {
			return false
		}
		w.cannotSave()
	case "the host handles what it has":
		if w.answered == len(w.given) {
			return false
		}
		for ; w.answered < len(w.given); w.answered++ {
			i := w.given[w.answered]
			w.c.said(i.key, i.given, boxHandled, native.SessionRefuseReason{}, w.now)
			w.pump()
		}
	case "the receipt is answered":
		if w.c.box.receipt.number == 0 {
			return false
		}
		r := w.receipts[len(w.receipts)-1]
		w.isConfirmed = w.isConfirmed || len(r.Gaps) > 0
		w.isPassed = w.isPassed || r.Places[me].Seq == 1
		w.confirmReceipt()
	case "a heartbeat is answered":
		w.beat(listAt(w.inForce), w.now, true, false)
	case "the connection breaks":
		w.reconnects("ours")
	case "the program starts again":
		w.starts()
		w.began, w.answered, w.beganSaved = len(w.given), len(w.given), w.isSaved()
	case "5 seconds pass":
		w.passes(5 * time.Second)
	}
	w.checks()
	return true
}

func (w *coreOrder) checks() {
	w.t.Helper()
	if hasList := *w.disk.list.at != listAt(90); hasList != w.isSaved() || hasList == w.disk.list.wasAsked {
		w.t.Fatalf("the host keeps %+v, want the list, its gap and the end of the mark together", w.disk)
	}
	if !w.isSaved() {
		w.isConfirmedAt(time.Time{})
	}
	for _, r := range w.receipts[w.sent:] {
		if len(r.Gaps) > 0 && !w.isSaved() {
			w.t.Fatalf("the receipt %+v names the gap before its save", r)
		}
	}
	w.sent = len(w.receipts)
	copies := 0
	for _, i := range w.given[w.began:] {
		if i.gap == nil {
			copies++
		} else if i.slept || !w.beganSaved {
			w.t.Fatalf("a page gives the host %+v, which came with the list", i)
		}
	}
	if copies > 1 {
		w.t.Fatalf("one program gives copy 1 %d times", copies)
	}
}

func (w *coreOrder) finishes() {
	w.t.Helper()
	for range 40 {
		isQuiet := true
		for _, event := range coreEvents[:6] {
			if event != "the host cannot save" && w.happens(event) {
				isQuiet = false
			}
		}
		w.happens("5 seconds pass")
		if isQuiet && w.save == nil && w.list == nil && w.read == nil {
			break
		}
	}
	if len(w.disk.gaps) != 1 || w.disk.gaps[0] != w.gap || !w.isConfirmed || !w.isPassed {
		w.t.Fatalf("at the end the host keeps %+v, the gap is confirmed %t and copy 1 passed %t", w.disk, w.isConfirmed, w.isPassed)
	}
	if w.c.lost.waits() {
		w.t.Fatal("a coverage answer remains after the last list save")
	}
	w.happens("a heartbeat is answered")
	w.isConfirmedAt(w.now)
}

func TestMailCore_EveryOrderOfThreeEventsWhileAnAnswerWaits(t *testing.T) {
	t.Parallel()
	var order []string
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the order is %q", order)
		}
	})
	plays := 0
	for _, a := range coreEvents {
		for _, b := range coreEvents {
			for _, c := range coreEvents {
				order = []string{a, b, c}
				w := newCoreOrder(t)
				if slices.ContainsFunc(order, func(event string) bool { return !w.happens(event) }) {
					continue
				}
				w.finishes()
				plays++
			}
		}
	}
	if plays == 0 {
		t.Fatal("no eligible event order was played")
	}
}
