package fanouttest

import (
	"bytes"
	"fmt"
	"reflect"
	"slices"
	"testing"
	"time"
)

// smallFill is a filling of 14 blocks for the window of fillWindow.
var smallFill = FillConfig{Seed: 7, Rows: 40, Blocks: 14, BlockBytes: 8 << 20, Newest: 16 << 20, Rest: time.Second}

// fillWindow is a window of two sets, of sessions whose first copies differ in what they find: three that are
// first quiet before the window, four in it, one that had mail just before its first copy, one that gets its
// only mail after the run and one that never gets any.
func fillWindow(t *testing.T) (*Window, DayCopies) {
	t.Helper()
	sessions, records := fillRecords()
	return fillWindowOf(t, sessions, records)
}

func fillRecords() ([]string, []ReplayRecord) {
	sessions := []string{"lead-0", "lead-1", "lead-2", "window-0", "window-1", "window-2", "window-3", "recent", "later", "never"}
	var records []ReplayRecord
	for _, session := range sessions {
		records = append(records, ReplayRecord{List: &ReplayList{Time: stageDay, Session: session, Kind: ListKind, Topics: []string{"notifications.agent." + session}}})
	}
	send := func(minutes float64, session int) {
		records = append(records, ReplayRecord{Message: &ReplayMessage{Seq: uint64(100 + len(records)), Time: at(minutes), Subject: "notifications.agent." + sessions[session], Source: "agent", DataBytes: 40_000 + 1000*session, To: []int32{int32(session)}}})
	}
	for i := range 300 {
		send(1+float64(i)/1000, 3)
	}
	for session := range 3 {
		send(2, session)
	}
	send(7.5, 7)
	for i, session := range []int{0, 1, 2, 7} {
		send(8.1+float64(i)/10, session)
	}
	for session := 3; session < 7; session++ {
		send(10+float64(session)/10, session)
	}
	send(60, 8)
	return sessions, records
}

func fillWindowOf(t *testing.T, sessions []string, records []ReplayRecord) (*Window, DayCopies) {
	t.Helper()
	a := Arrangement{Name: "fill", From: 10 * time.Minute, Span: 2 * time.Minute, Lead: 2 * time.Minute, Sets: 2, Paced: true, NoConditions: true}
	staged := replayOf(t, sessions, records...)
	day, err := ReadDayCopies(bytes.NewReader(staged.Bytes()))
	if err != nil {
		t.Fatal(err)
	}
	w, err := ReadWindow(staged, a)
	if err != nil {
		t.Fatal(err)
	}
	return w, day
}

func planOf(t *testing.T, cfg FillConfig) *Filling {
	t.Helper()
	w, day := fillWindow(t)
	f, err := PlanFilling(w, day, cfg)
	if err != nil {
		t.Fatalf("PlanFilling: %v", err)
	}
	return f
}

func TestTheSameSeedGivesTheSameFilling(t *testing.T) {
	first, again := planOf(t, smallFill), planOf(t, smallFill)
	if !reflect.DeepEqual(first, again) {
		t.Fatal("two fillings of one seed differ")
	}
	other := smallFill
	other.Seed++
	if of := planOf(t, other); slices.Equal(first.Copies, of.Copies) || slices.Equal(first.Rows, of.Rows) || slices.Equal(first.Replaced, of.Replaced) {
		t.Fatal("another seed gives the same copies or rows")
	}
}

func TestDirectMailAfterAnOwnEndChangesNeitherTheFillingNorWhatTheReplicaKnows(t *testing.T) {
	planned := func(named bool) (*Window, DayCopies, *Filling) {
		sessions, records := fillRecords()
		for _, session := range []string{"ended", "ended-with-no-other-mail"} {
			i := int32(len(sessions))
			sessions = append(sessions, session)
			for minutes, kind := range map[float64]string{0: ListKind, 3: OwnEndKind} {
				records = append(records, ReplayRecord{List: &ReplayList{Time: at(minutes), Session: session, Kind: kind, Topics: []string{"notifications.agent." + session}}})
			}
			for _, minutes := range []float64{2, 4, 7.9, 9, 10.95, 11.5, 61} {
				m := &ReplayMessage{Seq: uint64(1000 + len(records)), Time: at(minutes), Subject: "notifications.agent." + session, Source: "agent", DataBytes: 70_000 + len(records), To: []int32{}}
				if named && minutes > 3 || minutes == 2 && session == "ended" {
					m.To = []int32{i}
				}
				records = append(records, ReplayRecord{Message: m})
			}
		}
		timeOf := func(r ReplayRecord) time.Time {
			if r.List != nil {
				return r.List.Time
			}
			return r.Message.Time
		}
		slices.SortStableFunc(records, func(a, b ReplayRecord) int { return timeOf(a).Compare(timeOf(b)) })
		w, day := fillWindowOf(t, sessions, records)
		f, err := PlanFilling(w, day, smallFill)
		if err != nil {
			t.Fatal(err)
		}
		return w, day, f
	}
	without, copies, filling := planned(false)
	with, copiesWith, fillingWith := planned(true)
	if with.EndedBefore.Messages != 6 {
		t.Fatalf("left out: %+v, want the 3 messages in the load to each of the two sessions", with.EndedBefore)
	}
	if !reflect.DeepEqual(copies, copiesWith) || !reflect.DeepEqual(filling, fillingWith) {
		t.Error("the filling differs where the day names an ended session for its direct mail")
	}
	stores, sent := fillStores{mailboxID: "m", logID: "l"}, slices.Repeat([]int64{1}, len(filling.Sessions))
	if !reflect.DeepEqual(filling.rows(stores, sent), fillingWith.rows(stores, sent)) {
		t.Error("the filled rows differ where the day names an ended session for its direct mail")
	}
	if start := at(0); !reflect.DeepEqual(without.Known(start), with.Known(start)) {
		t.Errorf("the replica knows the newest copies %v, want %v", with.Known(start), without.Known(start))
	}
	with.EndedBefore = EndedBefore{}
	if !reflect.DeepEqual(without, with) {
		t.Error("the window differs where the day names an ended session for its direct mail")
	}
}

func TestEachQuietSessionsLastCopyIsItsNewestAndLiesInItsPart(t *testing.T) {
	f := planOf(t, smallFill)
	lasts, copies := map[int32]int{}, map[int32]int{}
	var size int64
	var ends []int64
	for i, c := range f.Copies {
		fixed, err := fixedBytes(f.Sessions[c.Session].Name)
		if err != nil {
			t.Fatal(err)
		}
		if _, had := lasts[c.Session]; had {
			t.Fatalf("%s has the copy %d behind its last one", f.Sessions[c.Session].Name, i+1)
		}
		if c.Last {
			lasts[c.Session] = i
		}
		copies[c.Session]++
		size += fixed + int64(c.Bytes)
		ends = append(ends, size)
	}
	if blocks := float64(size) / float64(smallFill.BlockBytes); blocks < 13.5 || blocks > 14.5 {
		t.Errorf("the copies fill %.1f blocks, want about 14", blocks)
	}
	places := map[FillPlace][]int64{}
	for i, s := range f.Sessions {
		if copies[int32(i)] != s.Copies {
			t.Errorf("%s has %d copies, want %d", s.Name, copies[int32(i)], s.Copies)
		}
		at, isLast := lasts[int32(i)]
		if isLast != (s.Place != Anywhere) {
			t.Errorf("%s of the part %q has a last copy: %v", s.Name, s.Place, isLast)
		}
		if isLast {
			places[s.Place] = append(places[s.Place], ends[at])
		}
	}
	for place, want := range map[FillPlace]int{OldLead: 6, OldWindow: 8, Recent: 2} {
		slices.Sort(places[place])
		if len(places[place]) != want {
			t.Fatalf("%d sessions lie in the part %q, want %d", len(places[place]), place, want)
		}
	}
	window := places[OldWindow]
	for i, end := range window {
		if i > 0 && end-window[i-1] <= smallFill.BlockBytes {
			t.Errorf("two sessions that are first quiet in the window lie %d bytes apart, want more than a block", end-window[i-1])
		}
	}
	if window[0]-places[OldLead][5] <= smallFill.BlockBytes || size-window[7] <= smallFill.Newest || size-places[Recent][0] > smallFill.Newest {
		t.Errorf("of %d bytes the last copies end at %v, want each part a block behind the one before it and the recent ones in the newest %d", size, places, smallFill.Newest)
	}
}

func TestAFillingHasARowForEachSessionAndWritesHalfAgain(t *testing.T) {
	f := planOf(t, smallFill)
	names := map[string]bool{}
	for _, s := range f.Sessions {
		names[s.Name] = true
	}
	for _, name := range []string{"never", "later", "window-3"} {
		if !names[SetName(name, 0, 2)] || !names[SetName(name, 1, 2)] {
			t.Errorf("no row for both sets of %s, which the load has", name)
		}
	}
	rows, again := slices.Clone(f.Rows), slices.Clone(f.Replaced)
	slices.Sort(rows)
	slices.Sort(again)
	if len(names) != 40 || len(slices.Compact(rows)) != 40 || len(slices.Compact(again)) != 20 {
		t.Fatalf("%d sessions, %d rows and %d written again, want 40, 40 and half", len(names), len(f.Rows), len(f.Replaced))
	}
	if slices.IsSorted(f.Rows) || slices.IsSorted(f.Replaced) || slices.Equal(f.Replaced, f.Rows[:20]) {
		t.Error("the rows, or those written again, stand in the order of the sessions")
	}
}

func TestARowNamesTheCopiesOfItsSessionTheNewestFirst(t *testing.T) {
	f := planOf(t, smallFill)
	rows := f.rows(fillStores{mailboxID: "m", logID: "l"}, slices.Repeat([]int64{1}, len(f.Sessions)))
	of := map[string]int{}
	for i, s := range f.Sessions {
		of[s.Name] = i
	}
	busy, one, never := of[SetName("window-0", 0, 2)], of[SetName("window-1", 1, 2)], of[SetName("never", 0, 2)]
	if row := rows[busy]; f.Sessions[busy].Copies != 256 || len(row.Steps) != 255 || slices.Contains(row.Steps, 0) || row.Steps[0] >= row.Copy || !slices.IsSortedFunc(row.Steps, func(a, b uint64) int { return int(b) - int(a) }) {
		t.Errorf("the row of a session with 301 copies on the day: %d filled, newest %d, before it %v; want 256, of which the row names all", f.Sessions[busy].Copies, row.Copy, row.Steps)
	}
	if row := rows[one]; row.Copy == 0 || !slices.Equal(row.Steps, []uint64{0}) {
		t.Errorf("the row of a session with one copy: %+v, want a closing 0 behind it", row)
	}
	if row := rows[never]; row.Copy != 0 || row.Steps != nil || row.LogID != "l" {
		t.Errorf("the row of a session without a copy: %+v, want none named", row)
	}
	for _, row := range rows {
		if _, err := row.Encode(); err != nil {
			t.Errorf("a filled row is refused: %v", err)
		}
	}
}

func TestSessionsShareABlockOnlyWhereTheFillingHasTooFew(t *testing.T) {
	few := smallFill
	few.Blocks = 9
	f := planOf(t, few)
	if f.PerBlock != 2 {
		t.Fatalf("%d of 8 sessions in one block of 9, of which 2 are the newest and 2 lie between the parts: want 2", f.PerBlock)
	}
	at := func(n int) uint64 { return uint64(n*len(f.Copies)/few.Blocks + 1) }
	var firsts []uint64
	for i := range few.Blocks {
		firsts = append(firsts, at(i))
	}
	if err := f.checkBlocks(firsts); err != nil {
		t.Errorf("a filling with two sessions in a block, as planned: %v", err)
	}
	f.PerBlock = 1
	if err := f.checkBlocks(firsts); err == nil {
		t.Error("two sessions in a block where one is planned: no error")
	}
	if err := f.checkBlocks([]uint64{1}); err == nil {
		t.Error("all copies in one block: no error")
	}
	few.Rows = 20
	w, day := fillWindow(t)
	if _, err := PlanFilling(w, day, few); err == nil {
		t.Error("a filling without a row beside the load's: no error")
	}
	few.Rows, few.Blocks = 40, 1
	if _, err := PlanFilling(w, day, few); err == nil {
		t.Error("the load's copies in one block: no error")
	}
}

func TestEachSessionWithAFilledCopyHasATimeForIt(t *testing.T) {
	w, day := fillWindow(t)
	f, err := PlanFilling(w, day, smallFill)
	if err != nil {
		t.Fatal(err)
	}
	start := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	known := w.Known(start)
	earlier := known[SetName("recent", 0, 2)]
	f.Known(known, start, stageDay, w.Start)
	if known[SetName("recent", 0, 2)] != earlier || start.UnixNano()-earlier != (30*time.Second).Nanoseconds() {
		t.Errorf("a session with mail half a minute before the run: %s before it", time.Duration(start.UnixNano()-earlier))
	}
	for i, s := range f.Sessions {
		at, has := known[s.Name]
		if has != (s.Copies > 0) {
			t.Errorf("%s with %d filled copies has a time: %v", s.Name, s.Copies, has)
		}
		if s.Of < 0 && start.UnixNano()-at != (8*time.Minute).Nanoseconds() {
			t.Errorf("session %d, %s, got its newest %s before the run, want the 8 minutes to the day's start", i, fmt.Sprint(s), time.Duration(start.UnixNano()-at))
		}
	}
}

func TestTheNeededOldBlocksAreThoseOfTheServerThatLedTheMailboxes(t *testing.T) {
	w, day := fillWindow(t)
	f, err := PlanFilling(w, day, smallFill)
	if err != nil {
		t.Fatal(err)
	}
	r := FillRecord{Newest: map[string]uint64{}}
	own := []uint64{1}
	for i, c := range f.Copies {
		if s := f.Sessions[c.Session]; c.Last && s.Place != Recent {
			r.Newest[s.Name] = uint64(i + 1)
			if s.Place == OldWindow {
				own = append(own, uint64(i+1))
			}
		}
	}
	r.Firsts = [][]uint64{{1, own[2]}, own, {1}}
	r.After = &MailboxBlocks{Server: "n2", Bytes: slices.Repeat([]int64{100}, len(own)), Cached: make([]int64, len(own))}
	copy(r.After.Cached, []int64{100, 100, 51, 50, 0, 100})
	if got := r.CountOldBlocks(w, "n2"); got.OldSessions != 8 || got.OldBlocks != 8 || got.OldBlocksRead == nil || *got.OldBlocksRead != 3 {
		t.Errorf("8 sessions with a block each on n2, of which 3 are cached by more than half: %+v", got)
	}
	r.After = nil
	if got := r.CountOldBlocks(w, "n1"); got.OldBlocks != 2 || got.OldBlocksRead != nil {
		t.Errorf("8 sessions in two blocks on n1, whose cache nobody read: %+v", got)
	}
}
