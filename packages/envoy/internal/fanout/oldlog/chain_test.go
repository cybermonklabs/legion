package oldlog

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/fanouttest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/look"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/route"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

type chainEntry struct {
	fanouttest.FixtureListEntry
	Successor string `json:"successor,omitempty"`
}

type chainLists struct{ fanouttest.FixtureLists }

func (l chainLists) DecodeList(subject string, header map[string][]string, body []byte) (route.ListEntry, error) {
	entry, err := l.FixtureLists.DecodeList(subject, header, body)
	if err != nil {
		return entry, err
	}
	var of chainEntry
	err = json.Unmarshal(body, &of)
	entry.Successor = of.Successor
	return entry, err
}

func (l *memoryLog) end(session, kind, successor string) uint64 {
	l.writes++
	write := fmt.Sprintf("%032x", l.writes)
	body, err := json.Marshal(chainEntry{FixtureListEntry: fanouttest.FixtureListEntry{
		Session: session, Kind: kind, Context: fanouttest.FixtureContext(session), Change: 1, WriteBefore: l.listed[session],
	}, Successor: successor})
	if err != nil {
		l.t.Fatal(err)
	}
	l.listed[session] = write
	return l.add(native.SessionListPrefix+session, map[string][]string{fanouttest.FixtureListWriteHeader: {write}}, body)
}

// logStores knows each session by its entries in the log alone. The names that the unread ones replaced cannot be read.
type logStores struct {
	log    *memoryLog
	leads  map[string][]string
	unread []string
}

func (s logStores) entries(session string) []Listed {
	s.log.mu.Lock()
	defer s.log.mu.Unlock()
	var entries []Listed
	for _, m := range s.log.messages {
		if strings.TrimPrefix(m.Subject, native.SessionListPrefix) != session {
			continue
		}
		entry, err := chainLists{}.DecodeList(m.Subject, m.Header, m.Data)
		if err != nil {
			s.log.t.Error(err)
		}
		entry.Seq, entry.StoredAt = m.Seq, m.StoredAt
		e := Listed{Entry: entry, LogID: memoryLogID}
		if len(entries) > 0 {
			e.Before = entries[0].Entry.Seq
		}
		entries = append([]Listed{e}, entries...)
	}
	return entries
}

func (s logStores) Row(context.Context, string) (native.FanoutRow, error) {
	return native.FanoutRow{}, nil
}

func (s logStores) Recorded(_ context.Context, session string, _ look.Ancestry) ([]Listed, error) {
	entries := s.entries(session)
	return entries[:min(len(entries), 2)], nil
}

func (s logStores) Leads(_ context.Context, session string) ([]string, error) {
	if slices.Contains(s.unread, session) {
		return nil, ErrListUnreadable
	}
	return s.leads[session], nil
}

func (s logStores) Marked(session string, mark native.FanoutBehind) (route.ListEntry, error) {
	return chainLists{}.DecodeList(session, map[string][]string{fanouttest.FixtureListWriteHeader: {mark.ListWriteID}}, mark.List)
}

func (s logStores) Entry(_ context.Context, seq uint64) (Listed, error) {
	s.log.mu.Lock()
	session := strings.TrimPrefix(s.log.messages[seq-1].Subject, native.SessionListPrefix)
	s.log.mu.Unlock()
	entries := s.entries(session)
	return entries[slices.IndexFunc(entries, func(e Listed) bool { return e.Entry.Seq == seq })], nil
}

func (s logStores) First(context.Context) (uint64, error) { return 1, nil }

func (s logStores) Ancestry(context.Context) (look.Ancestry, error) {
	id, _ := look.ParseIdentity(memoryLogID)
	return look.Ancestry{Now: id}, nil
}

func TestAPassKeepsMailOfAChainThatLeadsNowhereInItsSessionsMailbox(t *testing.T) {
	a, b, c := sessionOf(0, 0), sessionOf(1, 0), sessionOf(2, 0)
	for _, row := range []struct {
		name          string
		before, after func(l *memoryLog)
		leads         map[string][]string
	}{
		{"the next one's own handover is older", func(l *memoryLog) { l.end(b, route.EntryHandover, c) }, func(*memoryLog) {}, map[string][]string{b: {a}, c: {b}}},
		{"the next one is back on the old path", func(l *memoryLog) { l.end(b, route.EntryMoveBackEnd, "") }, func(*memoryLog) {}, map[string][]string{b: {a}}},
		{"the one behind the next is back on the old path", func(l *memoryLog) { l.end(c, route.EntryMoveBackEnd, "") }, func(l *memoryLog) { l.end(b, route.EntryHandover, c) }, map[string][]string{b: {a}, c: {b, a}}},
	} {
		for _, from := range []string{"before the handover", "behind it"} {
			t.Run(row.name+", from "+from, func(t *testing.T) {
				r := newPassRig(t, Config{})
				r.d.Lists, r.d.History = chainLists{}, NewWalker(logStores{log: r.log, leads: row.leads})
				listed := r.log.list(a)
				r.log.list(b)
				r.log.list(c)
				row.before(r.log)
				want := []uint64{r.log.mail(a)}
				handed := r.log.end(a, route.EntryHandover, b)
				row.after(r.log)
				want = append(want, r.log.mail(a), r.log.mail(a))
				if from == "behind it" {
					want, listed = want[1:], handed
				}
				r.slice.applied = uint64(len(r.log.messages))
				r.join(a, r.log.markAt(want[0], listed, native.FanoutBehindMailWaited), 1)
				r.run()
				r.until("the session to be live", r.isLive(a))
				if got := r.slice.seqs(a); !slices.Equal(got, want) {
					t.Errorf("the pass gave %s its messages %v, want %v", a, got, want)
				}
				if v := r.Values(); v.Passes != 1 {
					t.Errorf("it took %d passes, want the one that reads the handover", v.Passes)
				}
			})
		}
	}
}

// namesFrom is a record that names the sessions behind a session from the handover at a number on.
type namesFrom struct {
	before, after History
	handed        uint64
	asked         []string
}

func (n *namesFrom) At(ctx context.Context, session string, mark native.FanoutBehind) ([]route.ListEntry, error) {
	n.asked = append(n.asked, session)
	if mark.LogSeq <= n.handed {
		return n.before.At(ctx, session, mark)
	}
	return n.after.At(ctx, session, mark)
}

func TestAPassReadsTheNamesBehindAHandoverToItsSession(t *testing.T) {
	old, middle, next := sessionOf(1, 0), sessionOf(2, 0), sessionOf(0, 0)
	r := newPassRig(t, Config{})
	listed := r.log.list(next)
	r.log.list(old)
	r.log.list(middle)
	r.log.end(old, route.EntryHandover, middle)
	want := []uint64{r.log.mail(next)}
	handed := r.log.end(middle, route.EntryHandover, next)
	want = append(want, r.log.mail(old), r.log.mail(middle), r.log.mail(next))
	r.d.Lists = chainLists{}
	history := &namesFrom{
		before: NewWalker(logStores{log: r.log}), after: NewWalker(logStores{log: r.log, leads: map[string][]string{next: {middle, old}, middle: {old}}}), handed: handed,
	}
	r.d.History = history
	r.slice.applied = uint64(len(r.log.messages))
	r.join(next, r.log.markAt(want[0], listed, native.FanoutBehindMailWaited), 1)
	r.run()
	r.until("the session to be live", r.isLive(next))
	if got := r.slice.seqs(next); !slices.Equal(got, want) {
		t.Errorf("the pass gave %s its messages %v, want %v", next, got, want)
	}
	if want := []string{next, middle}; !slices.Equal(history.asked, want) {
		t.Errorf("the pass asked for the lists of %v, want %v: the record of the successor can name a thousand others", history.asked, want)
	}
}

func TestAPassTellsItsSessionOnceOfNamesBehindHandoversThatItCannotRead(t *testing.T) {
	first, second, next := sessionOf(1, 0), sessionOf(2, 0), sessionOf(0, 0)
	r := newPassRig(t, Config{})
	listed := r.log.list(next)
	r.log.list(first)
	r.log.list(second)
	start := r.log.mail(next)
	want := []string{fmt.Sprint(start), native.FanoutGapChainNotReadable}
	for _, session := range []string{first, second} {
		r.log.end(session, route.EntryHandover, next)
		want = append(want, fmt.Sprint(r.log.mail(session)))
	}
	told := toldSlice{memorySlice: r.slice, reasons: map[string][]string{}}
	r.d.Lists, r.d.Slice = chainLists{}, told
	r.d.History = NewWalker(logStores{log: r.log, unread: []string{first, second}})
	r.slice.applied = uint64(len(r.log.messages))
	r.join(next, r.log.markAt(start, listed, native.FanoutBehindMailWaited), 1)
	r.run()
	r.until("the session to be live", r.isLive(next))
	if got := told.reasons[next]; !slices.Equal(got, want) {
		t.Errorf("the successor of two sessions with unreadable records was handed %v, want %v", got, want)
	}
}

func TestTheListsAtANumberFollowTheSessionsHandover(t *testing.T) {
	const a, b, c, d = "session-a", "session-b", "session-c", "session-d"
	handed := func(from string, seq, before uint64, to string) Listed {
		return listed(from, seq, before).with(func(e *Listed) { e.Entry.Kind, e.Entry.Successor = route.EntryHandover, to })
	}
	for _, row := range []struct {
		name    string
		entries []Listed
		leads   []string
		at      uint64
		want    []string
	}{
		{"along the chain", []Listed{listed(c, 5, 0), handed(b, 10, 0, c), handed(a, 20, 0, b)}, nil, 25, []string{a, b, c}},
		{"and not for a later handover", []Listed{listed(b, 5, 0), listed(a, 10, 0), handed(a, 30, 10, b)}, nil, 25, []string{a}},
		{"through a name that it replaced", []Listed{listed(d, 5, 0), handed(a, 20, 0, b), handed(b, 22, 0, d)}, []string{b}, 25, []string{a, b, d}},
		{"once around a circle", []Listed{handed(a, 10, 0, b), handed(b, 20, 0, a)}, []string{b}, 25, []string{a, b}},
	} {
		stores := newListStores(row.entries...)
		stores.leads[a] = row.leads
		entries, err := NewWalker(stores).At(t.Context(), a, native.FanoutBehind{LogID: present, LogSeq: row.at})
		var got []string
		for _, e := range entries {
			got = append(got, e.Session)
		}
		if err != nil || !slices.Equal(got, row.want) {
			t.Errorf("%s: at message %d there are lists of %v (%v), want %v", row.name, row.at, got, err, row.want)
		}
	}
}
