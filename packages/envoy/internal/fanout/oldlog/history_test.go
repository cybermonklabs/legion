package oldlog

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/look"
	"github.com/sjawhar/envoy/internal/fanout/route"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	present = "stream2.loss2"
	former  = "stream2.loss1"
)

type listStores struct {
	log      map[uint64]Listed
	first    uint64
	rows     map[string]native.FanoutRow
	recorded map[string][]Listed
	leads    map[string][]string
	reads    []uint64
	failing  error
}

func (s *listStores) Row(_ context.Context, session string) (native.FanoutRow, error) {
	return s.rows[session], nil
}

func (s *listStores) Recorded(_ context.Context, session string, _ look.Ancestry) ([]Listed, error) {
	return s.recorded[session], s.failing
}

func (s *listStores) Leads(_ context.Context, session string) ([]string, error) {
	return s.leads[session], nil
}

func (s *listStores) Marked(session string, mark native.FanoutBehind) (route.ListEntry, error) {
	return fanouttest.FixtureLists{}.DecodeList(session, map[string][]string{fanouttest.FixtureListWriteHeader: {mark.ListWriteID}}, mark.List)
}

func (s *listStores) Entry(_ context.Context, seq uint64) (Listed, error) {
	s.reads = append(s.reads, seq)
	entry, ok := s.log[seq]
	if !ok {
		return Listed{}, nats.ErrMsgNotFound
	}
	return entry, nil
}

func (s *listStores) First(context.Context) (uint64, error) { return s.first, nil }

func (s *listStores) Ancestry(context.Context) (look.Ancestry, error) {
	return look.Ancestry{Now: look.Identity{Stream: "stream2", Loss: "loss2"}, LossBefore: "loss1", LossThrough: 20}, nil
}

func listed(session string, seq, before uint64, topics ...string) Listed {
	e := Listed{LogID: present, Before: before, Entry: route.ListEntry{
		Session: session, Kind: route.EntryList, Topics: topics, Rights: fanouttest.FixtureRights("context"), Change: 1, Seq: seq, WriteID: fmt.Sprintf("write-%d", seq),
	}}
	if before != 0 {
		e.Entry.WriteBefore = fmt.Sprintf("write-%d", before)
	}
	return e
}

func (e Listed) with(set func(*Listed)) Listed {
	set(&e)
	return e
}

func newListStores(entries ...Listed) *listStores {
	s := &listStores{log: map[uint64]Listed{}, first: 1, rows: map[string]native.FanoutRow{}, recorded: map[string][]Listed{}, leads: map[string][]string{}}
	for _, e := range entries {
		session := e.Entry.Session
		s.log[e.Entry.Seq] = e
		s.recorded[session] = append([]Listed{e}, s.recorded[session]...)
		if len(s.recorded[session]) > 2 {
			s.recorded[session] = s.recorded[session][:2]
		}
	}
	return s
}

func named(e Listed) *native.FanoutListEntry {
	return &native.FanoutListEntry{LogSeq: e.Entry.Seq, WriteID: e.Entry.WriteID, FirstSeq: first(e), LogID: e.LogID, StoredAt: 1}
}

func told(entries []route.ListEntry) []string {
	var got []string
	for _, e := range entries {
		got = append(got, fmt.Sprintf("%s: %v from %d, first %d", e.Session, e.Topics, e.Seq, e.FirstSeq))
	}
	return got
}

// The session left its old path at message 50, and its first list stands at 53.
func TestAnEntryKeepsItsOwnNumberBesideTheOneFromWhichItCounts(t *testing.T) {
	const s = "session-a"
	moved := listed(s, 53, 0, "T").with(func(e *Listed) { e.From = look.Known{LogID: present, Seq: 50} })
	stores := newListStores(moved)
	stores.rows[s] = native.FanoutRow{FromChange: moved.Entry.Change}
	entries, err := NewWalker(stores).At(t.Context(), s, native.FanoutBehind{LogID: present, LogSeq: 52})
	if err != nil || len(entries) != 1 || entries[0].Seq != 51 || entries[0].OwnSeq != 53 {
		t.Errorf("the list of a session that moved at message 50 is %+v (%v), want it to count from 51 and to stand at 53", entries, err)
	}
}

func TestTheListAtAnOldNumberIsTheOneThatCountedThere(t *testing.T) {
	const s = "session-a"
	five := func() []Listed {
		return []Listed{listed(s, 10, 0, "T"), listed(s, 20, 10, "T", "U"), listed(s, 30, 20, "V"), listed(s, 40, 30, "W"), listed(s, 50, 40, "X")}
	}
	renewed := listed(s, 30, 10, "T").with(func(e *Listed) { e.Entry.FirstSeq = 10 })
	for _, row := range []struct {
		name   string
		stores func() *listStores
		at     uint64
		want   []string
		reads  int
	}{
		{"the newest of the record", func() *listStores { return newListStores(five()...) }, 55, []string{"session-a: [X] from 50, first 50"}, 0},
		{"the one before it", func() *listStores { return newListStores(five()...) }, 45, []string{"session-a: [W] from 40, first 40"}, 0},
		{"two below the newest of the record", func() *listStores { return newListStores(five()...) }, 25, []string{"session-a: [T U] from 20, first 20"}, 2},
		{"below the list that added a topic", func() *listStores { return newListStores(five()...) }, 15, []string{"session-a: [T] from 10, first 10"}, 3},
		{"before the first list", func() *listStores { return newListStores(five()...) }, 5, nil, 3},
		{"an entry at the number itself is left to the reading", func() *listStores { return newListStores(five()...) }, 40, []string{"session-a: [V] from 30, first 30"}, 1},
		{"a renewal counts from its first writing", func() *listStores {
			stores := newListStores(renewed)
			stores.first = 12
			return stores
		}, 15, []string{"session-a: [T] from 10, first 10"}, 0},
		{"a renewal at the number itself, whose first writing has ended", func() *listStores {
			stores := newListStores(renewed)
			stores.first = 12
			return stores
		}, 30, []string{"session-a: [T] from 10, first 10"}, 1},
		{"what the slice had accepted before a broken chain", func() *listStores {
			broken := listed(s, 30, 20, "V").with(func(e *Listed) { e.Entry.WriteBefore = "write-lost" })
			stores := newListStores(broken)
			stores.log[20] = listed(s, 20, 0, "U")
			stores.rows[s] = native.FanoutRow{List: named(broken), PreviousList: named(stores.log[20])}
			return stores
		}, 30, []string{"session-a: [U] from 20, first 20"}, 1},
		{"a row above the record", func() *listStores {
			stores := newListStores(five()[:2]...)
			stores.log[30] = five()[2]
			stores.rows[s] = native.FanoutRow{List: named(five()[2]), PreviousList: named(five()[1])}
			return stores
		}, 35, []string{"session-a: [V] from 30, first 30"}, 1},
		{"a lost list under a number that is used again", func() *listStores {
			stores := newListStores(listed(s, 15, 0, "T").with(func(e *Listed) { e.LogID = former }), listed(s, 25, 15, "U").with(func(e *Listed) { e.LogID = former }))
			delete(stores.log, 25)
			return stores
		}, 28, []string{"session-a: [T] from 15, first 15"}, 0},
		{"a moved session's first list counts from its capped start", func() *listStores {
			stores := newListStores(listed(s, 10, 0, "T"), listed(s, 57, 10, "U").with(func(e *Listed) {
				e.Entry.Change, e.From = 2, look.Known{LogID: former, Seq: 50}
			}))
			stores.rows[s] = native.FanoutRow{FromChange: 2}
			return stores
		}, 25, []string{"session-a: [U] from 21, first 57"}, 0},
		{"the message at the capped start is the older list's", func() *listStores {
			stores := newListStores(listed(s, 10, 0, "T"), listed(s, 57, 10, "U").with(func(e *Listed) {
				e.Entry.Change, e.From = 2, look.Known{LogID: former, Seq: 50}
			}))
			stores.rows[s] = native.FanoutRow{FromChange: 2}
			return stores
		}, 20, []string{"session-a: [T] from 10, first 10"}, 0},
		{"a moved session's later list counts from its own number", func() *listStores {
			from := func(e *Listed) { e.Entry.Change, e.From = 2, look.Known{LogID: present, Seq: 50} }
			stores := newListStores(listed(s, 57, 0, "T").with(from), listed(s, 60, 57, "T", "U").with(from))
			stores.rows[s] = native.FanoutRow{FromChange: 2}
			return stores
		}, 55, []string{"session-a: [T] from 51, first 57"}, 0},
		{"a moved session's second renewal counts from the same start, which its first one took", func() *listStores {
			from := func(e *Listed) { e.Entry.Change, e.Entry.FirstSeq, e.From = 2, 57, look.Known{LogID: present, Seq: 50} }
			stores := newListStores(listed(s, 80, 0, "T", "U").with(from))
			stores.rows[s] = native.FanoutRow{FromChange: 2, FromListLogSeq: 70}
			return stores
		}, 55, []string{"session-a: [T U] from 51, first 57"}, 0},
		{"a moved session that comes back with the same start counts from its new list alone", func() *listStores {
			from := func(e *Listed) { e.Entry.Change, e.From = 2, look.Known{LogID: present, Seq: 50} }
			stores := newListStores(listed(s, 80, 0, "T", "U").with(from))
			stores.rows[s] = native.FanoutRow{FromChange: 2, FromListLogSeq: 57}
			return stores
		}, 75, nil, 0},
		{"a session that never had a list", func() *listStores { return newListStores() }, 25, nil, 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			stores := row.stores()
			entries, err := NewWalker(stores).At(t.Context(), s, native.FanoutBehind{LogID: present, LogSeq: row.at})
			if err != nil {
				t.Fatalf("no list at message %d: %v", row.at, err)
			}
			if got := told(entries); !slices.Equal(got, row.want) {
				t.Fatalf("the lists at message %d are %q, want %q", row.at, got, row.want)
			}
			if len(stores.reads) != row.reads {
				t.Errorf("the walk read messages %v, want %d reads", stores.reads, row.reads)
			}
		})
	}
}

func TestAMarksListAndTheChainsOfOtherNames(t *testing.T) {
	const a, b, c = "session-a", "session-b", "session-c"
	handed := func(from string, seq, before uint64, to string) Listed {
		return listed(from, seq, before).with(func(e *Listed) { e.Entry.Kind, e.Entry.Successor = route.EntryHandover, to })
	}
	stores := newListStores(listed(a, 5, 0), listed(b, 6, 0), listed(c, 7, 0), handed(a, 10, 5, b), handed(b, 20, 6, c))
	stores.leads[b] = []string{a}
	entries, err := NewWalker(stores).At(t.Context(), b, native.FanoutBehind{LogID: present, LogSeq: 15})
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 || entries[0].Session != b || entries[0].Kind != route.EntryList || entries[1].Session != a || entries[1].Kind != route.EntryHandover {
		t.Fatalf("at message 15 the chain is %+v, want the list of %s and the handover of %s", entries, b, a)
	}

	const storedAt = 600
	stores = newListStores(listed(a, 60, 0, "T").with(func(e *Listed) { e.Entry.StoredAt = storedAt }), listed(a, 61, 60, "T", "U"))
	mark := native.FanoutBehind{
		LogID: present, LogSeq: 52, List: listBody(t, a, ""), ListLogSeq: 60, ListLogID: present, ListWriteID: "write-60", ListCountFrom: 50, Change: 1,
	}
	for _, row := range []struct {
		name string
		set  func(*native.FanoutBehind)
		want []string
	}{
		{"a mark's list counts from the mark's own position", func(*native.FanoutBehind) {}, []string{"session-a: [] from 50, first 60"}},
		{"a lost mark's list does not", func(m *native.FanoutBehind) { m.ListLogID = former }, nil},
		{"nor one that counts from a later number", func(m *native.FanoutBehind) { m.ListCountFrom = 60 }, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			mark := mark
			row.set(&mark)
			entries, err := NewWalker(stores).At(t.Context(), a, mark)
			if got := told(entries); err != nil || !slices.Equal(got, row.want) {
				t.Fatalf("the lists at message 52 are %q (%v), want %q", got, err, row.want)
			}
			if row.want != nil && entries[0].StoredAt != storedAt {
				t.Errorf("the mark's list was stored at %d, want %d as its record says, since a list ends by its age", entries[0].StoredAt, storedAt)
			}
		})
	}
}

func TestAMarksListEndsAlsoWhereItHasLeftTheLog(t *testing.T) {
	const s = "session-a"
	old, next := listed(s, 60, 0, "T").with(func(e *Listed) { e.Entry.StoredAt = 600 }), listed(s, 90, 0, "T")
	mark := native.FanoutBehind{
		LogID: present, LogSeq: 72, List: listBody(t, s, ""), ListLogSeq: 60, ListLogID: present, ListWriteID: "write-60", ListCountFrom: 60, Change: 1,
	}
	renewed, last := listed(s, 90, 60, "T"), listed(s, 120, 90, "T")
	for _, row := range []struct {
		name   string
		log    []Listed
		newest Listed
		row    native.FanoutRow
		stored int64
		ended  bool
	}{
		{"the log holds it", []Listed{old}, next, native.FanoutRow{List: named(next)}, 600, false},
		{"the row names it", nil, next, native.FanoutRow{List: named(next), PreviousList: named(old)}, named(old).StoredAt, false},
		{"the next entry names it", nil, renewed, native.FanoutRow{List: named(renewed)}, 0, false},
		{"an entry before the newest names it", []Listed{renewed}, last, native.FanoutRow{List: named(last)}, 0, false},
		{"no entry does", nil, next, native.FanoutRow{List: named(next)}, 0, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			stores := newListStores(row.newest)
			for _, e := range row.log {
				stores.log[e.Entry.Seq] = e
			}
			stores.rows[s] = row.row
			entries, err := NewWalker(stores).At(t.Context(), s, mark)
			var unread *UnreadError
			if !row.ended {
				if err != nil || len(entries) != 1 || entries[0].StoredAt != row.stored {
					t.Fatalf("the mark's list is %+v (%v), want it stored at %d", entries, err, row.stored)
				}
				return
			}
			if !errors.As(err, &unread) || !errors.Is(err, ErrListAged) || len(entries) != 0 || unread.Next == nil || unread.Next.Seq != 90 {
				t.Fatalf("the mark's list is %+v (%v), want none, ended by its age, and the next one at 90", entries, err)
			}
		})
	}
}

func TestAWalkThatEndsAnswersWhyAndGuessesNoList(t *testing.T) {
	const s, other = "session-a", "session-b"
	stores := newListStores(listed(s, 10, 0, "T"), listed(s, 20, 10, "U"), listed(s, 30, 20, "V"), listed(s, 40, 30, "W"))
	delete(stores.log, 20)
	for _, row := range []struct {
		name  string
		first uint64
		put   *Listed
		cause error
	}{
		{"by age", 25, nil, ErrListAged},
		{"at a number without a message", 5, nil, ErrListUnreadable},
		{"at another entry", 5, new(listed(s, 20, 10, "X").with(func(e *Listed) { e.Entry.WriteID = "write-other" })), ErrListUnreadable},
		{"at another session's entry", 5, new(listed(other, 20, 0, "X")), ErrListUnreadable},
	} {
		t.Run(row.name, func(t *testing.T) {
			stores.first = row.first
			if row.put != nil {
				stores.log[20] = *row.put
			}
			entries, err := NewWalker(stores).At(t.Context(), s, native.FanoutBehind{LogID: present, LogSeq: 25})
			var unread *UnreadError
			if !errors.As(err, &unread) || !errors.Is(err, row.cause) || len(entries) != 0 {
				t.Fatalf("the walk gave %q and %v, want no list and %v", told(entries), err, row.cause)
			}
			if unread.Next == nil || unread.Next.Seq != 30 || !slices.Equal(unread.Unread(), []string{s}) {
				t.Fatalf("the answer names %v and its next list %+v, want %s and the list at 30", unread.Unread(), unread.Next, s)
			}
		})
	}
	stores.failing = errors.New("the records do not answer")
	var unread *UnreadError
	if _, err := NewWalker(stores).At(t.Context(), s, native.FanoutBehind{LogID: present, LogSeq: 25}); !errors.Is(err, stores.failing) || errors.As(err, &unread) {
		t.Fatalf("a store without an answer gave %v, want its own error", err)
	}
}

type unreadHistory struct {
	fixtureHistory
	names []string
	next  *route.ListEntry
}

func (h unreadHistory) At(ctx context.Context, session string, mark native.FanoutBehind) ([]route.ListEntry, error) {
	entries, err := h.fixtureHistory.At(ctx, session, mark)
	if err != nil || !slices.Contains(h.names, session) {
		return entries, err
	}
	if h.next != nil {
		entries = nil
	}
	return entries, &UnreadError{Session: session, Names: map[string]error{"session-before": ErrListAged}, Next: h.next}
}

type toldSlice struct {
	*memorySlice
	reasons map[string][]string
}

func (s toldSlice) Owed(session string, turn uint64, m route.Message, copies []route.Copy, done func(error)) {
	s.mu.Lock()
	for _, c := range copies {
		reason := fmt.Sprint(m.Seq)
		if gap, err := native.DecodeFanoutGap(c.Body); c.Kind == native.SessionLiveGap && err == nil {
			reason = gap.Reason
		}
		s.reasons[session] = append(s.reasons[session], reason)
	}
	s.mu.Unlock()
	s.memorySlice.Owed(session, turn, m, copies, done)
}

func TestAPassTellsAChainThatItCannotReadOnceBeforeTheFirstCopy(t *testing.T) {
	for _, row := range []struct {
		name string
		next bool
		want []string
	}{
		{"by the session's own list", false, []string{native.FanoutGapChainNotReadable, "3", "5"}},
		{"by its next list, and no mail by none", true, []string{native.FanoutGapChainNotReadable}},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newPassRig(t, Config{Unwritten: 2})
			name, other := sessionOf(0, 0), sessionOf(0, 1)
			listed, mail := r.exchange(name, other, 2)
			history := unreadHistory{fixtureHistory: r.history, names: []string{name}}
			if row.next {
				history.next = &route.ListEntry{Session: name, Kind: route.EntryList, Rights: fanouttest.FixtureRights(fanouttest.FixtureContext(name)), Change: 1, Seq: 99}
			}
			told := toldSlice{memorySlice: r.slice, reasons: map[string][]string{}}
			r.d.History, r.d.Slice = history, told
			r.join(name, r.log.markAt(mail[name][0], listed[0], native.FanoutBehindMailWaited), 1)
			r.join(other, r.log.markAt(mail[other][0], listed[1], native.FanoutBehindMailWaited), 1)
			r.run()
			r.until("both sessions to be live", r.isLive(name, other))
			if got := told.reasons[name]; !slices.Equal(got, row.want) {
				t.Errorf("a session whose chain cannot be read was handed %v, want %v", got, row.want)
			}
			if got, want := told.reasons[other], []string{fmt.Sprint(mail[other][0]), fmt.Sprint(mail[other][1])}; !slices.Equal(got, want) {
				t.Errorf("a session on the same pass was handed %v, want %v", got, want)
			}
		})
	}
}
