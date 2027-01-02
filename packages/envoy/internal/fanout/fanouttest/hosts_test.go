package fanouttest

import (
	"cmp"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/topology"
)

func (m *measuredRun) hosted(took time.Duration) *Hosts {
	m.besideServices()
	m.window.Standing = []ReplayList{{Session: "a", Kind: ListKind}, {Session: "b", Kind: ListKind}}
	h := &Hosts{signIns: map[string][]signIn{}, got: map[string][]hosted{}, returns: map[string][]int64{}}
	for _, c := range m.stored {
		h.got[c.Session] = append(h.got[c.Session], hosted{c.LogSeq, c.LogTime + took.Nanoseconds()})
		h.signIns[c.Session] = []signIn{{m.loaded.Began.Add(-time.Hour).UnixNano(), FixtureContext(c.Session)}}
	}
	for _, got := range h.got {
		slices.SortFunc(got, func(x, y hosted) int { return cmp.Compare(x.seq, y.seq) })
	}
	m.terms.Hosts = h
	return h
}

func (h *Hosts) delay(session string, copies int, by time.Duration) {
	for i := range h.got[session][:copies] {
		h.got[session][i].at += by.Nanoseconds()
	}
}

func (h *Hosts) lose(session string, place int) {
	h.got[session] = slices.Delete(h.got[session], place, place+1)
}

func TestNinetyNineOfAHundredMessagesAreAtTheirHostWithinTwoSecondsOfTheLog(t *testing.T) {
	const took = 100 * time.Millisecond
	missed := func(late int) string {
		return fmt.Sprintf("%d of 400 copies were not at their host within 2s of when the log stored their messages, though their session was there, want at most 1%%", late)
	}
	at := func(m *measuredRun, place int) int64 {
		return m.loaded.Began.Add(time.Duration(place) * 20 * time.Millisecond).UnixNano()
	}
	for _, c := range []struct {
		name                                string
		spoil                               func(*measuredRun, *Hosts)
		copies, late, out, notThere, behind int64
		missed                              []string
	}{
		{name: "each in time", spoil: func(*measuredRun, *Hosts) {}, copies: 400},
		{name: "four late", spoil: func(_ *measuredRun, h *Hosts) { h.delay("a-0", 4, CopyWithin) }, copies: 400, late: 4},
		{name: "five late", spoil: func(_ *measuredRun, h *Hosts) { h.delay("a-0", 5, CopyWithin) }, copies: 400, late: 5, missed: []string{missed(5)}},
		{name: "four late and one that never came", spoil: func(_ *measuredRun, h *Hosts) {
			h.delay("a-0", 4, CopyWithin)
			h.lose("a-0", 10)
		}, copies: 400, late: 5, out: 1, missed: []string{"1 of 400 stored copies never reached their host", missed(5)}},
		{name: "a session that signed in at its fifty-first message", spoil: func(m *measuredRun, h *Hosts) {
			h.signIns["a-0"][0].at = at(m, 50)
			h.delay("a-0", 50, 240*time.Millisecond)
		}, copies: 335, notThere: 50, behind: 15},
		{name: "a session that is behind for longer than it may be", spoil: func(m *measuredRun, h *Hosts) {
			h.signIns["a-0"][0].at = m.loaded.Began.Add(-ReturnWithin - time.Second).UnixNano()
			m.stored[0].StoredAt = m.loaded.Began.Add(-time.Hour).UnixNano()
			h.delay("a-0", 100, time.Hour)
		}, copies: 400, late: 100, missed: []string{missed(100)}},
		{name: "a session that never signed in", spoil: func(m *measuredRun, h *Hosts) {
			h.signIns["a-0"], h.got["a-0"] = []signIn{{m.loaded.Ended.Add(time.Hour).UnixNano(), FixtureContext("a-0")}}, nil
		}, copies: 300, notThere: 100, missed: []string{"100 of 400 stored copies never reached their host"}},
		{name: "a message before the window", spoil: func(m *measuredRun, h *Hosts) {
			m.window.LeadMessages, m.window.From = 20, stageDay.Add(200*time.Millisecond)
			h.delay("a-0", 10, CopyWithin)
		}, copies: 360},
		{name: "clocks that take off what is missing", spoil: func(m *measuredRun, h *Hosts) {
			h.delay("a-0", 5, CopyWithin-took-3*time.Millisecond)
			m.terms.Apart = 5 * time.Millisecond
		}, copies: 400, late: 5, missed: []string{missed(5)}},
		{name: "clocks that nobody read", spoil: func(m *measuredRun, h *Hosts) {
			h.delay("a-0", 100, CopyWithin)
			m.terms.NoClocks = true
		}, copies: 400},
	} {
		t.Run(c.name, func(t *testing.T) {
			m := newMeasuredRun()
			h := m.hosted(took)
			c.spoil(m, h)
			judged := m.judge()
			got := judged.HostTimes
			if got == nil || judged.Returns != nil {
				t.Fatalf("the times at the hosts are %+v and the returns %+v, want the former alone", got, judged.Returns)
			}
			if got.Copies != c.copies || got.Late != c.late || got.Never != c.out || got.NotThere != c.notThere || got.Behind != c.behind || !slices.Equal(judged.missed(), c.missed) {
				t.Errorf("%+v, missed %q; want %d copies, %d late and %d of those never there, %d of no session that was there, %d of one behind, and %q", *got, judged.missed(), c.copies, c.late, c.out, c.notThere, c.behind, c.missed)
			}
			if got.Median < took.Seconds() || got.Sessions == 0 {
				t.Errorf("%+v, want the sessions and a median of %s or more", *got, took)
			}
		})
	}
}

func TestACopyThatNeverReachedItsHostIsAMissUnlessItsSessionHadEnded(t *testing.T) {
	own := func(at time.Duration, kind string) WindowRecord {
		return WindowRecord{ReplayRecord: ReplayRecord{List: &ReplayList{Time: stageDay.Add(at), Session: "a", Kind: kind}}}
	}
	last := time.Duration(measuredMessages-2)*10*time.Millisecond + 20*time.Millisecond
	for _, c := range []struct {
		name  string
		lists []WindowRecord
		gone  int64
	}{
		{"of a session that stays", nil, 0},
		{"of a session that had just 2 s and a little for it", []WindowRecord{own(last+CopyWithin+time.Millisecond, OwnEndKind)}, 0},
		{"of a session that ended within 2 s", []WindowRecord{own(last+CopyWithin, OwnEndKind)}, 1},
		{"of a session that ended and came again", []WindowRecord{own(last, OwnEndKind), own(time.Hour, ListKind)}, 0},
		{"of a session that ended twice", []WindowRecord{own(last, OwnEndKind), own(time.Hour, ListKind), own(time.Hour+time.Second, OwnEndKind)}, 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			m := newMeasuredRun()
			h := m.hosted(100 * time.Millisecond)
			h.lose("a-0", 99)
			m.window.Records = append(m.window.Records, c.lists...)
			judged := m.judge()
			var missed, named []string
			if c.gone == 0 {
				missed, named = []string{"1 of 400 stored copies never reached their host"}, []string{"the copy of 1691 at 397 in the mailbox of a-0"}
			}
			if judged.Hosts.Copies != 400 || judged.Hosts.Unreached != 1 || judged.Hosts.Gone != c.gone || !slices.Equal(judged.Lost, missed) || !slices.Equal(judged.Hosts.Examples, named) {
				t.Errorf("%+v, missed %q; want one that no host got, %d that misses nothing, and %q named as %q", judged.Hosts, judged.Lost, c.gone, missed, named)
			}
		})
	}
}

func TestEachSessionHasAllItsMailWithinFiveMinutesOfItsReturnOrOfItsLastCopy(t *testing.T) {
	late := func(late, sessions int) string {
		return fmt.Sprintf("%d of %d sessions did not have all their mail within 5m0s of their return or of fan-out's last copy for them, want none", late, sessions)
	}
	lastAt := func(h *Hosts, at time.Time) { h.got["a-0"][99].at = at.UnixNano() }
	for _, c := range []struct {
		name                               string
		spoil                              func(m *measuredRun, h *Hosts, back time.Time)
		sessions, late, out, notBack, gone int64
		notAway, early                     int64
		most                               time.Duration
		missed                             []string
		named                              string
	}{
		{name: "each within a minute", spoil: func(*measuredRun, *Hosts, time.Time) {}, sessions: 4, most: time.Minute},
		{name: "one after just five minutes", spoil: func(_ *measuredRun, h *Hosts, back time.Time) { lastAt(h, back.Add(ReturnWithin)) }, sessions: 4, most: ReturnWithin},
		{name: "one after more than five minutes", spoil: func(_ *measuredRun, h *Hosts, back time.Time) {
			lastAt(h, back.Add(ReturnWithin+100*time.Millisecond))
		}, sessions: 4, late: 1, most: ReturnWithin + 100*time.Millisecond, missed: []string{late(1, 4)}, named: "a-0 had all its mail after 300.1 s"},
		{name: "one whose last copy came after its return", spoil: func(m *measuredRun, h *Hosts, back time.Time) {
			m.stored[396].StoredAt = back.Add(time.Hour).UnixNano()
			lastAt(h, back.Add(time.Hour+ReturnWithin))
		}, sessions: 4, most: ReturnWithin},
		{name: "one that got its last copy too late after it", spoil: func(m *measuredRun, h *Hosts, back time.Time) {
			m.stored[396].StoredAt = back.Add(time.Hour).UnixNano()
			lastAt(h, back.Add(time.Hour+ReturnWithin+time.Second))
		}, sessions: 4, late: 1, most: ReturnWithin + time.Second, missed: []string{late(1, 4)}, named: "a-0 had all its mail after 301.0 s"},
		{name: "one that never got its last message", spoil: func(_ *measuredRun, h *Hosts, _ time.Time) { h.lose("a-0", 99) },
			sessions: 4, late: 1, out: 1, most: time.Minute, missed: []string{"1 of 400 stored copies never reached their host", late(1, 4)}, named: "a-0 never had all its mail"},
		{name: "one that did not come back", spoil: func(_ *measuredRun, h *Hosts, _ time.Time) { h.returns["a-0"], h.got["a-0"] = nil, nil },
			sessions: 3, notBack: 1, gone: 100, most: time.Minute},
		{name: "one that tried to come back", spoil: func(_ *measuredRun, h *Hosts, _ time.Time) { h.got["a-0"] = nil },
			sessions: 4, late: 1, out: 1, most: time.Minute, missed: []string{"100 of 400 stored copies never reached their host", late(1, 4)}, named: "a-0 never had all its mail"},
		{name: "one that was there all the time", spoil: func(_ *measuredRun, h *Hosts, _ time.Time) {
			h.returns["a-0"] = nil
			h.lose("a-0", 99)
		}, sessions: 3, notAway: 1, most: time.Minute, missed: []string{"1 of 400 stored copies never reached their host"}},
		{name: "one that came back before the load's end", spoil: func(m *measuredRun, h *Hosts, _ time.Time) {
			h.returns["a-0"][1] = m.loaded.Ended.Add(-time.Nanosecond).UnixNano()
		}, sessions: 4, early: 1, late: 1, most: 11 * time.Minute, missed: []string{late(1, 4)}, named: "a-0 had all its mail after 660.0 s"},
		{name: "clocks that take off what is missing", spoil: func(m *measuredRun, h *Hosts, back time.Time) {
			lastAt(h, back.Add(ReturnWithin-3*time.Millisecond))
			m.terms.Apart = 5 * time.Millisecond
		}, sessions: 4, late: 1, most: ReturnWithin - 3*time.Millisecond, missed: []string{late(1, 4)}, named: "a-0 had all its mail after 300.0 s"},
		{name: "clocks that nobody read", spoil: func(m *measuredRun, h *Hosts, back time.Time) {
			lastAt(h, back.Add(time.Hour))
			m.terms.NoClocks = true
		}, sessions: 4, most: time.Hour},
	} {
		t.Run(c.name, func(t *testing.T) {
			m := newMeasuredRun()
			a := &m.window.Arrangement
			a.Bars, a.ReadBar, a.NoTimeBar, a.Away = NoBars, 0, "fan-out was stopped", true
			h, back := m.hosted(0), m.loaded.Ended.Add(10*time.Minute)
			for session, got := range h.got {
				h.returns[session] = []int64{m.loaded.Began.Add(-time.Hour).UnixNano(), back.UnixNano()}
				for i := range got {
					got[i].at = back.Add(time.Minute).UnixNano()
				}
			}
			c.spoil(m, h, back)
			judged := m.judge()
			got := judged.Returns
			if got == nil || judged.HostTimes != nil {
				t.Fatalf("the returns are %+v and the times at the hosts %+v, want the former alone", got, judged.HostTimes)
			}
			if got.Sessions != c.sessions || got.Late != c.late || got.Never != c.out || got.NotBack != c.notBack || got.NotAway != c.notAway || got.Early != c.early || judged.Hosts.Gone != c.gone || math.Abs(got.Most-c.most.Seconds()) > 1e-6 || !slices.Equal(judged.missed(), c.missed) {
				t.Errorf("%+v, %d gone, missed %q; want %d sessions, %d late and %d of those without all, %d not back, %d not away, %d early, the longest %s, %d gone, and %q", *got, judged.Hosts.Gone, judged.missed(), c.sessions, c.late, c.out, c.notBack, c.notAway, c.early, c.most, c.gone, c.missed)
			}
			if named := slices.Concat(got.Examples, []string{""})[0]; named != c.named {
				t.Errorf("the sessions named are %q, want %q", got.Examples, c.named)
			}
		})
	}
}

func TestADriverByAnotherClockShowsInACopyThatItsHostHadTooSoon(t *testing.T) {
	for early, other := range map[time.Duration]bool{5 * time.Millisecond: false, 6 * time.Millisecond: true} {
		m := newMeasuredRun()
		h := m.hosted(3 * time.Second)
		m.terms.Apart = 5 * time.Millisecond
		h.got["a-0"][7].at = m.stored[28].StoredAt - early.Nanoseconds()
		judged := m.judge()
		if judged.Hosts.OtherClock != other || math.Abs(judged.Hosts.Soonest+early.Seconds()) > 1e-9 || (len(judged.Failures) == 0) != other {
			t.Errorf("with a copy at its host %s before its mailbox had it, by clocks at most 5 ms apart: %+v, missed %q; want another clock: %v, and then no bar missed by it", early, judged.Hosts, judged.Failures, other)
		}
	}
}

func TestACopysRightsAreThoseOfItsMessageOrOfItsOwnTime(t *testing.T) {
	h, hour := &Hosts{signIns: map[string][]signIn{"a": {{0, "first"}, {time.Hour.Nanoseconds(), "second"}, {2 * time.Hour.Nanoseconds(), "third"}}}}, time.Hour.Nanoseconds()
	for rights, want := range map[string]bool{"first": true, "second": false, "third": true} {
		if own, known := h.ownContext(StoredCopy{Session: "a", Context: rights, LogTime: hour / 2, StoredAt: 3 * hour}); own != want || !known {
			t.Errorf("a copy that came two and a half hours after its message, under the %s rights: own %v, known %v; want %v", rights, own, known, want)
		}
	}
}

func TestTheLogsOwnTimeCountsAndAHeaderThatDiffersIsNamed(t *testing.T) {
	m := newMeasuredRun()
	late := &m.stored[7]
	late.StoredAt = late.LogTime + (3 * time.Second).Nanoseconds()
	late.LogTime = late.StoredAt
	judged := m.judge()
	of, want := judged.Slices[topology.FanoutSliceOf(late.Session)], fmt.Sprintf("%s of slice %d holds the copy of %d at %d, whose header has a time of the log that is 3s from the log's own", late.Session, topology.FanoutSliceOf(late.Session), late.LogSeq, late.Seq)
	if judged.Copies.OtherTime != 1 || !slices.Equal(judged.Copies.Examples, []string{want}) || of.Judged.Late != 1 {
		t.Errorf("a copy 3 s late whose header says that the log had its message only then: %+v with %d late; want it late, and its header named as %q", judged.Copies, of.Judged.Late, want)
	}
}

func TestTheCopiesAfterAStopAreThoseOfTheJudgedNumber(t *testing.T) {
	m := newMeasuredRun()
	m.window.Arrangement.Bars = BurstBars
	m.terms.Stop = &ServerStop{Server: "n2", At: m.run.Started.Add(-time.Second), Back: m.run.Started}
	judged, number := m.judge(), int64(0)
	for _, s := range judged.Slices {
		number += s.Judged.Copies
	}
	if judged.Stop.Judged.Copies != number || number != measuredMessages {
		t.Errorf("after the stop %d copies are judged, and %d in all; want the %d to sessions outside the fault's events", judged.Stop.Judged.Copies, number, measuredMessages)
	}
}

func TestBesideServicesTheTimeBeforeTheWindowCountsButForTheTwoSeconds(t *testing.T) {
	for _, c := range []struct {
		name  string
		spoil func(*measuredRun)
		want  string
	}{
		{"late copies", func(m *measuredRun) { m.delay("a-0", 9, 3*time.Second) }, ""},
		{"a copy that is not stored", func(m *measuredRun) { m.stored = m.stored[1:] }, "1 of 400 copies were not stored"},
		{"a copy stored twice", func(m *measuredRun) { m.stored = slices.Insert(m.stored, 1, m.stored[0]) }, "1 of 400 copies were stored twice"},
		{"a copy behind a later one", func(m *measuredRun) { m.stored[0], m.stored[4] = m.stored[4], m.stored[0] }, "1 of 400 copies were stored out of order"},
		{"a copy under other rights", func(m *measuredRun) { m.stored[0].Context = FixtureContext("b-0") }, "1 of 400 copies were stored under another session's rights"},
		{"a copy that nobody is owed", (*measuredRun).misplaceOne, "1 of 401 stored copies are owed to nobody"},
	} {
		for _, beside := range []bool{false, true} {
			m := newMeasuredRun()
			m.window.LeadMessages, m.window.From = 20, stageDay.Add(200*time.Millisecond)
			for i := range m.run.Slices {
				m.run.Slices[i].Marks = append(m.run.Slices[i].Marks, MarkPass{Seq: 41, Had: 0.3, Seconds: 0.4})
			}
			c.spoil(m)
			var want []string
			if beside {
				if m.hosted(100 * time.Millisecond); c.want != "" {
					want = []string{c.want}
				}
			}
			if judged := m.judge(); !slices.Equal(judged.missed(), want) {
				t.Errorf("%s before the window, beside services %v: missed %q, want %q", c.name, beside, judged.missed(), want)
			}
		}
	}
}

func TestADriversRecordTellsEachSessionsRightsAndWhatItsHostGot(t *testing.T) {
	m := newMeasuredRun()
	m.besideServices()
	began := m.loaded.Began.UnixNano()
	m.window.Standing = []ReplayList{{Session: "a", Kind: ListKind}, {Session: "b", Kind: ListKind}}
	write := func(signIns, messages string) string {
		dir := t.TempDir()
		for name, text := range map[string]string{"machine.json": "{}\n", "returns.tsv": "session\tasked_ns\tall_ns\treceipt_ns\na-0\t17\t\t\na-0\t12\t15\t16\n", "sign-ins.tsv": "session\tat_ns\trights\n" + signIns, "messages.tsv": "session\tlog_seq\tgot_ns\treceipt_ns\tmessage_id\tmailbox_seq\n" + messages} {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		return dir
	}
	var messages [2]strings.Builder
	for i := range m.stored {
		c := &m.stored[i]
		c.Context = "rights of " + c.Session
		share := i % 2
		switch i {
		case 3:
		case 4:
			fmt.Fprintf(&messages[share], "%s\t%d\t\t\tm\t%d\n", c.Session, c.LogSeq, c.Seq)
		default:
			fmt.Fprintf(&messages[share], "%s\t%d\t%d\t\tm\t%d\n", c.Session, c.LogSeq, c.StoredAt, c.Seq)
		}
	}
	hour := time.Hour.Nanoseconds()
	signIn := func(session string, at int64, rights string) string {
		return fmt.Sprintf("%s\t%d\t%s\n", session, at, rights)
	}
	first := signIn("a-0", began+hour, "later rights of a-0") + signIn("a-0", began+1, "rights of a-0") + signIn("a-1", began, "rights of a-1")
	second := signIn("b-0", began-hour, "rights of b-0") + signIn("b-0", began+1, "rights of b-0")
	hosts, err := ReadHosts([]string{write(first, messages[0].String()), write(second, messages[1].String())})
	if err != nil {
		t.Fatal(err)
	}
	if got, had := hosts.returns["a-0"], hosts.hadAt(m.stored[0]); !slices.Equal(got, []int64{12, 12, 17, 17}) || had != m.stored[0].StoredAt {
		t.Errorf("a-0 came back at %v and had its first message at %d; want both returns of each record, in order, and %d", got, had, m.stored[0].StoredAt)
	}
	m.terms.Hosts = hosts
	judged, unreached := m.judge(), "2 of 400 stored copies never reached their host"
	if !slices.Equal(judged.missed(), []string{unreached}) || judged.Copies.OtherContext != 0 || judged.Copies.NoContext != measuredMessages/2 {
		t.Errorf("with each session's own rights, of which the record lacks those of b-1: missed %q, %d under others' rights and %d unknown; want only the two that no host got missed, and %d unknown", judged.missed(), judged.Copies.OtherContext, judged.Copies.NoContext, measuredMessages/2)
	}
	named := func(c StoredCopy) string {
		return fmt.Sprintf("the copy of %d at %d in the mailbox of %s", c.LogSeq, c.Seq, c.Session)
	}
	want := []string{named(m.stored[3]), named(m.stored[4])}
	slices.Sort(want)
	if got := slices.Sorted(slices.Values(judged.Hosts.Examples)); judged.Hosts.Unreached != 2 || judged.Hosts.Copies != 2*measuredMessages || !slices.Equal(got, want) {
		t.Errorf("what no host got: %+v, want %q", judged.Hosts, want)
	}
	for _, c := range []struct{ name, rights string }{{"of another session", "rights of a-1"}, {"that it signs in with an hour later", "later rights of a-0"}} {
		for i := range m.stored {
			if m.stored[i].Session == "a-0" {
				m.stored[i].Context = c.rights
			}
		}
		if judged := m.judge(); !slices.Equal(judged.missed(), []string{fmt.Sprintf("%d of 400 copies were stored under another session's rights", measuredMessages/2), unreached}) {
			t.Errorf("a-0's copies under rights %s: missed %q, want each of them", c.name, judged.missed())
		}
	}
	other := write("", "")
	if err := os.WriteFile(filepath.Join(other, "sign-ins.tsv"), []byte("session\tat_ns\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	bare := write("", "")
	if err := os.Remove(filepath.Join(bare, "machine.json")); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ name, dir, want string }{
		{"a driver that still writes", write("a-0\t12", ""), "sign-ins.tsv ends within line 2"},
		{"a line that lacks a column", write("a-0\t12\n", ""), "line 2 of"},
		{"no record", t.TempDir(), "machine.json"},
		{"another table", other, "none is rights"},
		{"a driver that has not ended", bare, "the driver has not ended"},
		{"a message that came at no time", write("", "a-0\t12\tsoon\t\tm\t1\n"), "line 2 of"},
	} {
		if _, err := ReadHosts([]string{c.dir}); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want a refusal with %q", c.name, err, c.want)
		}
	}
}
