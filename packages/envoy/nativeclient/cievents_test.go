package nativeclient

import (
	"fmt"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

func asReference(c native.SessionMailCopy) native.SessionMailCopy {
	const subject = "notifications.github.acme.widgets.ci.check_run.completed"
	payload := `{"repository":{"full_name":"acme/widgets","id":42},"head_sha":"6666666666666666666666666666666666666666","kind":"check_run","object_id":1,` +
		`"raw_stream":"ENVOY_CI_COPIES","raw_sequence":1,"raw_epoch":1,"receipt_sequence":1}`
	c.Kind, c.MessageID, c.OriginSubject = native.SessionMailCopyKindMessage, "A 1", subject
	c.Body = fmt.Sprintf(`{"event_id":"e","source":"envoy","source_event_id":"s","topic":%q,"dedupe_key":"d","trace_id":"t","issued_at":1798387190,"payload_summary":"r","payload":%q}`, subject, payload)
	return c
}

func (w *inboxCase) playsLookups(becomes map[string]string) (asked, given []string, places map[string]spot) {
	places = map[string]spot{}
	for range 30 {
		due := w.b.next(w.now)
		for _, g := range due.gives {
			i := w.b.itemAt(g.key)
			given = append(given, i.copy.Session+" "+i.copy.Body)
			if i.event != nil {
				given[len(given)-1] = fmt.Sprint(i.copy.Session, " ", i.event.Reason)
			}
			w.b.gave(g.key, g.given, false, w.now)
			w.b.said(g.key, g.given, boxHandled, native.SessionRefuseReason{}, w.now)
		}
		if l := due.lookup; l != nil {
			asked = append(asked, fmt.Sprint(l.Copy.Session, " ", l.Copy.Seq, " ", l.LogSeq))
			r := native.SessionReadOneResult{Status: becomes[l.Copy.Session]}
			if r.Status == native.SessionReadOneStatusMessage {
				r.Message = &native.SessionMailCopy{Body: "text"}
			}
			number := w.b.lookup.number
			w.b.lookedUp(number, &native.SessionCallAnswer[native.SessionReadOneResult]{RequestID: callID(number), Result: &r}, w.now)
		}
		if r := due.receipt; r != nil {
			for m := range w.b.boxes() {
				places[m.session] = m.stands
			}
			maps.Copy(places, r.Places)
			number := w.b.receipt.number
			w.b.receipted(number, &native.SessionCallAnswer[native.SessionPlaces]{RequestID: callID(number), Result: &native.SessionPlaces{MailboxID: r.MailboxID, LogID: r.LogID, Places: places}}, w.now)
		}
		w.now = w.now.Add(time.Second)
	}
	return asked, given, places
}

func TestInbox_CI2_ACopyThatIsNotForTheSessionIsSettledAlone(t *testing.T) {
	t.Parallel()
	const message, ended, hidden = native.SessionReadOneStatusMessage, native.SessionReadOneStatusEnded, native.SessionReadOneStatusNotForYou
	both := func() native.SessionMailPage {
		p := pageFor(map[string]uint64{sessionA: 1, me: 2}).with(sessionA, 1).SessionMailPage
		p.Copies = []native.SessionMailCopy{asReference(p.Copies[0]), asReference(pageOf(2, 2).Copies[0])}
		return p
	}
	atA, atMe := fmt.Sprint(sessionA, " 1 ", spotOf(1).LogSeq), fmt.Sprint(me, " 2 ", spotOf(2).LogSeq)
	for _, c := range []struct {
		name         string
		a, own       string
		asked, given []string
	}{
		{"the other copy can be read", hidden, message, []string{atA, atMe}, []string{me + " text"}},
		{"the other copy can be read, and this one has ended", ended, message, []string{atA, atMe}, []string{me + " text"}},
		{"the other copy has ended", hidden, ended, []string{atA, atMe}, []string{me + " ended"}},
		{"the other copy has ended before", ended, hidden, []string{atA, atMe}, []string{sessionA + " ended"}},
		{"both have ended", ended, ended, []string{atA, atMe}, []string{me + " ended"}},
		{"both are hidden", hidden, hidden, []string{atA, atMe}, nil},
	} {
		w := newInboxCase(t, 16)
		p := both()
		w.b.paged(w.b.read.number, &native.SessionCallAnswer[native.SessionMailPage]{RequestID: callID(w.b.read.number), Result: &p}, w.now)
		asked, given, places := w.playsLookups(map[string]string{sessionA: c.a, me: c.own})
		if !slices.Equal(asked, c.asked) || !slices.Equal(given, c.given) {
			t.Errorf("%s: the lookups %q go out and the host gets %q, want %q and %q", c.name, asked, given, c.asked, c.given)
		}
		if places[sessionA] != spotOf(1) || places[me] != spotOf(2) {
			t.Errorf("%s: the receipts name %v, want both copies", c.name, places)
		}
	}
	w := newInboxCase(t, 16)
	p := both()
	later := p
	p.Copies, p.Through = p.Copies[:1], map[string]spot{sessionA: spotOf(1), me: {}}
	w.b.paged(w.b.read.number, &native.SessionCallAnswer[native.SessionMailPage]{RequestID: callID(w.b.read.number), Result: &p}, w.now)
	if _, given, _ := w.playsLookups(map[string]string{sessionA: hidden}); len(given) != 0 {
		t.Fatalf("the host gets %q of a hidden event", given)
	}
	w.b.readsAgain(w.now)
	w.b.next(w.now)
	later.Copies = later.Copies[1:]
	w.b.paged(w.b.read.number, &native.SessionCallAnswer[native.SessionMailPage]{RequestID: callID(w.b.read.number), Result: &later}, w.now)
	if _, given, _ := w.playsLookups(map[string]string{me: message}); !slices.Equal(given, []string{me + " text"}) {
		t.Errorf("once the own mailbox brings the event the host gets %q, want its text", given)
	}
}

func TestInbox_CI2_AnEventThatIsHiddenAfterANotNowHoldsNothingUp(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	comes := func() {
		p := pageOf(2, 1, 2)
		p.Copies[0] = asReference(p.Copies[0])
		w.b.paged(w.b.read.number, &native.SessionCallAnswer[native.SessionMailPage]{RequestID: callID(w.b.read.number), Result: &p}, w.now)
	}
	comes()
	if w.b.next(w.now).lookup == nil {
		t.Fatal("no lookup goes out")
	}
	number := w.b.lookup.number
	text := native.SessionReadOneResult{Status: native.SessionReadOneStatusMessage, Message: &native.SessionMailCopy{Body: "text"}}
	w.b.lookedUp(number, &native.SessionCallAnswer[native.SessionReadOneResult]{RequestID: callID(number), Result: &text}, w.now)
	gives := w.b.next(w.now).gives
	if len(gives) != 1 {
		t.Fatalf("the host gets %+v, want the event", gives)
	}
	w.b.gave(gives[0].key, gives[0].given, false, w.now)
	w.b.said(gives[0].key, gives[0].given, boxNotNow, native.SessionRefuseReason{}, w.now)
	w.b.readsAgain(w.now)
	w.b.next(w.now)
	comes()
	asked, given, places := w.playsLookups(map[string]string{me: native.SessionReadOneStatusNotForYou})
	if want := []string{me + " " + pageOf(2, 2).Copies[0].Body}; len(asked) != 1 || !slices.Equal(given, want) || places[me] != spotOf(2) {
		t.Errorf("once the event is hidden %d lookups go out, the host gets %q, and the receipts name %v: want one lookup, %q and both messages", len(asked), given, places, want)
	}
}

func TestInbox_CI2_AGivenCopyThatIsNotForTheSessionIsSettledAlone(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	p := pageFor(map[string]uint64{sessionA: 1, me: 2}).SessionMailPage
	for _, c := range []native.SessionMailCopy{pageFor(map[string]uint64{sessionA: 1}).with(sessionA, 1).Copies[0], pageOf(2, 2).Copies[0]} {
		p.GivenAgain = append(p.GivenAgain, native.SessionGivenCopy{SessionMailCopy: asReference(c), GivenAt: 1_000})
	}
	w.b.paged(w.b.read.number, &native.SessionCallAnswer[native.SessionMailPage]{RequestID: callID(w.b.read.number), Result: &p}, w.now)
	g := w.b.regiven
	first := w.b.next(w.now).lookup
	if first == nil {
		t.Fatal("no lookup goes out")
	}
	hears := func(status string) {
		r := native.SessionReadOneResult{Status: status}
		if status == native.SessionReadOneStatusMessage {
			r.Message = &native.SessionMailCopy{Body: "text"}
		}
		number := w.b.lookup.number
		w.b.lookedUp(number, &native.SessionCallAnswer[native.SessionReadOneResult]{RequestID: callID(number), Result: &r}, w.now)
	}
	hears(native.SessionReadOneStatusNotForYou)
	if got := g.finished(); len(got) != 1 || got[0].Session != first.Copy.Session || got[0].Seq != first.Copy.Seq {
		t.Errorf("the copies %+v count as finished, want the hidden one alone", got)
	}
	second := w.b.next(w.now).lookup
	if second == nil || second.Copy.Session == first.Copy.Session {
		t.Fatalf("the next lookup is %+v, want the one of the other copy", second)
	}
	hears(native.SessionReadOneStatusMessage)
	if gives := w.b.next(w.now).gives; len(gives) != 1 || len(g.items) != 1 || g.items[0].copy.Body != "text" {
		t.Errorf("the host gets %+v, want the event with its text", gives)
	}
}
