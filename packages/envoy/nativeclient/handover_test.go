package nativeclient

import (
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

func TestInbox_SU32_IDsFromTheSessionBeforeTakeTheirSlotsOnlyAtTheirTurn(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 4)
	var ids []string
	for seq := uint64(2); seq <= 9; seq++ {
		ids = append(ids, inheritedName(sessionA, seq))
	}
	w.b.takesOver(ids)
	w.page(pageFor(map[string]uint64{sessionA: 10}).with(sessionA, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10).waits())
	w.hears("A 1")
	w.answers("A 1")
	if h := w.b.handled; h == nil || h.MessageID != "A 1" {
		t.Fatalf("the last handled message is %+v, want A 1, since this host has handled no other", h)
	}
	w.settles(nil)
	w.hears("A 1; A 10")
	if got, want := w.b.unconfirmed(), append([]string{"A 1"}, ids...); !slices.Equal(got, want) {
		t.Errorf("after the receipt %q go on, want %q, since the own mailbox can hold them too", got, want)
	}
	w.answers("A 10")
	w.settles(map[string]spot{sessionA: spotOf(10)})
	w.after(2 * time.Second)
	w.page(pageFor(map[string]uint64{sessionA: 10, me: 0}).SessionMailPage)
	w.settles(nil)
	if got := w.b.unconfirmed(); len(got) != 0 {
		t.Errorf("once the own mailbox is read %q go on, want none", got)
	}
}

func TestInbox_SU7_TheIDsThatNoReceiptCoversGoOnToTheNextSession(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	w.b.takesOver([]string{"A 2", "P 7"})
	if got, want := w.b.unconfirmed(), []string{"A 2", "P 7"}; !slices.Equal(got, want) {
		t.Fatalf("before any page %q go on, want %q", got, want)
	}
	w.page(pageFor(map[string]uint64{sessionA: 3, me: 2}).with(sessionA, 1, 2, 3).with(me, 1, 2).SessionMailPage)
	w.hears("A 1; A 3; copy 1; copy 2")
	w.answers(nameOf(2), "A 3")
	if got, want := w.b.unconfirmed(), []string{"A 2", "A 3", "P 7", nameOf(2)}; !slices.Equal(got, want) {
		t.Fatalf("with A 1 and copy 1 open %q go on, want %q", got, want)
	}
	w.answers("A 1")
	w.settles(map[string]spot{sessionA: spotOf(3)})
	if got, want := w.b.unconfirmed(), []string{"P 7", nameOf(2)}; !slices.Equal(got, want) {
		t.Errorf("once a receipt covers A's three %q go on, want %q", got, want)
	}
	w.b.readsAgain(w.now)
	w.pump()
	w.page(pageFor(map[string]uint64{sessionA: 3, me: 2}).with(me, 1, 2).SessionMailPage)
	w.hears("A 1; A 3; copy 1; copy 2")
}

func TestFollows_SU7_NoListGoesBeforeTheSessionBeforeHasSaidWhatItHandled(t *testing.T) {
	t.Parallel()
	r := runsWith(t, savedList(10, topicA))
	r.f.awaitsIDs = true
	r.brings()
	r.now = r.now.Add(time.Minute)
	r.brings()
	r.f.awaitsIDs = false
	r.brings("list start, on l1:10")
}

func TestFollows_SU18_ALateSignInIsEndedByItsOwnID(t *testing.T) {
	t.Parallel()
	for _, run := range []struct {
		name   string
		late   native.SessionListResult
		isMade bool
	}{
		{"it has made a list", storedList("l1", 12, topicA), true},
		{"another program has a list", changedList("l1", 12, topicA), false},
		{"there is no list", noList(), false},
	} {
		t.Run(run.name, func(t *testing.T) {
			r := runsWith(t, savedList(10, topicA))
			r.brings("list start, on l1:10")
			out := r.f.call.number
			r.f.handsOver = true
			r.f.end(r.now.Add(time.Second), time.Second)
			r.brings()
			r.now = r.now.Add(time.Second)
			r.brings()
			if !r.f.ended {
				t.Fatal("no answer has named a list, and the end still waits for one")
			}
			r.f.answered(out, &native.SessionCallAnswer[native.SessionListResult]{Result: &run.late}, r.now)
			if r.f.ended == run.isMade {
				t.Fatalf("after the late answer the end is over %t, want %t", r.f.ended, !run.isMade)
			}
			if !run.isMade {
				r.brings()
				return
			}
			r.brings("list end l1:12")
			r.hears(native.SessionListResult{Status: native.SessionListStatusEnded})
			if !r.f.ended {
				t.Error("the end of the late list is answered, and does not count as over")
			}
		})
	}
}

func TestFollows_SU18_AClearEndsNoListOfAnotherProgram(t *testing.T) {
	t.Parallel()
	for _, run := range []struct {
		name       string
		isSignedIn bool
		want       []string
	}{
		{"this program has made no list", false, nil},
		{"this program has made one before", true, []string{"list end l1:11"}},
	} {
		t.Run(run.name, func(t *testing.T) {
			t.Parallel()
			r := runsWith(t, savedList(10, topicA))
			if run.isSignedIn {
				r = signedInWith(t, topicA)
				r.beats("l1", 11, func(h *followBeat) { h.names = true })
				r.brings("list start, on l1:11")
			} else {
				r.brings("list start, on l1:10")
			}
			r.f.handsOver = true
			r.f.end(r.now.Add(time.Second), time.Second)
			r.hears(changedList("l1", 14, topicA))
			r.brings(run.want...)
		})
	}
}

func TestInbox_SU7_AHandledMessageStaysKnownUntilTheOwnMailboxIsRead(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	w.page(pageFor(map[string]uint64{sessionA: 2, me: 0}).with(sessionA, 1, 2).waits())
	w.answers("A 1")
	w.answers("A 2")
	w.settles(map[string]spot{sessionA: spotOf(2)})
	if got, want := w.b.unconfirmed(), []string{"A 1", "A 2"}; !slices.Equal(got, want) {
		t.Fatalf("before the own mailbox is read %q go on, want %q, since it can hold them too", got, want)
	}
	w.after(2 * time.Second)
	own := pageOf(3, 1, 2, 3)
	own.Copies[1].MessageID = "A 1"
	w.page(own)
	w.hears("A 1; A 2; copy 1; copy 3")
	w.answers(nameOf(1))
	w.answers(nameOf(3))
	w.settles(map[string]spot{me: spotOf(3)})
	if got := w.b.unconfirmed(); len(got) != 0 {
		t.Errorf("once the own mailbox is read and confirmed %q go on, want none", got)
	}
	if _, isKnown := w.b.known["A 2"]; isKnown {
		t.Error("the library still holds the id of a message that the own mailbox does not have")
	}
}

func TestInbox_SU7_AnIDGoesOnUntilAReceiptCoversItInTheOwnMailboxToo(t *testing.T) {
	t.Parallel()
	for _, liesInTheOwn := range []bool{true, false} {
		w := newInboxCase(t, 16)
		w.b.takesOver([]string{"A 1"})
		w.page(pageFor(map[string]uint64{sessionA: 1, me: 0}).with(sessionA, 1).waits())
		w.settles(map[string]spot{sessionA: spotOf(1)})
		if got, want := w.b.unconfirmed(), []string{"A 1"}; !slices.Equal(got, want) {
			t.Fatalf("before the own mailbox is read %q go on, want %q", got, want)
		}
		w.after(2 * time.Second)
		own, want := pageOf(2, 2), []string(nil)
		if liesInTheOwn {
			own = pageOf(2, 1, 2)
			own.Copies[0].MessageID, want = "A 1", []string{"A 1"}
		}
		w.page(own)
		if got := w.b.unconfirmed(); !slices.Equal(got, want) {
			t.Errorf("it lies in the own mailbox too %t: before the receipt of that one %q go on, want %q", liesInTheOwn, got, want)
		}
		w.answers(nameOf(2))
		w.settles(map[string]spot{me: spotOf(2)})
		if got := w.b.unconfirmed(); len(got) != 0 {
			t.Errorf("it lies in the own mailbox too %t: after the last receipt %q go on", liesInTheOwn, got)
		}
	}
}
