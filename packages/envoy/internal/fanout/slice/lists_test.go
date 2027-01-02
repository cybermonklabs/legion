package slice

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/fanout/look"
	"github.com/sjawhar/envoy/internal/fanout/route"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

type countedFrom []route.ListEntry

func (c countedFrom) At(context.Context, string, native.FanoutBehind) ([]route.ListEntry, error) {
	return c, nil
}

var (
	listWrite = strings.Repeat("e", 32)
	// The first list of a session that left its old path at message 50 stands at 52, and message 51 is somebody else's.
	movedList = route.ListEntry{Session: "moved", Kind: route.EntryList, Seq: 52, CountsFrom: 51, FirstSeq: 52, StoredAt: 52, WriteID: listWrite}
)

// startWith is a start from message 50 that has read lists, where the row of each session in rows names the list at 52.
func startWith(lists []StoredList, rows ...string) Start {
	log := look.Identity{Stream: "log"}
	start := Start{
		Place:  native.FanoutPlace{LogID: log.String(), LogSeq: 50, Began: &native.FanoutBegan{LogID: log.String(), LogSeq: 45}},
		Stores: Stores{Log: Store{Ancestry: look.Ancestry{Now: log}}}, Rows: map[string]Row{}, Lists: lists,
	}
	for _, session := range rows {
		start.Rows[session] = Row{Row: native.FanoutRow{List: &native.FanoutListEntry{LogID: log.String(), LogSeq: 52, StoredAt: 52, WriteID: listWrite}}}
	}
	return start
}

func loaded(session string, start Start) (*core, *session) {
	c := New(Config{Slice: topology.FanoutSliceOf(session)}, Dependencies{Wakes: &Wakes{}}).core
	c.load(start)
	return c, c.sessions[session]
}

func TestAListIsNotLookedForAtTheNumberFromWhichItCounts(t *testing.T) {
	takeover := Takeover{History: countedFrom{movedList}}
	for name, read := range map[string]func(*Start) error{
		"the list that a row names": func(s *Start) error { return s.readEarlierLists(t.Context(), Config{}, takeover) },
		"the list to which a handover leads": func(s *Start) error {
			return s.followNamed(t.Context(), Config{}, takeover, route.ListEntry{Kind: route.EntryHandover, Session: "earlier", Seq: 50})
		},
	} {
		start := startWith(nil, "moved")
		if err := read(&start); err != nil || len(start.Lists) != 1 {
			t.Fatalf("%s: the start reads %v (%v), want one list", name, start.Lists, err)
		}
		for _, m := range start.named() {
			if m.Seq != 52 {
				t.Errorf("%s: the start looks for a list at message %d, want it looked for at 52 alone, where it stands", name, m.Seq)
			}
		}
		if !start.reads("moved", *start.Rows["moved"].Row.List) {
			t.Errorf("%s: the start does not know the list at 52 that it has read, so it would read it again", name)
		}
		if named := new(core).accepted(start.Lists[0]); named.LogSeq != 52 {
			t.Errorf("%s: the session's row names a list at message %d, want 52, or the next start looks for it there", name, named.LogSeq)
		}
	}
}

func TestAListFromTheLogAndFromTheHistoryStandsOnce(t *testing.T) {
	fromLog := StoredList{Entry: movedList, Raw: json.RawMessage("{}")}
	fromLog.Entry.CountsFrom = 0
	for name, row := range map[string]struct {
		known []StoredList
		read  bool
	}{
		"the log's copy first":     {known: []StoredList{fromLog}},
		"the history's copy first": {read: true},
	} {
		start := startWith(row.known, "moved")
		if err := start.readEarlierLists(t.Context(), Config{}, Takeover{History: countedFrom{movedList}}); err != nil || len(start.Lists) != len(row.known)+1 {
			t.Fatalf("%s: the start knows %v (%v), want the history's copy behind %d of the log", name, start.Lists, err, len(row.known))
		}
		_, s := loaded("moved", start)
		if row.read {
			s.addList(fromLog)
		}
		if len(s.lists) != 1 || s.lists[0].Raw == nil {
			t.Errorf("%s: the session holds the lists %+v, want the one at 52 once, with its stored text, which a mark needs", name, s.lists)
		}
	}
}

// The list was first written at 40, before the slice's first place at 45, and again at 52, above its place at 50.
func TestANoticeIsOwedForTheListAtItsOwnNumber(t *testing.T) {
	written := route.ListEntry{Session: "renewed", Kind: route.EntryList, Seq: 52, CountsFrom: 40, FirstSeq: 40, StoredAt: 52, WriteID: listWrite}
	c, s := loaded("renewed", startWith([]StoredList{{Entry: written}}))
	if c.rowLost(s, 0) {
		t.Error("the session's missing row counts as lost, and the slice has passed no list of it since its first place")
	}
	c.wakes.oweReadyAgain(s)
	if owed := s.row.ReadyOwed; owed == nil || *owed != (native.FanoutListID{LogSeq: 52, WriteID: listWrite}) {
		t.Errorf("the row owes the notice for the list %+v, want the one at 52: the notice goes out once the place has passed that number", owed)
	}
}
