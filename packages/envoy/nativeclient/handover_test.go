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
	if got := w.b.unconfirmed(); len(got) != 0 {
		t.Errorf("after the receipt %q count as not confirmed", got)
	}
	w.answers("A 10")
	w.settles(map[string]spot{sessionA: spotOf(10)})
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
