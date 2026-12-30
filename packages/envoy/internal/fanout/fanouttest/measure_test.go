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
		m.loaded.Sent = append(m.loaded.Sent, at.Nanoseconds())
		for set := range 2 {
			m.run.LogTimes = append(m.run.LogTimes, at.Nanoseconds())
			for _, to := range message.To {
				m.stored = append(m.stored, StoredCopy{Session: SetName(m.window.Sessions[to], set, 2), Seq: uint64(len(m.stored) + 1), Kind: native.SessionMailCopyKindMessage,
					LogSeq: uint64(1 + 2*i + set), LogTime: started.Add(at).UnixNano(), StoredAt: started.Add(at + 20*time.Millisecond).UnixNano()})
			}
		}
	}
	m.loaded.LastSeq = 2 * measuredMessages
	m.loaded.Ended = started.Add(2 * time.Second)
	m.window.Messages = measuredMessages
	for slice := range native.FanoutSlices {
		s := SliceRun{Slice: slice, Done: true, MarkedBehind: map[string]int64{}, Marks: []MarkPass{{Seq: 1, Had: 0.1, Seconds: 0.2}, {Seq: 2 * measuredMessages, Had: 2.1, Seconds: 9}}}
		for _, at := range m.run.LogTimes {
			s.Reads = append(s.Reads, at+time.Millisecond.Nanoseconds())
		}
		m.run.Slices = append(m.run.Slices, s)
	}
	return m
}

func (m *measuredRun) judge() Judged {
	judged, _ := Judge(m.window, m.loaded, m.run, m.stored, m.known)
	return judged
}

func (m *measuredRun) delay(session string, copies int, by time.Duration) {
	for i := range m.stored {
		if m.stored[i].Session == session && copies > 0 {
			m.stored[i].StoredAt += by.Nanoseconds()
			copies--
		}
	}
}

func TestJudgeTakesARunWhoseCopiesAreAllStoredInTimeAndInOrder(t *testing.T) {
	judged := newMeasuredRun().judge()
	if len(judged.Failures) != 0 || judged.SentLate != "" || judged.LoggedLate != "" {
		t.Fatalf("a run that kept every bar: failures %q, sent late %q, logged late %q", judged.Failures, judged.SentLate, judged.LoggedLate)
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
		{"a slice that reads too slowly", func(m *measuredRun) { m.window.Arrangement.ReadBar = 300 }, "slice 0 read 200.0 messages a second, want at least 300"},
	} {
		t.Run(c.name, func(t *testing.T) {
			m := newMeasuredRun()
			c.spoil(m)
			judged := m.judge()
			if !slices.ContainsFunc(judged.Failures, func(f string) bool { return strings.HasPrefix(f, c.want) }) {
				t.Fatalf("failures %q, want one that starts %q", judged.Failures, c.want)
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
	if len(judged.Failures) != 0 || judged.FloodedMarked != 1 || judged.OthersMarked != 0 {
		t.Fatalf("a burst whose flooded session is late: failures %q, %d flooded and %d others marked; want no failure and the flooded one marked", judged.Failures, judged.FloodedMarked, judged.OthersMarked)
	}
	for i := range 5 {
		m.run.Slices[3].Reads[2*i] += (3 * time.Second).Nanoseconds()
	}
	if judged = m.judge(); len(judged.Failures) != 1 || !strings.HasPrefix(judged.Failures[0], "slice 3 had 5 of 400 messages") {
		t.Fatalf("a burst that slice 3 read late: %q, want its 5 late reads alone", judged.Failures)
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
			m.run.Stopped, m.loaded.Sent, m.loaded.Ended = "the machine went away", m.loaded.Sent[:100], m.run.Started.Add(995*time.Millisecond)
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
	if len(judged.Failures) != 0 || judged.LoggedLate == "" {
		t.Fatalf("copies 0.6 s after messages that the log stored 1.5 s late: failures %q, logged late %q; want no failure from the log's times", judged.Failures, judged.LoggedLate)
	}
	if len(judged.FailuresFromSent) == 0 || !strings.Contains(judged.FailuresFromSent[0], "after their messages were sent") {
		t.Fatalf("the same copies 2.1 s after the messages were sent: %q, want late ones", judged.FailuresFromSent)
	}
}

func TestJudgeOfAStoppedRunTakesOnlyTheBarsMissedByThen(t *testing.T) {
	outside := func(m *measuredRun) { m.run.Stopped = "the machine went away" }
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
			got := strings.Join(judged.Failures, "; ")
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
	if judged := m.judge(); len(judged.Failures) != 0 {
		t.Fatalf("a copy within a tenth of the day of the slice's first message: %q, want no failure", judged.Failures)
	}
	m.delay("a-0", 1, 2*time.Second)
	if judged := m.judge(); len(judged.Failures) != 1 || !strings.HasPrefix(judged.Failures[0], "1 of 400 copies were stored too late") {
		t.Fatalf("a copy after a tenth of the day: %q, want it too late", judged.Failures)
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
	if len(judged.Failures) != 0 || judged.Messages != 360 || judged.Copies.Owed != 360 || judged.Lead.Owed != 40 || judged.Lead.Missing != 1 {
		t.Fatalf("a run whose lead alone lost a copy and was late: failures %q, %d messages, copies %+v and in the lead %+v; want a pass over the window's 360", judged.Failures, judged.Messages, judged.Copies, judged.Lead)
	}
}
