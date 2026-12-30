package fanouttest

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

const measuredMessages = 200

type measuredRun struct {
	window *Window
	loaded *Loaded
	run    ReplicaRun
	stored []StoredCopy
	known  map[string]int64
	apart  time.Duration
}

// newMeasuredRun is a load of two sets of measuredMessages messages, 10 ms apart. Sessions a
// and b get them in turn, and b's are events of the fault. Every copy is stored 20 ms after its message.
func newMeasuredRun() *measuredRun {
	started := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	m := &measuredRun{
		window: &Window{Arrangement: Arrangement{Name: "measured", Span: 2 * time.Second, Sets: 2, Faults: true, Paced: true, ReadBar: 100, Bars: CopyBars}, Start: stageDay, From: stageDay, Sessions: []string{"a", "b"}},
		loaded: &Loaded{FirstSeq: 1, Began: started},
		run:    ReplicaRun{Started: started, TimesFrom: 1},
		known:  map[string]int64{},
	}
	for _, session := range []string{"a-0", "a-1", "b-0", "b-1"} {
		m.known[session] = started.UnixNano()
	}
	for i := range measuredMessages {
		at := time.Duration(i) * 10 * time.Millisecond
		message := &ReplayMessage{Seq: uint64(100 + i), Time: stageDay.Add(at), Subject: watched, To: []int32{0}}
		if i%2 == 1 {
			message.Subject, message.To = "notifications.dispatch.issue.INFRA.INFRA-1.check.state_changed", []int32{1}
		}
		m.window.Records = append(m.window.Records, WindowRecord{ReplayRecord: ReplayRecord{Message: message}, Rested: []bool{false}, Omitted: []bool{false}})
		m.loaded.Seqs = append(m.loaded.Seqs, uint64(1+2*i))
		m.loaded.Sent, m.loaded.Blocked = append(m.loaded.Sent, at.Nanoseconds()), append(m.loaded.Blocked, 0)
		for set := range 2 {
			m.run.LogTimes = append(m.run.LogTimes, at.Nanoseconds())
			for _, to := range message.To {
				m.stored = append(m.stored, StoredCopy{Session: SetName(m.window.Sessions[to], set, 2), Seq: uint64(len(m.stored) + 1), Kind: native.SessionMailCopyKindMessage,
					LogSeq: uint64(1 + 2*i + set), LogTime: started.Add(at).UnixNano(), StoredAt: started.Add(at + 20*time.Millisecond).UnixNano()})
				m.run.Writes = append(m.run.Writes, CopyWrite{Session: SetName(m.window.Sessions[to], set, 2), LogSeq: uint64(1 + 2*i + set), At: (at + 2*time.Millisecond).Nanoseconds(), Took: 19 * time.Millisecond.Nanoseconds()})
			}
		}
	}
	m.loaded.LastSeq = 2 * measuredMessages
	m.loaded.Ended, m.loaded.Whole = started.Add(2*time.Second), true
	m.window.Messages = measuredMessages
	for slice := range native.FanoutSlices {
		s := SliceRun{Slice: slice, Done: true, MarkedBehind: map[string]int64{}, Marks: []MarkPass{{Seq: 1, Had: 0.001, Seconds: 0.2}, {Seq: 2 * measuredMessages, Had: 2.1, Seconds: 9}}}
		for _, at := range m.run.LogTimes {
			s.Reads = append(s.Reads, at+time.Millisecond.Nanoseconds())
		}
		m.run.Slices = append(m.run.Slices, s)
	}
	return m
}

func (m *measuredRun) judge() Judged {
	judged, _ := Judge(m.window, m.loaded, m.run, m.stored, m.known, m.apart)
	return judged
}

func (j Judged) missed() []string { return append(slices.Clone(j.Lost), j.Failures...) }

func (m *measuredRun) delay(session string, copies int, by time.Duration) {
	for i := range m.stored {
		if m.stored[i].Session == session && copies > 0 {
			m.stored[i].StoredAt += by.Nanoseconds()
			m.run.Writes[i].At += by.Nanoseconds()
			copies--
		}
	}
}

func TestJudgeTakesARunWhoseCopiesAreAllStoredInTimeAndInOrder(t *testing.T) {
	judged := newMeasuredRun().judge()
	if len(judged.missed()) != 0 || judged.SentLate != "" || judged.LoggedLate != "" {
		t.Fatalf("a run that kept every bar: failures %q, sent late %q, logged late %q", judged.missed(), judged.SentLate, judged.LoggedLate)
	}
	if judged.Copies.Owed != 2*measuredMessages || judged.Copies.Stored != 2*measuredMessages || judged.FloodedSessions != 2 || judged.OtherSessions != 2 {
		t.Fatalf("copies %+v of %d flooded and %d other sessions, want all %d and two sessions of each", judged.Copies, judged.FloodedSessions, judged.OtherSessions, 2*measuredMessages)
	}
}

func TestJudgeNamesWhatEachRunMissed(t *testing.T) {
	sliceOf := func(session string) string { return fmt.Sprintf("slice %d ", topology.FanoutSliceOf(session)) }
	for _, c := range []struct {
		name  string
		spoil func(*measuredRun)
		want  string
	}{
		{"a copy that is not stored", func(m *measuredRun) { m.stored = slices.Delete(m.stored, 7, 8) }, "1 of 400 copies were not stored"},
		{"a copy stored twice", func(m *measuredRun) {
			again := m.stored[7]
			again.Seq = 1000
			m.stored = append(m.stored, again)
		}, "1 of 400 copies were stored twice"},
		{"two copies stored in the wrong order", func(m *measuredRun) {
			m.stored[0].LogSeq, m.stored[4].LogSeq = m.stored[4].LogSeq, m.stored[0].LogSeq
		}, "1 of 400 copies were stored out of order"},
		{"a copy stored after the wait for the last one", func(m *measuredRun) { m.delay("a-0", 1, LostAfter+3*time.Second) }, "1 of 400 copies were stored too late"},
		{"too many late copies", func(m *measuredRun) { m.delay("a-0", 50, 3*time.Second) }, sliceOf("a-0") + "stored 50 of"},
		{"a slice that reads too slowly", func(m *measuredRun) { m.window.Arrangement.ReadBar = 300 }, "slice 0 read 201.0 messages a second, want at least 300"},
	} {
		t.Run(c.name, func(t *testing.T) {
			m := newMeasuredRun()
			c.spoil(m)
			judged := m.judge()
			if !slices.ContainsFunc(judged.missed(), func(f string) bool { return strings.HasPrefix(f, c.want) }) {
				t.Fatalf("failures %q, want one that starts %q", judged.missed(), c.want)
			}
		})
	}
}

func TestJudgeHoldsABurstToItsReadsAndToTheSessionsOutsideTheFault(t *testing.T) {
	m := newMeasuredRun()
	m.window.Arrangement.Bars, m.window.Arrangement.ReadBar = BurstBars, 0
	m.delay("b-0", 100, 40*time.Second)
	m.run.Slices[topology.FanoutSliceOf("b-0")].MarkedBehind["b-0"] = 1
	judged := m.judge()
	if len(judged.missed()) != 0 || judged.FloodedMarked != 1 || judged.OthersMarked != 0 {
		t.Fatalf("a burst whose flooded session is late: failures %q, %d flooded and %d others marked; want no failure and the flooded one marked", judged.missed(), judged.FloodedMarked, judged.OthersMarked)
	}
	for i := range 5 {
		m.run.Slices[3].Reads[2*i] += (3 * time.Second).Nanoseconds()
	}
	if judged = m.judge(); len(judged.missed()) != 1 || !strings.HasPrefix(judged.missed()[0], "slice 3 had 5 of 400 messages") {
		t.Fatalf("a burst that slice 3 read late: %q, want its 5 late reads alone", judged.missed())
	}
}

func TestJudgeHoldsTheLoaderToTheDaysPaceAndTheLogToTheLoader(t *testing.T) {
	late := (1100 * time.Millisecond).Nanoseconds()
	send := func(m *measuredRun, messages int) {
		for i := range messages {
			m.loaded.Sent[i] += late
		}
	}
	store := func(m *measuredRun, copies int) {
		for i := range copies {
			m.run.LogTimes[i] += late
		}
	}
	for _, c := range []struct {
		name         string
		spoil        func(*measuredRun)
		sent, logged string
	}{
		{"one in a hundred late", func(m *measuredRun) { send(m, 1); store(m, 6) }, "", ""},
		{"more stored late", func(m *measuredRun) { store(m, 5) }, "", "the log stored 5 of the window's 400 messages"},
		{"more sent late and stored at once", func(m *measuredRun) { send(m, 3); store(m, 6) }, "the loader sent 3 of the window's 200 messages", ""},
		{"stopped, with the messages after the stop unsent", func(m *measuredRun) {
			m.run.Stopped, m.loaded.Sent, m.loaded.Ended, m.loaded.Whole = "the machine went away", m.loaded.Sent[:100], m.run.Started.Add(995*time.Millisecond), false
			m.run.StoppedOutside = m.loaded.Ended
		}, "", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			m := newMeasuredRun()
			c.spoil(m)
			judged := m.judge()
			for _, got := range [][2]string{{judged.SentLate, c.sent}, {judged.LoggedLate, c.logged}} {
				if (got[0] == "") != (got[1] == "") || !strings.HasPrefix(got[0], got[1]) {
					t.Errorf("got %q, want %q", got[0], got[1])
				}
			}
		})
	}
}

func TestJudgeTakesALoaderThatTheServersHeldUpAsOnTime(t *testing.T) {
	const from = 20
	late := (4 * time.Second).Nanoseconds()
	for _, c := range []struct {
		name     string
		blocked  int64
		sentLate bool
	}{{"by its own doing", 0, true}, {"in a publish call", late, false}} {
		m := newMeasuredRun()
		for i := from; i < measuredMessages; i++ {
			m.loaded.Sent[i] = max(m.loaded.Sent[i], m.loaded.Sent[from-1]+late)
		}
		m.loaded.Blocked[from] = c.blocked
		judged := m.judge()
		if (judged.SentLate != "") != c.sentLate || judged.Sent.Late < 100 {
			t.Errorf("a loader held up for 4 s %s: %q with %d messages late, want it late %v", c.name, judged.SentLate, judged.Sent.Late, c.sentLate)
		}
	}
}

func TestJudgeCountsEachTimeFromTheLogAndFromTheLoader(t *testing.T) {
	m := newMeasuredRun()
	stored, copied := (1500 * time.Millisecond).Nanoseconds(), (2100 * time.Millisecond).Nanoseconds()
	for i := range m.run.LogTimes {
		m.run.LogTimes[i] += stored
	}
	for i := range m.stored {
		m.stored[i].LogTime += stored
		m.stored[i].StoredAt += copied
	}
	for _, s := range m.run.Slices {
		for i := range s.Reads {
			s.Reads[i] += stored
		}
	}
	judged := m.judge()
	if len(judged.missed()) != 0 || judged.LoggedLate == "" {
		t.Fatalf("copies 0.6 s after messages that the log stored 1.5 s late: failures %q, logged late %q; want no failure from the log's times", judged.missed(), judged.LoggedLate)
	}
	if len(judged.FailuresFromSent) == 0 || !strings.Contains(judged.FailuresFromSent[0], "after their messages were sent") {
		t.Fatalf("the same copies 2.1 s after the messages were sent: %q, want late ones", judged.FailuresFromSent)
	}
}

func TestJudgeOfAStoppedRunTakesOnlyTheBarsMissedByThen(t *testing.T) {
	outsideAt := func(after time.Duration) func(*measuredRun) {
		return func(m *measuredRun) {
			m.run.Stopped, m.run.StoppedOutside = "the machine went away", m.run.Started.Add(after)
		}
	}
	outside := outsideAt(2 * time.Second)
	last := (measuredMessages - 1) * 10 * time.Millisecond
	dropOne := func(m *measuredRun) { m.stored = m.stored[1:] }
	unrecorded := func(m *measuredRun) {
		m.run = ReplicaRun{Stopped: m.run.Stopped, StoppedOutside: m.run.StoppedOutside}
		for slice := range native.FanoutSlices {
			m.run.Slices = append(m.run.Slices, SliceRun{Slice: slice})
		}
	}
	itself := func(m *measuredRun) {
		m.run.Stopped, m.run.StoppedAt = "over the bound", (3 * time.Second).Nanoseconds()
	}
	drop := func(session string) func(*measuredRun) {
		return func(m *measuredRun) {
			m.stored = slices.DeleteFunc(m.stored, func(c StoredCopy) bool { return c.Session == session && c.LogSeq < 20 })
		}
	}
	for _, c := range []struct {
		name  string
		spoil []func(*measuredRun)
		want  string
	}{
		{"from outside, with copies missing", []func(*measuredRun){outside, drop("a-0")}, ""},
		{"from outside, after too many late copies", []func(*measuredRun){outside, func(m *measuredRun) { m.delay("a-0", 50, 3*time.Second) }}, "stored 50 of"},
		{"from outside, with copies that waited over 2 seconds", []func(*measuredRun){outsideAt(3 * time.Second), drop("a-0")}, "stored 5 of"},
		{"from outside, with a copy missing before its time was over", []func(*measuredRun){outsideAt(last + LostAfter - time.Second), dropOne}, ""},
		{"from outside, with a copy missing after its time was over", []func(*measuredRun){outsideAt(last + LostAfter + time.Second), dropOne}, "1 of 400 copies were not stored"},
		{"from outside, with no record of the replica and a copy missing before its time was over", []func(*measuredRun){outsideAt(last + LostAfter - time.Second), dropOne, unrecorded}, ""},
		{"from outside, with no record of the replica and a copy missing after its time was over", []func(*measuredRun){outsideAt(last + LostAfter + time.Second), dropOne, unrecorded}, "1 of 400 copies were not stored"},
		{"from outside while the load ran, with a copy missing", []func(*measuredRun){outsideAt(last + LostAfter + time.Second), dropOne, unrecorded, func(m *measuredRun) { m.loaded.Whole = false }}, ""},
		{"by itself, with copies that waited over the time", []func(*measuredRun){itself, drop("a-0")}, "stored 5 of"},
		{"by itself, with every copy in time", []func(*measuredRun){itself}, ""},
		{"by itself, after a slow read", []func(*measuredRun){itself, func(m *measuredRun) { m.window.Arrangement.ReadBar = 300 }}, "read 2"},
	} {
		t.Run(c.name, func(t *testing.T) {
			m := newMeasuredRun()
			for _, spoil := range c.spoil {
				spoil(m)
			}
			judged := m.judge()
			got := strings.Join(judged.missed(), "; ")
			if (c.want == "") != (got == "") || !strings.Contains(got, c.want) {
				t.Fatalf("failures %q, want %q", got, c.want)
			}
		})
	}
}

func TestJudgeGivesEachSliceATenthOfTheDayFromItsFirstMessage(t *testing.T) {
	m := newMeasuredRun()
	m.window.Arrangement.Bars, m.window.Arrangement.Paced = RateBars, false
	m.delay("a-0", 1, DayWithin-time.Second)
	if judged := m.judge(); len(judged.missed()) != 0 {
		t.Fatalf("a copy within a tenth of the day of the slice's first message: %q, want no failure", judged.missed())
	}
	m.delay("a-0", 1, 2*time.Second)
	if judged := m.judge(); len(judged.missed()) != 1 || !strings.HasPrefix(judged.missed()[0], "1 of 400 copies were stored too late") {
		t.Fatalf("a copy after a tenth of the day: %q, want it too late", judged.missed())
	}
}

func TestJudgeCountsApartTheJudgedCopiesThatStoodBehindOneTheProgramHeldAsQuiet(t *testing.T) {
	m := newMeasuredRun()
	delete(m.known, "a-0")
	m.delay("a-0", 100, 3*time.Second)
	m.delay("b-0", 50, 3*time.Second)
	judged := m.judge()
	quiet, busy := judged.Slices[topology.FanoutSliceOf("a-0")], judged.Slices[topology.FanoutSliceOf("b-0")]
	for r, reading := range BehindReadings {
		if a := quiet.Apart[r]; quiet.Held != 1 || a.Reading != reading || a.BehindQuiet.Copies != 99 || a.BehindQuiet.Late != 99 || a.Others.Late != 1 || a.Waits != (Waits{Line: 1}) {
			t.Errorf("a-0's first copy is held as quiet for 3 s: %d held, %+v; want its 99 others behind it, all late", quiet.Held, a)
		}
		if a := busy.Apart[r]; busy.Held != 0 || a.BehindQuiet.Copies != 0 || a.Others.Late != 50 || a.Waits != (Waits{Line: 50}) {
			t.Errorf("b-0's first 50 copies wait 3 s and none is held as quiet: %d held, %+v; want 50 late among the others", busy.Held, a)
		}
		if a := quiet.Apart[r]; quiet.Judged.Late != 100 || quiet.Judged.Copies != a.BehindQuiet.Copies+a.Others.Copies {
			t.Errorf("a-0's slice is judged by %+v, want all its copies, those behind the quiet one too", quiet.Judged)
		}
	}
}

func TestACopyWhoseSliceReadsTheQuietOneLaterStoodBehindItOnlyByWhenTheSliceHadIt(t *testing.T) {
	m := newMeasuredRun()
	delete(m.known, "a-0")
	slice := topology.FanoutSliceOf("a-0")
	quiet, next := m.stored[0], m.stored[4]
	reads := m.run.Slices[slice].Reads
	reads[quiet.LogSeq-1], reads[next.LogSeq-1] = next.LogTime+1e6-m.run.Started.UnixNano(), next.LogTime+2e6-m.run.Started.UnixNano()
	for _, i := range []int{0, 4} {
		m.run.Writes[i].At = next.LogTime + int64(2+i)*1e9 - m.run.Started.UnixNano()
		m.stored[i].StoredAt = m.run.Started.UnixNano() + m.run.Writes[i].At + 1e6
	}
	want := map[string]int64{WhenStored: 0, WhenHad: 1}
	for _, a := range m.judge().Slices[slice].Apart {
		if got := a.Others.Late; got != 2-want[a.Reading] {
			t.Errorf("%s, %d late copies did not stand behind the quiet one, want %d: the slice read the quiet one after the log had the next", a.Reading, got, 2-want[a.Reading])
		}
	}
}

func TestACopyBehindAWriteWithoutAnAnswerIsNotKnownToStandBehindAQuietOne(t *testing.T) {
	m := newMeasuredRun()
	delete(m.known, "a-0")
	m.run.Writes[0].Took, m.run.Writes[0].Failed = (5 * time.Second).Nanoseconds(), true
	for _, a := range m.judge().Slices[topology.FanoutSliceOf("a-0")].Apart {
		if a.BehindQuiet.Copies != 0 || a.Unknown != 1 {
			t.Errorf("%s: a-0's first write got no answer in 5 s: %+v, want its next copy not known to stand behind it, and no other", a.Reading, a)
		}
	}
	if judged := m.judge(); judged.Writes.Late != 0 || judged.Writes.Copies != int64(len(m.run.Writes)-1) {
		t.Errorf("the times of the answers: %+v, want each write's but the one without", judged.Writes)
	}
}

func TestJudgeSaysWhatALateCopyWaitedForTheLongest(t *testing.T) {
	m := newMeasuredRun()
	slice := topology.FanoutSliceOf("a-0")
	seconds := (3 * time.Second).Nanoseconds()
	m.stored[0].StoredAt += seconds
	m.stored[4].StoredAt += seconds
	m.run.Writes[4].At += seconds
	m.run.Slices[slice].Reads[m.stored[4].LogSeq-1] += seconds
	if got := m.judge().Slices[slice].Apart[0].Waits; got != (Waits{Read: 1, Write: 1}) {
		t.Fatalf("a-0's first copy is stored 3 s after it was sent, and the slice has the message of its second 3 s late: %+v", got)
	}
}

func TestJudgeLeavesOutTheCopiesTheDaysRecordNamesAndNotTheProgramsOwn(t *testing.T) {
	m := newMeasuredRun()
	m.window.Records[0].Rested[0], m.window.Records[0].Omitted[0] = true, true
	delete(m.known, "a-0")
	delete(m.known, "b-0")
	m.delay("a-0", 2, 3*time.Second)
	m.delay("b-0", 1, 4*time.Second)
	judged := m.judge()
	a, b := judged.Slices[topology.FanoutSliceOf("a-0")], judged.Slices[topology.FanoutSliceOf("b-0")]
	if a.LeftOut.Copies == 0 || a.Omitted != a.LeftOut.Copies || a.LeftOut.Late != 1 || a.LeftOut.Most < 3 || a.Judged.Late == 0 {
		t.Fatalf("a-0's first two copies are late and the record leaves out the first: %+v, want one late copy left out and the one behind it judged", a)
	}
	if b.HeldJudged == 0 || b.Judged.Late == 0 {
		t.Fatalf("b-0's first copy is late and only the program takes it as one to a quiet session: %+v, want it judged", b)
	}
	m.window.Arrangement.JudgeQuiet = true
	if every := m.judge().Slices[topology.FanoutSliceOf("a-0")]; every.LeftOut.Copies != 0 || every.Judged.Late != a.Judged.Late+1 {
		t.Fatalf("a run that judges quiet copies: %+v, want a-0's first copy among the judged late ones", every)
	}
}

func TestJudgeCountsTheLeadApart(t *testing.T) {
	m := newMeasuredRun()
	m.window.LeadMessages, m.window.From = 20, stageDay.Add(200*time.Millisecond)
	for i := range m.run.Slices {
		m.run.Slices[i].Marks = append(m.run.Slices[i].Marks, MarkPass{Seq: 41, Had: 0.3, Seconds: 0.4})
	}
	m.stored = m.stored[1:]
	m.delay("a-0", 9, 3*time.Second)
	judged := m.judge()
	if len(judged.missed()) != 0 || judged.Messages != 360 || judged.Copies.Owed != 360 || judged.Lead.Owed != 40 || judged.Lead.Missing != 1 {
		t.Fatalf("a run whose lead alone lost a copy and was late: failures %q, %d messages, copies %+v and in the lead %+v; want a pass over the window's 360", judged.missed(), judged.Messages, judged.Copies, judged.Lead)
	}
}

func TestTheClocksDifferenceCountsAgainstEachTimeOfTwoMachines(t *testing.T) {
	near := func(by time.Duration) *measuredRun {
		m := newMeasuredRun()
		for i := range m.stored {
			m.stored[i].StoredAt = m.stored[i].LogTime + (CopyWithin - by).Nanoseconds()
		}
		return m
	}
	m := near(3 * time.Millisecond)
	if judged := m.judge(); len(judged.Failures) != 0 || judged.Slices[0].Judged.ByClock != 0 {
		t.Fatalf("copies stored 3 ms before their time is over, on one clock: %q, want none late", judged.Failures)
	}
	m.apart = 5 * time.Millisecond
	judged := m.judge()
	late, most := int64(0), 0.0
	for _, s := range judged.Slices {
		late += s.Judged.ByClock
		most = max(most, s.Judged.Most)
		if s.Judged.ByClock != s.Judged.Late {
			t.Errorf("slice %d has %d late copies, %d of them by the clocks; want all by the clocks", s.Slice, s.Judged.Late, s.Judged.ByClock)
		}
	}
	if len(judged.Failures) == 0 || late != int64(len(m.stored)) || most > 1.9971 {
		t.Fatalf("the same copies with clocks that can differ by 5 ms: %d late, failures %q, the longest shown as %.4f s; want all %d late and the times as they were read", late, judged.Failures, most, len(m.stored))
	}
	m = newMeasuredRun()
	m.window.Arrangement.Bars = BurstBars
	for s := range m.run.Slices {
		for i := range m.run.Slices[s].Reads {
			m.run.Slices[s].Reads[i] = m.run.LogTimes[i] + (ReadWithin - 3*time.Millisecond).Nanoseconds()
		}
	}
	if judged := m.judge(); judged.Slices[0].Reads.Late != 0 {
		t.Fatalf("reads 3 ms before their time is over, on one clock: %d late, want none", judged.Slices[0].Reads.Late)
	}
	m.apart = 5 * time.Millisecond
	if reads := m.judge().Slices[0].Reads; reads.Late != reads.Messages || reads.ByClock != reads.Late {
		t.Fatalf("the same reads with clocks that can differ by 5 ms: %+v, want all late by the clocks", reads)
	}
	m = newMeasuredRun()
	last := &m.stored[len(m.stored)-1]
	last.StoredAt = last.LogTime + (LostAfter - 3*time.Millisecond).Nanoseconds()
	if judged := m.judge(); judged.Copies.TooLate != 0 {
		t.Fatalf("a copy 3 ms before it is taken as lost, on one clock: %d too late, want none", judged.Copies.TooLate)
	}
	m.apart = 5 * time.Millisecond
	if judged := m.judge(); judged.Copies.TooLate != 1 {
		t.Fatalf("the same copy with clocks that can differ by 5 ms: %d too late, want 1", judged.Copies.TooLate)
	}
}

func TestTheFirstCopiesThatTheServerRefusedAreCounted(t *testing.T) {
	m := newMeasuredRun()
	first := m.run.Writes[0]
	refused, unanswered := first, m.run.Writes[1]
	refused.At, refused.Failed, refused.Refused = first.At-1, true, true
	unanswered.At, unanswered.Failed = unanswered.At-1, true
	later := m.run.Writes[len(m.run.Writes)-1]
	later.At, later.Failed, later.Refused = later.At-1, true, true
	m.run.Writes = append(m.run.Writes, refused, unanswered, later)
	if judged := m.judge(); judged.FirstRefused != 1 || judged.FirstCopies != 4 {
		t.Errorf("%d refused of %d first copies, want 1 of 4: neither one without an answer nor a later one counts", judged.FirstRefused, judged.FirstCopies)
	}
}

func TestTheRowsWritesAreTimedApartFromTheCopies(t *testing.T) {
	m := newMeasuredRun()
	m.run.RowWrites = []RowWrite{
		{At: -time.Second.Nanoseconds(), Took: time.Minute.Nanoseconds()},
		{At: time.Second.Nanoseconds(), Took: (4 * time.Millisecond).Nanoseconds()},
		{At: time.Second.Nanoseconds(), Took: (6 * time.Millisecond).Nanoseconds()},
		{At: time.Second.Nanoseconds(), Took: time.Minute.Nanoseconds(), Failed: true},
	}
	judged := m.judge()
	if rows := judged.RowWrites; rows.Copies != 2 || rows.Median != 0.004 || rows.Most != 0.006 {
		t.Errorf("the rows' writes: %+v, want the two that were answered in the window", rows)
	}
	if judged.Writes.Copies != int64(len(m.run.Writes)) || judged.Writes.Most != 0.019 {
		t.Errorf("the copies' writes: %+v, want them without the rows'", judged.Writes)
	}
}
