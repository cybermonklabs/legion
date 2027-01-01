package slice

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

func TestFrontiersWaitForCopyAndRow(t *testing.T) {
	f := newFrontier(native.FanoutPlace{LogID: "log", MailboxID: "mailbox"})
	a := f.add(1, 100, 1)
	b := f.add(2, 200, 1)
	first := f.beginCopy()
	second := f.beginCopy()
	f.stored(second, 2, "log", 2, 200)
	second.row = true
	f.complete(b)
	p := f.place(everyEntry)
	if p.LogSeq != 0 || p.MailboxSeq != 0 || p.NamedSeq != 0 {
		t.Fatalf("unanswered copy passed a frontier: %+v", p)
	}
	f.stored(first, 1, "log", 1, 100)
	p = f.place(everyEntry)
	if p.MailboxSeq != 0 {
		t.Fatalf("rowless copy passed mailbox place: %+v", p)
	}
	first.row = true
	f.complete(a)
	p = f.place(everyEntry)
	if p.LogSeq != 2 || p.LogAt != 200 || p.MailboxSeq != 2 || p.NamedSeq != 2 || p.NamedAt != 200 || p.NamedLogID != "log" {
		t.Fatalf("completed prefix lost its coordinates: %+v", p)
	}
}

func TestMailboxNamedPositionStaysBelowRowlessCopy(t *testing.T) {
	f := newFrontier(native.FanoutPlace{LogID: "log", MailboxID: "mailbox"})
	first, second := f.beginCopy(), f.beginCopy()
	f.stored(first, 3, "log", 8, 800)
	f.stored(second, 5, "log", 20, 2000)
	first.row = true
	p := f.place(everyEntry)
	if p.MailboxSeq != 4 || p.NamedSeq != 8 || p.NamedAt != 800 {
		t.Fatalf("mailbox place named a source above its proven prefix: %+v", p)
	}
}

func TestTheMailboxPlaceStaysAtWhatIsReadWhileTheSliceHolds(t *testing.T) {
	f := newFrontier(native.FanoutPlace{LogID: "log", MailboxID: "mailbox", MailboxSeq: 3})
	f.holding = true
	own := f.beginCopy()
	f.stored(own, 9, "log", 1, 100)
	own.row = true
	if p := f.place(everyEntry); p.MailboxSeq != 3 || p.NamedSeq != 0 {
		t.Fatalf("the slice's own copy at 9 moved the mailbox place to %d and named message %d, with nothing read above 3", p.MailboxSeq, p.NamedSeq)
	}
	f.mail = 7
	if p := f.place(everyEntry); p.MailboxSeq != 7 {
		t.Fatalf("the mailbox place is %d, want the 7 that the slice has read", p.MailboxSeq)
	}
	f.endHold()
	if p := f.place(everyEntry); p.MailboxSeq != 9 || p.NamedSeq != 1 {
		t.Fatalf("after the hold the mailbox place is %d and names message %d, want the slice's own copy 9 of message 1", p.MailboxSeq, p.NamedSeq)
	}
}
