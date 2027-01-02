package fanouttest

import (
	"bytes"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/fanout/route"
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
	terms  Terms
}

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
				m.stored = append(m.stored, StoredCopy{Session: SetName(m.window.Sessions[to], set, 2), Context: FixtureContext(SetName(m.window.Sessions[to], set, 2)), Seq: uint64(len(m.stored) + 1), Kind: native.SessionMailCopyKindMessage,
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
	judged, _ := Judge(m.window, m.loaded, m.run, m.stored, m.known, m.terms)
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
		{"a copy under the rights of another session", func(m *measuredRun) { m.stored[7].Context = FixtureContext("a-0") }, "1 of 400 copies were stored under another session's rights"},
		{"a copy stored after the wait for the last one", func(m *measuredRun) { m.delay("a-0", 1, LostAfter+3*time.Second) }, "1 of 400 copies were stored too late"},
		{"too many late copies", func(m *measuredRun) { m.delay("a-0", 50, 3*time.Second) }, sliceOf("a-0") + "stored 50 of"},
		{"a slice that reads too slowly", func(m *measuredRun) { m.window.Arrangement.ReadBar = 300 }, "slice 0 read 201.0 messages a second, want at least 300"},
		{"a copy in the mailbox of another session", (*measuredRun).misplaceOne, "1 of 401 stored copies are owed to nobody"},
		{"a notice that names no message", func(m *measuredRun) {
			m.stored = append(m.stored, StoredCopy{Session: "a-0", Seq: 1000, Kind: native.SessionLiveGap, StoredAt: m.stored[0].StoredAt})
		}, "1 of 401 stored copies are owed to nobody"},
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

func (m *measuredRun) misplaceOne() {
	copied := m.stored[0]
	copied.Session, copied.Seq = "b-0", 1000
	m.stored = append(m.stored, copied)
}

func TestACopyThatNobodyIsOwedFailsEachLoadThatAMissingOneFails(t *testing.T) {
	for _, bars := range []Bars{NoBars, CopyBars, BurstBars, RateBars} {
		for _, c := range []struct {
			name  string
			spoil func(*measuredRun)
			want  string
		}{
			{"a missing copy", func(m *measuredRun) { m.stored = m.stored[1:] }, "1 of 400 copies were not stored"},
			{"a copy that nobody is owed", (*measuredRun).misplaceOne, "1 of 401 stored copies are owed to nobody"},
		} {
			t.Run(fmt.Sprintf("%s by the bars %q", c.name, bars), func(t *testing.T) {
				m := newMeasuredRun()
				m.window.Arrangement.Bars = bars
				c.spoil(m)
				if judged := m.judge(); !slices.Equal(judged.missed(), []string{c.want}) {
					t.Fatalf("failures %q, want %q alone", judged.missed(), c.want)
				}
			})
		}
	}
}

func (m *measuredRun) fillToEncodedLength(t *testing.T, i, encoded int) {
	t.Helper()
	message := m.window.Records[i].Message
	message.Source, message.DataBytes = strings.Repeat(`"<\`, 20_000), 500_000
	shorter, _, err := dayMessage(*message, messageID(message.Seq, 0, 2), 0, false, bytes.Repeat([]byte{'x'}, encoded))
	if err != nil {
		t.Fatal(err)
	}
	quotes, backslashes, around := bytes.Count(shorter.Data, []byte{'"'}), bytes.Count(shorter.Data, []byte{'\\'}), len(`""`)
	message.DataBytes = encoded - quotes - backslashes - around
}

func TestTheKindOfACopyIsThatOfItsTextsLength(t *testing.T) {
	const message = 4
	lost := []string{"2 of 400 copies were not stored", "2 of 400 stored copies are owed to nobody"}
	for _, c := range []struct {
		name    string
		encoded int
		kind    string
		want    []string
	}{
		{"at the limit stored as it is", 1_000_000, native.SessionMailCopyKindMessage, nil},
		{"at the limit stored as too large", 1_000_000, native.SessionMailCopyKindTooLarge, lost},
		{"one byte above the limit stored as too large", 1_000_001, native.SessionMailCopyKindTooLarge, nil},
		{"one byte above the limit stored as it is", 1_000_001, native.SessionMailCopyKindMessage, lost},
	} {
		t.Run(c.name, func(t *testing.T) {
			m := newMeasuredRun()
			m.fillToEncodedLength(t, message, c.encoded)
			for set := range 2 {
				m.stored[2*message+set].Kind = c.kind
			}
			judged := m.judge()
			if !slices.Equal(judged.missed(), c.want) {
				t.Errorf("failures %q, want %q", judged.missed(), c.want)
			}
			wrong := int64(0)
			if c.want != nil {
				wrong = 2
			}
			if got := judged.Copies; got.Stored != 400-wrong || got.Missing != wrong || got.Unowed != wrong {
				t.Errorf("copies %+v, want %d missing, %d not owed and the others stored", got, wrong, wrong)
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

func (m *measuredRun) holdUp(from int, blocked time.Duration) {
	for i := from; i < measuredMessages; i++ {
		late := max(0, m.loaded.Sent[from-1]+(4*time.Second).Nanoseconds()-m.loaded.Sent[i])
		m.loaded.Sent[i] += late
		for set := range 2 {
			at := 2*i + set
			m.run.LogTimes[at] += late
			m.run.Writes[at].At += late
			m.stored[at].LogTime += late
			m.stored[at].StoredAt += late
			for _, s := range m.run.Slices {
				s.Reads[at] += late
			}
		}
	}
	m.loaded.Blocked[from] = blocked.Nanoseconds()
}

func TestATimeInWhichAServerHeldUpTheLoaderIsLateStoring(t *testing.T) {
	m := newMeasuredRun()
	m.window.Arrangement.ReadBar = 0
	m.holdUp(20, 4*time.Second)
	judged := m.judge()
	if judged.SentLate != "" || len(judged.Failures) != 0 {
		t.Fatalf("a loader that a server held up for 4 s: %q, failures by the log's times %q; want neither", judged.SentLate, judged.Failures)
	}
	if judged.LoggedLate == "" || judged.Logged.Late < 300 || judged.Logged.Most < 3.9 {
		t.Fatalf("a server held up the loader for 4 s, and %d of %d messages count as stored late (most %.3f s): %q", judged.Logged.Late, judged.Logged.Copies, judged.Logged.Most, judged.LoggedLate)
	}
	if len(judged.FailuresFromSent) == 0 || !strings.Contains(judged.FailuresFromSent[0], "after they were ready to be sent") && !strings.Contains(judged.FailuresFromSent[0], "after their messages were ready to be sent") {
		t.Fatalf("copies up to 4 s after the loader was ready to send their messages: %q, want late ones", judged.FailuresFromSent)
	}
}

func TestTheTimesFromTheLoaderAreNeverMilderThanItsSends(t *testing.T) {
	for _, blocked := range []time.Duration{0, 1500 * time.Millisecond, 4 * time.Second} {
		m := newMeasuredRun()
		m.holdUp(20, blocked)
		_, copies := Judge(m.window, m.loaded, m.run, m.stored, m.known, Terms{})
		earlier := 0
		for _, c := range copies {
			if c.ReadyAt > c.SentAt || c.ReadyAt == 0 {
				t.Fatalf("a call blocked for %s: the loader was ready for %d at %d and sent it at %d", blocked, c.LogSeq, c.ReadyAt, c.SentAt)
			}
			if c.ReadyAt < c.SentAt {
				earlier++
			}
		}
		if len(copies) != 2*measuredMessages || (earlier > 0) != (blocked > 0) {
			t.Errorf("a call blocked for %s: %d of %d copies have an earlier start", blocked, earlier, len(copies))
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
	if len(judged.FailuresFromSent) == 0 || !strings.Contains(judged.FailuresFromSent[0], "after their messages were ready to be sent") {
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
		{"from outside, with a copy that nobody is owed", []func(*measuredRun){outside, (*measuredRun).misplaceOne}, "1 of 401 stored copies are owed to nobody"},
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

func TestJudgeOfARunStoppedByHandTakesTheMessagesWhoseTimeWasOverByThen(t *testing.T) {
	const signalAt = 3 * time.Second
	stopped := func(m *measuredRun) {
		m.terms.ByHand, m.terms.LogRead = m.run.Started.Add(signalAt), true
		m.run.Stopped, m.run.StoppedOutside = "stopped by hand", m.run.Started.Add(signalAt+1500*time.Millisecond)
	}
	copiesFrom := func(from, to time.Duration, do func(*StoredCopy) bool) func(*measuredRun) {
		return func(m *measuredRun) {
			m.stored = slices.DeleteFunc(m.stored, func(c StoredCopy) bool {
				at := time.Duration(c.LogTime - m.run.Started.UnixNano())
				return c.Session == "a-0" && at >= from && at < to && do(&c)
			})
		}
	}
	gone := func(*StoredCopy) bool { return true }
	readsLate := func(from, to time.Duration) func(*measuredRun) {
		return func(m *measuredRun) {
			m.window.Arrangement.Bars = BurstBars
			for i, at := range m.run.LogTimes {
				if at >= from.Nanoseconds() && at < to.Nanoseconds() {
					m.run.Slices[0].Reads[i] = at + (2500 * time.Millisecond).Nanoseconds()
				}
			}
		}
	}
	readsEnd := func(last time.Duration) func(*measuredRun) {
		return func(m *measuredRun) {
			m.window.Arrangement.Bars = BurstBars
			s := &m.run.Slices[0]
			s.Reads = s.Reads[:slices.IndexFunc(m.run.LogTimes, func(at int64) bool { return at >= last.Nanoseconds() })]
		}
	}
	rate := func(bar float64) func(*measuredRun) {
		return func(m *measuredRun) {
			m.window.Arrangement.Paced, m.window.Arrangement.Bars, m.window.Arrangement.ReadBar = false, RateBars, bar
			for i := range m.run.Slices {
				s := &m.run.Slices[i]
				s.Reads, s.Read, s.Seconds, s.Marks[1].Had = nil, 300, 3.001, -1
			}
		}
	}
	for _, c := range []struct {
		name  string
		spoil []func(*measuredRun)
		want  string
	}{
		{"with everything in time", nil, ""},
		{"with copies stored too late", []func(*measuredRun){func(m *measuredRun) { m.delay("a-0", 2, 2500*time.Millisecond) }}, "stored 2 of 50 judged copies"},
		{"with copies not stored, whose time was over", []func(*measuredRun){copiesFrom(0, 40*time.Millisecond, gone)}, "stored 2 of 50 judged copies"},
		{"with copies not stored, whose time was not over", []func(*measuredRun){copiesFrom(time.Second, 2*time.Second, gone)}, ""},
		{"with reads that were too late", []func(*measuredRun){readsLate(0, 30*time.Millisecond)}, "had 6 of 200 messages"},
		{"with reads that were too late only after the stop", []func(*measuredRun){readsLate(time.Second, 2*time.Second)}, ""},
		{"with messages never read, whose time was over", []func(*measuredRun){readsEnd(950 * time.Millisecond)}, "had 10 of 200 messages"},
		{"with messages never read, whose time was not over", []func(*measuredRun){readsEnd(time.Second)}, ""},
		{"with a rate under the bar", []func(*measuredRun){rate(101)}, "read 100.0 messages a second"},
		{"with a rate over the bar", []func(*measuredRun){rate(99)}, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			m := newMeasuredRun()
			stopped(m)
			for _, spoil := range c.spoil {
				spoil(m)
			}
			judged := m.judge()
			got := strings.Join(judged.missed(), "; ")
			if (c.want == "") != (got == "") || !strings.Contains(got, c.want) {
				t.Fatalf("failures %q, want %q; slice 0 up to the stop: %+v", got, c.want, judged.Slices[0].UpToStop)
			}
		})
	}
}

func TestAStoppedRunsLogIsLateOnlyWithTheMessagesDueASecondBeforeTheStop(t *testing.T) {
	storedFrom := func(from, to, after time.Duration) func(*measuredRun) {
		return func(m *measuredRun) {
			for i, at := range m.run.LogTimes {
				if at >= from.Nanoseconds() && at < to.Nanoseconds() {
					m.run.LogTimes[i] = at + after.Nanoseconds()
				}
			}
		}
	}
	storedUntil := func(to time.Duration, read bool) func(*measuredRun) {
		return func(m *measuredRun) {
			m.terms.LogRead = read
			m.run.LogTimes = m.run.LogTimes[:slices.IndexFunc(m.run.LogTimes, func(at int64) bool { return at >= to.Nanoseconds() })]
		}
	}
	for _, c := range []struct {
		name     string
		spoil    func(*measuredRun)
		late, of int64
	}{
		{"all stored at once", func(*measuredRun) {}, 0, 100},
		{"some stored late before the stop", storedFrom(0, 30*time.Millisecond, 1200*time.Millisecond), 6, 100},
		{"some stored only after the stop", storedFrom(400*time.Millisecond, 500*time.Millisecond, 5*time.Second), 20, 100},
		{"those of the last second not stored", storedUntil(500*time.Millisecond, true), 0, 100},
		{"earlier ones not stored either", storedUntil(450*time.Millisecond, true), 10, 100},
		{"the same with a log that nobody read after the stop", storedUntil(450*time.Millisecond, false), 0, 90},
		{"the same with clocks that nobody read", func(m *measuredRun) {
			storedUntil(450*time.Millisecond, true)(m)
			m.terms.NoClocks = true
		}, 0, 90},
		{"some stored 150 ms after the stop with clocks up to 120 ms apart", func(m *measuredRun) {
			storedFrom(490*time.Millisecond, 500*time.Millisecond, 1160*time.Millisecond)(m)
			m.terms.Apart = 120 * time.Millisecond
		}, 2, 100},
		{"the same with clocks up to 200 ms apart", func(m *measuredRun) {
			storedFrom(490*time.Millisecond, 500*time.Millisecond, 1160*time.Millisecond)(m)
			m.terms.Apart = 200 * time.Millisecond
		}, 0, 100},
	} {
		t.Run(c.name, func(t *testing.T) {
			m := newMeasuredRun()
			m.run.Stopped, m.run.StoppedOutside, m.terms.LogRead = "the machine went away", m.run.Started.Add(1500*time.Millisecond), true
			c.spoil(m)
			judged := m.judge()
			if judged.Logged.Late != c.late || judged.Logged.Copies != c.of || (judged.LoggedLate != "") != (c.late > 0) {
				t.Fatalf("%d of %d messages stored late: %q; want %d of %d", judged.Logged.Late, judged.Logged.Copies, judged.LoggedLate, c.late, c.of)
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

func TestAQuietCopyKeepsItsNameWhereTheRunJudgesIt(t *testing.T) {
	m := newMeasuredRun()
	m.window.Records[0].Rested[0] = true
	m.delay("a-0", 1, 3*time.Second)
	for _, judged := range []bool{false, true} {
		m.window.Arrangement.JudgeQuiet = judged
		out, copies := Judge(m.window, m.loaded, m.run, m.stored, m.known, Terms{})
		var quiet []string
		for _, c := range copies {
			if c.Quiet {
				quiet = append(quiet, fmt.Sprintf("%s %d", c.Session, c.LogSeq))
			}
		}
		if want := []string{"a-0 1", "a-1 2"}; !slices.Equal(quiet, want) && !slices.Equal(quiet, []string{want[1], want[0]}) {
			t.Fatalf("quiet copies judged %v: the record names %q as quiet, want %q", judged, quiet, want)
		}
		if q := out.Quiet; q.Copies != 2 || q.Sessions != 2 || q.Most < 3 || q.Median > 1 || q.Answer.Copies != 2 || q.Answer.Median != 0.019 {
			t.Fatalf("quiet copies judged %v: %+v, want the two copies, one of them stored after 3 s, each answered after 19 ms", judged, q)
		}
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
	m.misplaceOne()
	judged := m.judge()
	if len(judged.missed()) != 0 || judged.Messages != 360 || judged.Copies.Owed != 360 || judged.Lead.Owed != 40 || judged.Lead.Missing != 1 || judged.Lead.Unowed != 1 {
		t.Fatalf("a run whose lead alone lost a copy, was late and has one that nobody is owed: failures %q, %d messages, copies %+v and in the lead %+v; want a pass over the window's 360", judged.missed(), judged.Messages, judged.Copies, judged.Lead)
	}
}

func TestALeadCopyStoredBehindOneOfTheWindowIsTheWindowsFault(t *testing.T) {
	for what, again := range map[string]bool{"were stored out of order": false, "were stored twice": true} {
		m := newMeasuredRun()
		m.window.LeadMessages, m.window.From = 20, stageDay.Add(200*time.Millisecond)
		for i := range m.run.Slices {
			m.run.Slices[i].Marks = append(m.run.Slices[i].Marks, MarkPass{Seq: 41, Had: 0.3, Seconds: 0.4})
		}
		last := m.stored[0]
		last.Seq = 1000
		if !again {
			m.stored = m.stored[1:]
		}
		m.stored = append(m.stored, last)
		if judged := m.judge(); !slices.Equal(judged.missed(), []string{"1 of 360 copies " + what}) {
			t.Errorf("a copy of the lead behind the window's last one: failures %q, want that 1 of 360 copies %s", judged.missed(), what)
		}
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
	m.terms.Apart = 5 * time.Millisecond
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
	m.terms.Apart = 5 * time.Millisecond
	if reads := m.judge().Slices[0].Reads; reads.Late != reads.Messages || reads.ByClock != reads.Late {
		t.Fatalf("the same reads with clocks that can differ by 5 ms: %+v, want all late by the clocks", reads)
	}
	m = newMeasuredRun()
	last := &m.stored[len(m.stored)-1]
	last.StoredAt = last.LogTime + (LostAfter - 3*time.Millisecond).Nanoseconds()
	if judged := m.judge(); judged.Copies.TooLate != 0 {
		t.Fatalf("a copy 3 ms before it is taken as lost, on one clock: %d too late, want none", judged.Copies.TooLate)
	}
	m.terms.Apart = 5 * time.Millisecond
	if judged := m.judge(); judged.Copies.TooLate != 1 {
		t.Fatalf("the same copy with clocks that can differ by 5 ms: %d too late, want 1", judged.Copies.TooLate)
	}
}

func TestOnlyALateTimeThatTheClocksCannotHaveMadeIsLate(t *testing.T) {
	for _, c := range []struct {
		name    string
		took    time.Duration
		terms   Terms
		miss    bool
		excused bool
	}{
		{"150 ms over the bar with clocks up to 120 ms apart", CopyWithin + 150*time.Millisecond, Terms{Apart: 120 * time.Millisecond}, true, false},
		{"150 ms over the bar with clocks up to 200 ms apart", CopyWithin + 150*time.Millisecond, Terms{Apart: 200 * time.Millisecond}, false, true},
		{"the same by the clock of one leader", CopyWithin + 150*time.Millisecond, Terms{Apart: 200 * time.Millisecond, OneLeader: true}, true, false},
		{"150 ms over the bar with clocks that nobody read", CopyWithin + 150*time.Millisecond, Terms{NoClocks: true}, false, true},
		{"the same by the clock of one leader that nobody read", CopyWithin + 150*time.Millisecond, Terms{NoClocks: true, OneLeader: true}, true, false},
		{"50 ms under the bar with clocks up to 100 ms apart", CopyWithin - 50*time.Millisecond, Terms{Apart: 100 * time.Millisecond}, true, false},
		{"the same by the clock of one leader with clocks up to 100 ms apart", CopyWithin - 50*time.Millisecond, Terms{Apart: 100 * time.Millisecond, OneLeader: true}, false, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			m := newMeasuredRun()
			m.terms = c.terms
			for i := range m.stored {
				m.stored[i].StoredAt = m.stored[i].LogTime + c.took.Nanoseconds()
			}
			judged := m.judge()
			excused := int64(0)
			for _, s := range judged.Slices {
				excused += s.Judged.Excused
			}
			if (len(judged.Failures) > 0) != c.miss || (excused > 0) != c.excused {
				t.Fatalf("failures %q, %d copies excused by the clocks; want a miss %v and copies excused %v", judged.Failures, excused, c.miss, c.excused)
			}
		})
	}
}

func TestAQuietCopyWithoutAnAnswerCountsWithTheTimeUntilTheProgramsEnd(t *testing.T) {
	m := newMeasuredRun()
	m.window.Records[0].Rested[0] = true
	m.run.Seconds = 2.5
	m.run.Writes[0].Failed = true
	quiet := m.judge().Quiet
	if want := 2.5 - 0.002; quiet.Unanswered != 1 || quiet.Answer.Copies != 2 || quiet.Answer.Most != want || quiet.Answer.Median != 0.019 {
		t.Fatalf("two quiet copies, one of them without an answer: %+v, want the longest %.3f s and the other 0.019 s", quiet, want)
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

// besideServices is the run in a log that others write to as well, without a replica that reports anything.
func (m *measuredRun) besideServices() {
	given := func(seq uint64) uint64 { return 500 + 3*seq }
	m.loaded.Shared, m.loaded.Seqs, m.loaded.FirstSeq, m.loaded.LastSeq = true, nil, given(1), given(2*measuredMessages)
	times := m.run.LogTimes
	m.run.Writes, m.run.Slices, m.run.LogTimes, m.run.TimesFrom = nil, nil, make([]int64, given(2*measuredMessages)-given(1)+1), given(1)
	for i, at := range times {
		seq := given(uint64(i + 1))
		m.loaded.Seqs = append(m.loaded.Seqs, seq)
		m.run.LogTimes[seq-given(1)] = at
	}
	for i := range m.stored {
		m.stored[i].LogSeq = given(m.stored[i].LogSeq)
	}
	m.known, m.terms.StoresOnly = nil, true
}

func TestAPlayBesideServicesIsJudgedByTheNumbersThatTheLogGave(t *testing.T) {
	sliceOf := func(session string) string { return fmt.Sprintf("slice %d ", topology.FanoutSliceOf(session)) }
	m := newMeasuredRun()
	m.besideServices()
	ofAnother := m.stored[0]
	ofAnother.LogSeq, ofAnother.Seq = m.loaded.Seqs[0]+1, 1000
	m.stored = append(m.stored, ofAnother)
	judged := m.judge()
	if len(judged.missed()) != 0 || judged.SentLate != "" || judged.LoggedLate != "" || judged.Copies.Owed != 2*measuredMessages || judged.Copies.Stored != 2*measuredMessages || judged.OfOthers != 1 {
		t.Fatalf("a play that kept every bar: missed %q, sent late %q, logged late %q, copies %+v and %d of another's message; want nothing missed and one of another's", judged.missed(), judged.SentLate, judged.LoggedLate, judged.Copies, judged.OfOthers)
	}
	if len(judged.Slices) != native.FanoutSlices || judged.Slices[0].Reads != (Reads{}) || judged.Slices[0].Apart != nil || judged.CopiesPerSecond == 0 {
		t.Errorf("slices %+v with %.1f copies a second; want all eight, none with a read, and the copies' rate", judged.Slices, judged.CopiesPerSecond)
	}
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
		{"a copy in the mailbox of another session", (*measuredRun).misplaceOne, "1 of 401 stored copies are owed to nobody"},
		{"too many late copies", func(m *measuredRun) {
			for i := range m.stored {
				if m.stored[i].Session == "a-0" {
					m.stored[i].StoredAt += (3 * time.Second).Nanoseconds()
				}
			}
		}, sliceOf("a-0") + "stored 100 of"},
	} {
		m := newMeasuredRun()
		m.besideServices()
		c.spoil(m)
		if judged := m.judge(); !slices.ContainsFunc(judged.missed(), func(f string) bool { return strings.HasPrefix(f, c.want) }) {
			t.Errorf("%s: missed %q, want one that starts %q", c.name, judged.missed(), c.want)
		}
	}
	m = newMeasuredRun()
	m.besideServices()
	gone := m.stored[7]
	m.stored = slices.Delete(m.stored, 7, 8)
	if judged, want := m.judge(), fmt.Sprintf("%s of %shas no copy of %d", gone.Session, sliceOf(gone.Session), gone.LogSeq); !slices.Equal(judged.Copies.Examples, []string{want}) {
		t.Errorf("the missing copy is named %q, want %q", judged.Copies.Examples, want)
	}
}

// TestAListCountsFromItsPlaceInTheLog plays six messages a second apart in two sets, at 110, 111, 120 and so on, to a
// session that takes a topic on between the second and the third, and off between the fourth and the fifth.
func TestAListCountsFromItsPlaceInTheLog(t *testing.T) {
	const on, off, subject = 2500 * time.Millisecond, 4500 * time.Millisecond, issueTopic + "DEMO.DEMO-1.comment.created"
	first, demo, other := issueTopic+"FIRST.>", issueTopic+"DEMO.>", issueTopic+"OTHER.>"
	records := []ReplayRecord{listAt(0, "a", ListKind, first, "notifications.agent.a")}
	for i := range 6 {
		at := time.Duration(i+1) * time.Second
		switch i {
		case 2:
			records = append(records, listAt(on, "a", ListKind, first, demo, "notifications.agent.a"))
		case 4:
			records = append(records, listAt(off, "a", ListKind, first, other, "notifications.agent.a", "notifications.agent.b"))
		}
		var to []int32
		if i == 2 || i == 3 {
			to = []int32{0}
		}
		records = append(records, messageAt(uint64(i+1), at, subject, to...))
	}
	w, err := ReadWindow(replayOf(t, []string{"a"}, records...), Arrangement{Name: "test", From: 500 * time.Millisecond, Span: time.Minute, Sets: 2, Paced: true, NoConditions: true})
	if err != nil {
		t.Fatal(err)
	}
	wrote := func(seq uint64, set int, projects ...string) route.ListEntry {
		e := route.ListEntry{Session: SetName("a", set, 2), Kind: route.EntryList, Seq: seq}
		for _, project := range projects {
			e.Topics = append(e.Topics, fmt.Sprintf("%s%sS%d.>", issueTopic, project, set))
		}
		return e
	}
	inTime := []route.ListEntry{wrote(129, 1, "FIRST", "DEMO"), wrote(145, 1, "FIRST", "OTHER")}
	began := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	at := func(seq uint64) time.Time { return began.Add(time.Duration(seq-105) * 100 * time.Millisecond) }
	for _, c := range []struct {
		name   string
		late   []route.ListEntry
		stood  []uint64
		stored []uint64
		lists  ListsStood
		missed []string
		named  string
	}{
		{"both late", []route.ListEntry{wrote(108, 0, "FIRST"), wrote(135, 0, "FIRST", "DEMO"), wrote(155, 0, "FIRST", "OTHER")}, []uint64{135, 129, 155, 145}, []uint64{140, 150},
			ListsStood{Changes: 4, LatestSeconds: 1, Gained: 1, Dropped: 1}, nil, ""},
		{"both late, and the copy between them lost", []route.ListEntry{wrote(135, 0, "FIRST", "DEMO"), wrote(155, 0, "FIRST", "OTHER")}, []uint64{135, 129, 155, 145}, []uint64{150},
			ListsStood{Changes: 4, LatestSeconds: 1, Gained: 1, Dropped: 1}, []string{"1 of 4 copies were not stored"}, "has no copy of 140"},
		{"both late, and the last copy before the second lost", []route.ListEntry{wrote(135, 0, "FIRST", "DEMO"), wrote(155, 0, "FIRST", "OTHER")}, []uint64{135, 129, 155, 145}, []uint64{140},
			ListsStood{Changes: 4, LatestSeconds: 1, Gained: 1, Dropped: 1}, []string{"1 of 4 copies were not stored"}, "has no copy of 150"},
		{"both late, and a copy from before the first", []route.ListEntry{wrote(135, 0, "FIRST", "DEMO"), wrote(155, 0, "FIRST", "OTHER")}, []uint64{135, 129, 155, 145}, []uint64{130, 140, 150},
			ListsStood{Changes: 4, LatestSeconds: 1, Gained: 1, Dropped: 1}, []string{"1 of 5 stored copies are owed to nobody"}, "of 130 at"},
		{"the first never written", []route.ListEntry{wrote(155, 0, "FIRST", "OTHER")}, []uint64{0, 129, 155, 145}, nil,
			ListsStood{Changes: 4, Absent: 1, LatestSeconds: 1, Gained: 1}, []string{"3 of 5 copies were not stored"}, "has no copy of 130"},
		{"never written", nil, []uint64{0, 129, 0, 145}, []uint64{140},
			ListsStood{Changes: 4, Absent: 2, LatestSeconds: 0.4}, []string{"1 of 4 copies were not stored"}, "has no copy of 130"},
	} {
		t.Run(c.name, func(t *testing.T) {
			seqs, absent, err := w.stood(map[string][]route.ListEntry{"a-0": c.late, "a-1": inTime})
			if err != nil || !slices.Equal(seqs, c.stood) || int64(absent) != c.lists.Absent {
				t.Fatalf("the lists stand at %v, %d of them nowhere, %v; want %v", seqs, absent, err, c.stood)
			}
			l := &Loaded{Shared: true, ListSeqs: seqs, FirstSeq: 110, LastSeq: 161, Messages: 6, Began: began, Ended: at(161), Whole: true}
			run := ReplicaRun{Started: began, TimesFrom: l.FirstSeq}
			for seq := l.FirstSeq; seq <= l.LastSeq; seq++ {
				run.LogTimes = append(run.LogTimes, at(seq).Sub(began).Nanoseconds())
			}
			var stored []StoredCopy
			for set, of := range [][]uint64{c.stored, {131, 141}} {
				for _, seq := range of {
					session := SetName("a", set, 2)
					stored = append(stored, StoredCopy{Session: session, Context: FixtureContext(session), Seq: uint64(len(stored) + 1), Kind: native.SessionMailCopyKindMessage, LogSeq: seq, LogTime: at(seq).UnixNano(), StoredAt: at(seq).Add(time.Millisecond).UnixNano()})
				}
			}
			for i := range 6 {
				l.Seqs, l.Sent, l.Blocked = append(l.Seqs, uint64(110+10*i), uint64(111+10*i)), append(l.Sent, at(uint64(110+10*i)).Sub(began).Nanoseconds()), append(l.Blocked, 0)
			}
			judged, _ := Judge(w, l, run, stored, nil, Terms{StoresOnly: true})
			judged.Lists.LatestSeconds = math.Round(10*judged.Lists.LatestSeconds) / 10
			if judged.Lists != c.lists || !slices.Equal(judged.missed(), c.missed) {
				t.Errorf("the lists are %+v and missed is %q; want %+v and %q", judged.Lists, judged.missed(), c.lists, c.missed)
			}
			if c.named != "" && !slices.ContainsFunc(judged.Copies.Examples, func(example string) bool {
				return strings.HasPrefix(example, "a-0 ") && strings.Contains(example, c.named)
			}) {
				t.Errorf("the copies named are %q, want one of a-0 that %q", judged.Copies.Examples, c.named)
			}
		})
	}
}

func TestALoadWithoutATimeBarAsksForEachCopyAndNotWhenItCame(t *testing.T) {
	m := newMeasuredRun()
	m.window.Arrangement.Bars, m.window.Arrangement.ReadBar, m.window.Arrangement.NoTimeBar = NoBars, 0, "fan-out was stopped"
	m.delay("a-0", 50, 2*LostAfter)
	if judged := m.judge(); len(judged.missed()) != 0 {
		t.Fatalf("copies that came after ten minutes: missed %q, want nothing", judged.missed())
	}
	m.stored = m.stored[1:]
	if judged := m.judge(); !slices.Equal(judged.missed(), []string{"1 of 400 copies were not stored"}) {
		t.Fatalf("without its first copy: missed %q, want that copy", judged.missed())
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
