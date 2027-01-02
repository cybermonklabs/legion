package rolemovetest_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/rolemove"
	"github.com/sjawhar/envoy/internal/rolemovetest"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/rolelease"
)

var (
	start   = time.Date(2027, 1, 2, 3, 0, 0, 0, time.UTC)
	builder = rolelease.Role{Project: "ACME", Name: "builder"}
)

const session = "019b7a2e-0000-7000-8000-000000000001"

func newWorld() *rolemovetest.World { return rolemovetest.New(func() time.Time { return start }) }

func says(t *testing.T, what string, got rolemove.WriteResult, want rolemove.WriteState) uint64 {
	t.Helper()
	if got.State != want {
		t.Fatalf("%s: %+v, want the state %d", what, got, want)
	}
	return got.Revision
}

func TestEachStoreOfTheRecordsComparesItsOwnRevision(t *testing.T) {
	t.Parallel()
	w := newWorld()
	w.Notes.Put(1, bus.RoleGroupRest, roles.Group{Side: roles.GroupListener, Number: 1})
	read := w.Notes.Read(t.Context()).Rest
	if read[0].Revision == read[1].Revision {
		t.Fatal("the test needs two revisions that differ")
	}
	write := func(store int, revision, number uint64) rolemove.WriteResult {
		return w.Notes.Write(t.Context(), rolemove.NoteWrite{
			Group: bus.RoleGroupRest, Store: store, Revision: revision, Record: roles.Group{Side: roles.GroupListener, Number: number},
		})
	}
	says(t, "the first store", write(0, read[0].Revision, 20), rolemove.WriteDone)
	says(t, "the first store over an old revision", write(0, read[0].Revision, 21), rolemove.WriteRefused)
	says(t, "the second store over the first one's revision", write(1, read[0].Revision, 20), rolemove.WriteRefused)
	says(t, "the second store", write(1, read[1].Revision, 20), rolemove.WriteDone)
}

func cutoffs(t *testing.T, s *rolemovetest.Side, store rolemove.Store, numbers ...uint64) uint64 {
	t.Helper()
	revision := s.Cutoff(store).Revision
	for _, number := range numbers {
		revision = says(t, fmt.Sprintf("cutoff %d", number), s.WriteCutoff(t.Context(), rolemove.CutoffWrite{Store: store, Number: number, Over: revision}), rolemove.WriteDone)
	}
	return revision
}

func TestAWriteBehindANewerCutoffIsRefused(t *testing.T) {
	t.Parallel()
	w := newWorld()
	message := rolemovetest.NewMessage(builder, session, "m1", start)
	copied := message
	copied.Record.Move, copied.Name, copied.Store = 20, "m1", w.Service.MailStore(builder)
	lease := rolelease.Lease{Role: builder, Epoch: 8, Holder: &rolelease.Holder{Session: session, ClaimedAt: start}}
	holders, mail := w.Service.HolderStore(), w.Service.MailStore(builder)
	ownHolders := rolemove.OwnCutoff{Store: holders, Number: 20, Revision: cutoffs(t, w.Service, holders, 20, 20, 20)}
	ownMail := rolemove.OwnCutoff{Store: mail, Number: 20, Revision: cutoffs(t, w.Service, mail, 20)}
	w.Fate = func(rolemove.Action) rolemovetest.Fate { return rolemovetest.Late }
	says(t, "the holder", w.Service.WriteHolder(t.Context(), rolemove.HolderWrite{Cutoff: ownHolders, Holder: rolemove.Holder{Lease: lease}}), rolemove.WriteUnknown)
	says(t, "the copy", w.Service.WriteCopy(t.Context(), rolemove.CopyWrite{Cutoff: ownMail, Message: copied}), rolemove.WriteUnknown)
	w.Fate = nil
	cutoffs(t, w.Service, holders, 22)
	cutoffs(t, w.Service, mail, 22)
	says(t, "the late holder", w.Land(0), rolemove.WriteRefused)
	says(t, "the late copy", w.Land(0), rolemove.WriteRefused)
	if h, _ := w.Service.Holder(builder); h.Lease.Holder != nil || len(w.Service.Mail()) != 0 {
		t.Fatalf("a late write stands: %+v, %+v", h, w.Service.Mail())
	}
	says(t, "a send behind the old cutoff", w.Service.Send(message, ownMail.Revision), rolemove.WriteRefused)
	says(t, "a cutoff over the old one", w.Service.WriteCutoff(t.Context(), rolemove.CutoffWrite{Store: mail, Number: 23, Over: ownMail.Revision}), rolemove.WriteRefused)
}

func TestTheLeasesKeepThreeValuesOfACutoff(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		written []uint64
		shows   uint64
	}{
		"one write over an older one": {[]uint64{19, 19, 19, 21}, 19},
		"three writes":                {[]uint64{19, 19, 19, 21, 21, 21}, 21},
	} {
		w := newWorld()
		store := w.Service.HolderStore()
		cutoffs(t, w.Service, store, c.written...)
		w.Service.LoseCutoff(store)
		if got := w.Service.Cutoff(store).Number; got != c.shows {
			t.Errorf("%s: after a loss %d stands, want %d", name, got, c.shows)
		}
	}
	w := newWorld()
	store := w.Listener.HolderStore()
	cutoffs(t, w.Listener, store, 19, 21)
	w.Listener.LoseCutoff(store)
	if got := w.Listener.Cutoff(store); got.Revision != 0 {
		t.Errorf("the listener's records keep one value, and %+v stands", got)
	}
}

func TestAnUnansweredRecordCanStillArrive(t *testing.T) {
	t.Parallel()
	w := newWorld()
	read := w.Notes.Read(t.Context()).Rest[0]
	record := roles.Group{Side: roles.GroupListener, Number: 20}
	w.Fate = func(rolemove.Action) rolemovetest.Fate { return rolemovetest.Late }
	write := rolemove.NoteWrite{Group: bus.RoleGroupRest, Revision: read.Revision, Record: record}
	says(t, "the write", w.Notes.Write(t.Context(), write), rolemove.WriteUnknown)
	if got := w.Notes.Group(bus.RoleGroupRest).Number; got != 1 {
		t.Fatalf("number %d stands before the write has arrived", got)
	}
	says(t, "the late write", w.Land(0), rolemove.WriteDone)
	if got := w.Notes.Group(bus.RoleGroupRest).Number; got != 20 {
		t.Fatalf("number %d stands", got)
	}
}

func TestEachSideRefusesWhatItNeverTakes(t *testing.T) {
	t.Parallel()
	w := newWorld()
	for name, got := range map[string]rolemove.WriteResult{
		"a delete in the log":     w.Listener.Delete(t.Context(), rolemove.MailDelete{}),
		"a notice at the service": w.Service.WriteNotice(t.Context(), rolemove.NoticeWrite{}),
		"a lane at the service":   w.Service.MarkLane(t.Context(), rolemove.LaneWrite{}),
	} {
		if got.State != rolemove.WriteRefused || got.Failure != rolemove.FailureWrongSide {
			t.Errorf("%s: %+v", name, got)
		}
	}
}

// TestAMailboxRefusesACopyThatStandsThere has a copy whose first write had no answer. The log answers the second one as
// done, since it still knows the id.
func TestAMailboxRefusesACopyThatStandsThere(t *testing.T) {
	t.Parallel()
	for is, want := range map[rolelease.Side]rolemove.WriteState{rolelease.SideListener: rolemove.WriteDone, rolelease.SideService: rolemove.WriteRefused} {
		w := newWorld()
		side := w.Side(is)
		store := side.MailStore(builder)
		write := rolemove.CopyWrite{Cutoff: rolemove.OwnCutoff{Store: store, Number: 20, Revision: cutoffs(t, side, store, 20)}, Message: rolemovetest.NewMessage(builder, session, "m1", start)}
		write.Message.Record.Move, write.Message.Name, write.Message.Store = 20, "m1", store
		w.Fate = func(rolemove.Action) rolemovetest.Fate { return rolemovetest.Unanswered }
		says(t, "the first write", side.WriteCopy(t.Context(), write), rolemove.WriteUnknown)
		w.Fate = nil
		says(t, "the second write", side.WriteCopy(t.Context(), write), want)
		if got := side.Mail(); len(got) != 1 {
			t.Errorf("at the %s lie %+v", is, got)
		}
	}
}

func TestACopyThatNoServerCanReadStays(t *testing.T) {
	t.Parallel()
	w := newWorld()
	says(t, "the message", w.Service.Send(rolemovetest.NewMessage(builder, session, "m1", start), 0), rolemove.WriteDone)
	e := w.Service.Mail()[0]
	is := func(x rolemove.Message) bool { return x.StoredID == e.StoredID }
	w.Service.Break(is, true)
	broken := rolemove.Unreadable{Role: builder, StoredID: e.StoredID, Store: e.Store, Sequence: 1, Subject: e.Subject}
	remove := rolemove.MailDelete{Store: e.Store, Subject: e.Subject}
	says(t, "its deletion", w.Service.Delete(t.Context(), remove), rolemove.WriteRefused)
	for range 2 {
		says(t, "its end", w.Service.EndUnread(t.Context(), broken), rolemove.WriteDone)
	}
	says(t, "its deletion after the end", w.Service.Delete(t.Context(), remove), rolemove.WriteRefused)
	if got := w.Listener.Told(); len(got) != 1 || len(w.Service.Mail()) != 1 {
		t.Errorf("the sender heard %+v, and there lie %+v", got, w.Service.Mail())
	}
	w.Service.Take(is)
	says(t, "the end of a copy that is gone", w.Service.EndUnread(t.Context(), broken), rolemove.WriteRefused)
}

func TestAStoreOfTheRecordsThatIsGoneTakesNone(t *testing.T) {
	t.Parallel()
	w := newWorld()
	revision := w.Notes.Read(t.Context()).Rest[1].Revision
	for state, want := range map[rolemove.ReadState]rolemove.WriteState{
		rolemove.ReadMissing: rolemove.WriteRefused, rolemove.ReadUnknown: rolemove.WriteUnknown, rolemove.ReadFound: rolemove.WriteDone,
	} {
		w.Notes.Answer(1, state)
		says(t, fmt.Sprintf("a record into a store in the state %d", state), w.Notes.Write(t.Context(), rolemove.NoteWrite{
			Group: bus.RoleGroupRest, Store: 1, Revision: revision, Record: roles.Group{Side: roles.GroupListener, Number: 20},
		}), want)
	}
}

// TestTheLogShowsAnEndByTheReceiptOrTheNoticeAlone has a lane whose mark lies behind the message, as a mover leaves it.
func TestTheLogShowsAnEndByTheReceiptOrTheNoticeAlone(t *testing.T) {
	t.Parallel()
	message := rolemovetest.NewMessage(builder, session, "m1", start)
	for what, row := range map[string]struct {
		ends bool
		act  func(*rolemovetest.Side)
	}{
		"the mark alone": {false, func(*rolemovetest.Side) {}},
		"the receipt":    {true, func(s *rolemovetest.Side) { s.Take(func(rolemove.Message) bool { return true }) }},
		"the notice": {true, func(s *rolemovetest.Side) {
			notice, _ := rolelease.NoticeOf(message.Record, rolelease.EndExpired)
			s.Tell(notice)
		}},
	} {
		log := newWorld().Listener
		says(t, "the message", log.Send(message, 0), rolemove.WriteDone)
		log.SetLane(rolemove.Lane{Role: builder, Subject: "a lane", Through: log.Mail()[0].Sequence})
		row.act(log)
		read := log.Read(t.Context(), rolemove.ReadRequest{Sent: []rolemove.Sent{{Role: builder, ID: message.StoredID}}})
		if len(read.Messages) > 0 || (len(read.Ended) == 1) != row.ends {
			t.Errorf("with %s the side lists %v and says %v has ended", what, read.Messages, read.Ended)
		}
	}
}
