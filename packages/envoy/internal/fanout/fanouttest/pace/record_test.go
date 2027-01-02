package pace

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func stagedMessage(t *testing.T, at time.Duration) string {
	t.Helper()
	return stagedDay(t, []string{"a"}, fanouttest.ReplayRecord{Message: &fanouttest.ReplayMessage{Seq: 7, Time: stagedFrom.Add(at), Subject: "notifications.agent.a", DataBytes: 40, To: []int32{0}}})
}

func TestARecordIsJudgedAgainAsItWasByABuildThatMakesItsLoad(t *testing.T) {
	replay, out := stagedMessage(t, time.Second), t.TempDir()
	smoke, err := fanouttest.ArrangementOf(fanouttest.Smoke)
	if err != nil {
		t.Fatal(err)
	}
	started := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	rec := &Record{Result: playedFrom(t, boundRun(smoke), replay), Read: true,
		Loaded: &fanouttest.Loaded{FirstSeq: 1, LastSeq: 1, Messages: 1, Seqs: []uint64{1}, Began: started, Sent: []int64{0}, Blocked: []int64{0}, Ended: started},
		Stored: []fanouttest.StoredCopy{{Session: "a", Context: fanouttest.FixtureContext("a"), Seq: 1, Kind: native.SessionMailCopyKindMessage, LogSeq: 1, LogTime: started.UnixNano(), StoredAt: started.Add(time.Second).UnixNano()}}}
	rec.Result.Run.Started, rec.Result.Run.TimesFrom, rec.Result.Run.LogTimes = started, 1, []int64{0}
	if rec.window, err = readWindow(replay, smoke); err != nil {
		t.Fatal(err)
	}
	if err := rec.Write(out); err != nil {
		t.Fatal(err)
	}
	first, err := rec.Judge(runProcesses, out)
	if err != nil || !strings.HasPrefix(first, "pace PASS") {
		t.Fatalf("the run: %v, want a pass:\n%s", err, first)
	}
	back, err := OpenRecord(filepath.Join(out, recordName), replay, fanouttest.FixtureLists{})
	if err != nil {
		t.Fatal(err)
	}
	again, err := back.Judge(runProcesses, t.TempDir())
	if err != nil || again != first {
		t.Fatalf("the record judged again: %v\n%s\nwant\n%s", err, again, first)
	}
	back.Stored[0].Context = ""
	if older, err := back.Judge(runProcesses, t.TempDir()); err != nil || !strings.Contains(older, "under whose rights is not recorded for 1") {
		t.Fatalf("the record without its copy's context: %v, want a summary that says so:\n%s", err, older)
	}
	back.Stored = nil
	if lost, err := back.Judge(runProcesses, t.TempDir()); err == nil || !strings.HasPrefix(lost, "pace MISS") {
		t.Fatalf("the record without its copy: %v, want a miss:\n%s", err, lost)
	}

	rec.Result.Arrangement.Sets = 2
	if err := rec.Write(out); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenRecord(filepath.Join(out, recordName), replay, fanouttest.FixtureLists{}); err == nil || !strings.Contains(err.Error(), "this build's smoke is") {
		t.Fatalf("a record of a load that this build makes otherwise: %v, want a refusal", err)
	}

	if rec.Result.Arrangement, err = fanouttest.ArrangementOf("busiest-15m-one-set"); err != nil {
		t.Fatal(err)
	}
	rec.Result.Arrangement.JudgeQuiet = false
	replay = stagedMessage(t, 3*time.Hour+31*time.Minute)
	rec.Result = playedFrom(t, rec.Result, replay)
	if err := rec.Write(out); err != nil {
		t.Fatal(err)
	}
	if back, err := OpenRecord(filepath.Join(out, recordName), replay, fanouttest.FixtureLists{}); err != nil || !back.Result.Arrangement.JudgeQuiet {
		t.Fatalf("a record whose load is judged by its quiet copies: %+v, %v; want them judged again", back, err)
	}
}

func playedFrom(t *testing.T, r Result, replay string) Result {
	t.Helper()
	var err error
	if r.Replay, err = fanouttest.HashFile(replay); err != nil {
		t.Fatal(err)
	}
	return r
}

func TestARecordTakesNoOtherDayAndARunNoDriversRecord(t *testing.T) {
	rec, dayOfRecord := besideRecord(t, "busiest-1h")
	out := t.TempDir()
	if err := rec.Write(out); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenRecord(filepath.Join(out, recordName), stagedMessage(t, time.Second), fanouttest.FixtureLists{}); err == nil || !strings.Contains(err.Error(), rec.Result.Replay.SHA256) {
		t.Errorf("beside another staged day: %v, want a refusal that names the sha256 of %s", err, dayOfRecord)
	}
	burst, replay := besideRecord(t, "burst")
	if err := burst.Write(out); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenRecord(filepath.Join(out, recordName), replay, fanouttest.FixtureLists{}); err == nil || !strings.Contains(err.Error(), "only the harness's replica tells") {
		t.Errorf("the record of a play of a load that fan-out's reads judge: %v, want a refusal that says so", err)
	}
	hosts := []string{driversRecord(t, 10, rec.Stored, 0, time.Time{})}
	rec.Result.StoresOnly = false
	if err := rec.Write(out); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenRecord(filepath.Join(out, recordName), dayOfRecord, fanouttest.FixtureLists{}); err == nil || !strings.Contains(err.Error(), "says both that it was played beside services and that it was not") {
		t.Errorf("a record of a load in a shared log that is no play beside services: %v, want a refusal that says so", err)
	}
	if err := rec.ReadHosts(hosts); err == nil || !strings.Contains(err.Error(), "no load driver plays") {
		t.Errorf("the record of a run beside a driver's: %v, want a refusal", err)
	}
}

func topicOf(set int) string { return fmt.Sprintf("notifications.dispatch.issue.DEMOS%d.>", set) }

func listOf(t *testing.T, session, topic string, seq uint64, at int64) fanouttest.StoredList {
	t.Helper()
	body, err := json.Marshal(fanouttest.FixtureListEntry{Session: session, Kind: fanouttest.ListKind, Topics: []string{topic}, Context: rightsOf(session), Change: 2})
	if err != nil {
		t.Fatal(err)
	}
	return fanouttest.StoredList{Seq: seq, Subject: native.SessionListPrefix + session, StoredAt: at, Header: map[string][]string{fanouttest.FixtureListWriteHeader: {strings.Repeat("1", 32)}}, Body: body}
}

func TestTheBuildThatJudgesARecordFindsItsListsAgain(t *testing.T) {
	rec, replay := besideRecord(t, "busiest-1h")
	out, sets := t.TempDir(), rec.window.Arrangement.Sets
	session := fanouttest.SetName("a", 0, sets)
	entry := listOf(t, session, topicOf(0), 90, rec.Loaded.Began.Add(rec.window.Arrangement.Lead+3*time.Second).UnixNano())
	older := make([]uint64, sets)
	older[1] = 91
	for _, c := range []struct {
		name  string
		lists []fanouttest.StoredList
		want  []uint64
	}{
		{"that holds the entries", []fanouttest.StoredList{entry}, append([]uint64{entry.Seq}, make([]uint64, sets-1)...)},
		{"without them", nil, older},
	} {
		rec.Lists, rec.Loaded.ListSeqs = c.lists, older
		if err := rec.Write(out); err != nil {
			t.Fatal(err)
		}
		back, err := OpenRecord(filepath.Join(out, recordName), replay, fanouttest.FixtureLists{})
		if err != nil || !slices.Equal(back.Loaded.ListSeqs, c.want) {
			t.Fatalf("a record %s, whose build found the lists at %v: %v, want them at %v, and they are in %+v", c.name, older, err, c.want, back)
		}
		if first, isThere := back.Loaded.FirstLists[session]; isThere != (c.lists != nil) || isThere && (first.Seq != entry.Seq || first.StoredAt != entry.StoredAt || !slices.Equal(first.Topics, []string{topicOf(0)})) {
			t.Errorf("a record %s has %+v for the first list of %s, want that of the entry at %d where it holds it", c.name, first, session, entry.Seq)
		}
	}
}

func driversRecord(t *testing.T, sets int, got []fanouttest.StoredCopy, took time.Duration, back time.Time) string {
	t.Helper()
	signIns, messages, returns := "session\tat_ns\trights\n", "session\tlog_seq\tgot_ns\treceipt_ns\tmessage_id\tmailbox_seq\n", "session\tasked_ns\tall_ns\treceipt_ns\n"
	for set := range sets {
		session := fanouttest.SetName("a", set, sets)
		signIns += fmt.Sprintf("%s\t%d\t%s\n", session, 1, rightsOf(session))
		if !back.IsZero() {
			returns += fmt.Sprintf("%s\t%d\t\t\n", session, back.UnixNano())
		}
	}
	for _, c := range got {
		at := c.StoredAt + took.Nanoseconds()
		if !back.IsZero() {
			at = max(c.StoredAt, back.UnixNano()) + took.Nanoseconds()
		}
		messages += fmt.Sprintf("%s\t%d\t%d\t%d\tm\t%d\n", c.Session, c.LogSeq, at, at+1, c.Seq)
	}
	dir := t.TempDir()
	for name, text := range map[string]string{"sign-ins.tsv": signIns, "messages.tsv": messages, "returns.tsv": returns, "machine.json": "{}\n"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func rightsOf(session string) string { return fanouttest.FixtureContext("the rights of " + session) }

func besideRecord(t *testing.T, name string) (rec *Record, replay string) {
	t.Helper()
	a, err := fanouttest.ArrangementOf(name)
	if err != nil {
		t.Fatal(err)
	}
	list := func(at time.Duration, topics ...string) fanouttest.ReplayRecord {
		return fanouttest.ReplayRecord{List: &fanouttest.ReplayList{Time: stagedFrom.Add(at), Session: "a", Kind: fanouttest.ListKind, Topics: topics}}
	}
	replay = stagedDay(t, []string{"a"}, list(0, "notifications.agent.a"),
		fanouttest.ReplayRecord{Message: &fanouttest.ReplayMessage{Seq: 7, Time: stagedFrom.Add(a.From + time.Second), Subject: "notifications.agent.a", DataBytes: 40, To: []int32{0}}},
		list(a.From+2*time.Second, "notifications.agent.a", "notifications.dispatch.issue.DEMO.>"))
	started, sent := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC), a.Lead+time.Second
	given := func(set int) uint64 { return uint64(50 + 3*set) }
	rec = &Record{Read: true, LogRead: true,
		Result: playedFrom(t, Result{StoresOnly: true, Arrangement: a, Servers: Servers{Apart: true}}, replay),
		Loaded: &fanouttest.Loaded{Shared: true, FirstSeq: given(0), LastSeq: given(a.Sets - 1), Messages: 1, Began: started, Sent: []int64{sent.Nanoseconds()}, Blocked: []int64{0}, Ended: started.Add(a.Lead + a.Span), Whole: true}}
	for at := started; !at.After(rec.Loaded.Ended); at = at.Add(time.Minute) {
		rec.Result.Servers.Clocks = append(rec.Result.Servers.Clocks, fanouttest.ClockReading{At: at, Ahead: []float64{0, 0.01}, Unknown: []float64{0.001, 0.001}})
	}
	rec.Result.Run.Started, rec.Result.Run.TimesFrom = started, given(0)
	for range given(a.Sets-1) - given(0) + 1 {
		rec.Result.Run.LogTimes = append(rec.Result.Run.LogTimes, sent.Nanoseconds())
	}
	for set := range a.Sets {
		session := fanouttest.SetName("a", set, a.Sets)
		rec.Loaded.Seqs = append(rec.Loaded.Seqs, given(set))
		rec.Stored = append(rec.Stored, fanouttest.StoredCopy{Session: session, Context: rightsOf(session), Seq: uint64(900 + set), Kind: native.SessionMailCopyKindMessage, LogSeq: given(set), LogTime: started.Add(sent).UnixNano(), StoredAt: started.Add(sent + time.Second).UnixNano()})
	}
	if rec.window, err = readWindow(replay, a); err != nil {
		t.Fatal(err)
	}
	return rec, replay
}

func comesInTheLoad(t *testing.T, rec *Record) {
	t.Helper()
	w, l, run, own := rec.window, rec.Loaded, &rec.Result.Run, rec.Stored[4]
	w.Standing = nil
	slices.Reverse(w.Records)
	w.Records[0].List.Time = w.From
	w.Records = append(w.Records, fanouttest.WindowRecord{ReplayRecord: fanouttest.ReplayRecord{Message: &fanouttest.ReplayMessage{Seq: 8, Time: w.Records[1].Message.Time, Subject: "notifications.agent.subagent~YQ~worker"}}})
	w.Messages, l.Messages, l.Sent, l.Blocked = 2, 2, append(l.Sent, l.Sent[0]), append(l.Blocked, 0)
	for range w.Arrangement.Sets {
		l.LastSeq++
		l.Seqs, run.LogTimes = append(l.Seqs, l.LastSeq), append(run.LogTimes, run.LogTimes[0])
	}
	rec.Lists = []fanouttest.StoredList{listOf(t, own.Session, topicOf(4), 100, own.LogTime+5e8)}
	if err := rec.findLists(fanouttest.FixtureLists{}); err != nil {
		t.Fatal(err)
	}
	own.Seq, own.LogSeq = 910, l.Seqs[w.Arrangement.Sets+4]
	rec.Stored = append(rec.Stored, own)
}

func TestADriversRecordThatDisagreesWithThePlayGivesNoTimeAfterTheReturn(t *testing.T) {
	for _, c := range []struct {
		name string
		back func(ended time.Time) time.Time
		says string
	}{
		{"mail for sessions without a return", func(time.Time) time.Time { return time.Time{} },
			"AFTER THE RETURN: NO RESULT, since by the driver's record the hosts of 10 sessions got mail of the load, and the sessions did not come back after the play began"},
		{"returns before the load's end", func(ended time.Time) time.Time { return ended.Add(-time.Second) },
			"AFTER THE RETURN: NO RESULT, since by the driver's record 10 sessions came back before the load's end, so the times leave out the mail that the log stored after that"},
	} {
		rec, _ := besideRecord(t, "before-return-4h")
		if err := rec.ReadHosts([]string{driversRecord(t, 10, rec.Stored, time.Minute, c.back(rec.Loaded.Ended))}); err != nil {
			t.Fatal(err)
		}
		if summary, err := rec.Judge(runProcesses, t.TempDir()); err == nil || !strings.Contains(summary, "pace "+strings.ToUpper(NoResult)+" ") || !strings.Contains(summary, c.says) {
			t.Errorf("%s: %v, want no result and %q:\n%s", c.name, err, c.says, summary)
		}
	}
}

func TestAPlayBesideServicesIsJudgedByItsStoresAndTheDriversRecord(t *testing.T) {
	late := func(by time.Duration) func(*Record) {
		return func(rec *Record) { rec.Stored[4].StoredAt += by.Nanoseconds() }
	}
	const hour, soon = "busiest-1h", time.Millisecond
	for _, c := range []struct {
		name, load string
		spoil      func(*Record)
		took       time.Duration
		outcome    string
		says       string
	}{
		{"each copy in time", hour, func(*Record) {}, soon, Passed, "rights: of the stored copies, 0 under another session's rights\n"},
		{"a copy that is not stored", hour, func(rec *Record) { rec.Stored = rec.Stored[:9] }, soon, Missed, "a-9 of slice "},
		{"a late copy to a session that had rested", hour, late(3 * time.Second), soon, Missed, "stored 1 of 1 judged copies more than 2s after"},
		{"a copy under other rights", hour, func(rec *Record) { rec.Stored[4].Context = rightsOf("a-5") }, soon, Missed, "1 of 10 copies were stored under another session's rights"},
		{"a load that the log refused", hour, func(rec *Record) { rec.Result.Load.Failed = "the log failed the load: no room" }, soon, Missed, "no room"},
		{"clocks that nobody read", hour, func(rec *Record) { rec.Result.Servers.Clocks = nil }, time.Minute, NoResult, "FROM THE LOG TO THE HOST: NO RESULT, since the record lacks how far the machines' clocks differed"},
		{"clocks that nobody could read at one time", hour, func(rec *Record) {
			rec.Result.Servers.Clocks[30] = fanouttest.ClockReading{At: rec.Result.Servers.Clocks[30].At}
		}, time.Minute, NoResult, "FROM THE LOG TO THE HOST: NO RESULT, since for 120 s of the load nobody read how far the machines' clocks differed, over 1m0s"},
		{"clocks that nobody read to the end of the load", hour, func(rec *Record) { rec.Result.Servers.Clocks = rec.Result.Servers.Clocks[:60] }, time.Minute, NoResult, "for 180 s of the load nobody read how far the machines' clocks differed"},
		{"clocks that were read again only after the load", hour, func(rec *Record) {
			rec.Result.Servers.Clocks[62].At = rec.Loaded.Ended.Add(time.Second)
		}, soon, Passed, "the longest time of the load without one was 60.0 s. "},
		{"clocks that were read each minute", hour, func(*Record) {}, soon, Passed, "over 63 readings; 0 more had no answer, and the longest time of the load without one was 60.0 s. "},
		{"a driver by another clock", hour, func(*Record) {}, -time.Second, NoResult, "a host had a copy 1000 ms before its mailbox stored it, and the clocks of the servers and of the machine of pace play can differ by only 12 ms: the driver ran by another clock"},
		{"each message at its host in time", hour, func(*Record) {}, 900 * time.Millisecond, Passed, "FROM THE LOG TO THE HOST: 10 of 10 copies, 100.00%, were at their host within 2s of when the log stored their messages (median 1.900 s, p99 1.900 s, most 1.900 s, without the 0 that never came), for 10 sessions that were there\n"},
		{"messages too late at their host", hour, func(*Record) {}, 1100 * time.Millisecond, Missed, "10 of 10 copies were not at their host within 2s of when the log stored their messages"},
		{"a play that was stopped", hour, func(rec *Record) {
			rec.Result.Run.Stopped, rec.Result.Run.StoppedOutside = "the time is over", rec.Loaded.Ended
		}, soon, NoResult, "the run was stopped: the time is over"},
		{"a copy that fan-out's stop held up", "before-return-4h", late(2 * time.Hour), time.Minute, Passed, "NO TIME BAR: this says nothing of the 2s within which a copy has to come, only of the time that each session took after its return, since "},
		{"sessions that had their mail in time after their return", "before-return-4h", func(*Record) {}, time.Minute, Passed, "AFTER THE RETURN: 0 of 10 sessions did not have all their mail within 5m0s of their return, or of fan-out's last copy for them where that came later (median 60.0 s, longest 60.0 s, without the 0 that never had all)\n"},
		{"sessions that had it too late", "before-return-4h", func(*Record) {}, fanouttest.ReturnWithin + time.Second, Missed, "10 of 10 sessions did not have all their mail within 5m0s"},
		{"copies that wait for sessions that are away", "before-return-4h", func(*Record) {}, time.Minute, Passed, "by the lists as they stood at 19:58:00 of the day, when the load begins. 10 list changes of the day after it are left out. 10 copies wait for the sessions at their return; the day made 10 with its own lists."},
		{"a copy that no stop excuses", "before-return-4h", func(rec *Record) { rec.Stored = rec.Stored[:9] }, time.Minute, Missed, "1 of 10 copies were not stored"},
		{"mail that waited for its session's first list", hour, func(rec *Record) { comesInTheLoad(t, rec) }, soon, Passed, "without a bar: 1 copies, median 0.500 s, p99 0.500 s, longest 0.500 s, that of 62 for a-4\n"},
		{"mail of a subagent from before the first list", hour, func(rec *Record) { comesInTheLoad(t, rec) }, soon, Passed, "KNOWN FAULT OF FAN-OUT, no miss for now: 1 copies and 0 gaps "},
		{"mail that waited, in a record without the lists' entries", hour, func(rec *Record) {
			comesInTheLoad(t, rec)
			rec.Loaded.FirstLists = nil
		}, soon, Passed, "how long 1 of them took cannot be told, since the record lacks when the log stored their session's first entry\n"},
	} {
		t.Run(c.name, func(t *testing.T) {
			rec, _ := besideRecord(t, c.load)
			c.spoil(rec)
			var back time.Time
			if rec.window.Arrangement.Away {
				back = rec.Loaded.Ended.Add(time.Hour)
			}
			if err := rec.ReadHosts([]string{driversRecord(t, 10, rec.Stored, c.took, back)}); err != nil {
				t.Fatal(err)
			}
			out := t.TempDir()
			summary, err := rec.Judge(runProcesses, out)
			if (err == nil) != (c.outcome == Passed) || !strings.Contains(summary, "pace "+strings.ToUpper(c.outcome)+" ") || !strings.Contains(summary, c.says) {
				t.Errorf("%v, want the outcome %q and %q:\n%s", err, c.outcome, c.says, summary)
			}
			if above, _, _ := strings.Cut(summary, "pace "+strings.ToUpper(c.outcome)+" "); strings.Contains(above, "NO TIME BAR: ") != (c.load == "before-return-4h") {
				t.Errorf("above its outcome the summary of %s says %q; want that it has no time bar where it has none", c.load, above)
			}
			data, err := os.ReadFile(filepath.Join(out, "result.json"))
			if err != nil {
				t.Fatal(err)
			}
			var result Result
			if err := json.Unmarshal(data, &result); err != nil {
				t.Fatal(err)
			}
			isNew := rec.window.Standing == nil
			if waited := result.Judged.WaitedTimes; (waited != nil) != isNew || (result.Judged.KnownFault.Copies == 1) != isNew ||
				isNew && rec.Loaded.FirstLists != nil && *waited != (fanouttest.WaitedTimes{Copies: 1, Median: 0.5, P99: 0.5, Most: 0.5, Session: "a-4", LogSeq: 62}) {
				t.Errorf("result.json holds %+v for the mail that waited and %+v for the known fault; want both where a session is new, and only there", waited, result.Judged.KnownFault)
			}
			if len(result.NotMeasured) < 4 || !strings.Contains(summary, "NOT MEASURED: "+result.NotMeasured[0]) {
				t.Errorf("the result does not say what was not measured: %q\n%s", result.NotMeasured, summary)
			}
			var shown struct {
				Replica, Limits json.RawMessage
				Judged          struct{ Slices []map[string]json.RawMessage }
			}
			if err := json.Unmarshal(data, &shown); err != nil {
				t.Fatal(err)
			}
			if slice := shown.Judged.Slices[0]; shown.Replica != nil || shown.Limits != nil || slice["judged"] == nil || slice["reads"] != nil || slice["place_seconds"] != nil || slice["apart"] != nil {
				t.Errorf("result.json holds a replica %s, its limits %s and a slice %s; want nothing that only a replica reports", shown.Replica, shown.Limits, slice)
			}
		})
	}
}

func TestTimesAtTheHostsThatNobodyMadeGiveNoResult(t *testing.T) {
	rec, _ := besideRecord(t, "before-return-4h")
	if err := rec.ReadHosts([]string{driversRecord(t, 10, nil, 0, time.Time{})}); err != nil {
		t.Fatal(err)
	}
	summary, err := rec.Judge(runProcesses, t.TempDir())
	for _, want := range []string{"pace NO RESULT ", "10 of 10 copies. Of these, 10 are excused", "AFTER THE RETURN: NO RESULT, since by the driver's record no session for which mail waited came back\n", "  not in it: 10 sessions for which mail waited and which did not come back\n"} {
		if err == nil || !strings.Contains(summary, want) {
			t.Errorf("sessions of which none came back: %v, want no result with %q:\n%s", err, want, summary)
		}
	}
	r := Result{StoresOnly: true, Judged: fanouttest.Judged{HostTimes: &fanouttest.HostTimes{NotThere: 10}}}
	if err := r.Settle(nil); err == nil || !slices.Contains(r.NoResult, "by the driver's record no session was there for any of the window's copies") {
		t.Errorf("with no session there: %v, no result for %q; want none for want of a session", err, r.NoResult)
	}
}

func TestAPlaysRecordGivesItsResultOnceItIsJudgedBesideTheDrivers(t *testing.T) {
	rec, replay := besideRecord(t, "busiest-1h")
	out := t.TempDir()
	if err := rec.Write(out); err != nil {
		t.Fatal(err)
	}
	summary, err := rec.Judge(runProcesses, out)
	if err == nil || !strings.Contains(summary, "pace NO RESULT ") || !strings.Contains(summary, "no driver's record says with which rights the sessions of 10 copies signed in") ||
		!strings.Contains(summary, "when a message was at its session's host, since no driver's record was given: the 2s end at the mailbox") {
		t.Fatalf("without the driver's record: %v, want no result for want of the rights:\n%s", err, summary)
	}
	if want := "judged by the log and the mailboxes alone."; !strings.Contains(summary, want) {
		t.Errorf("without the driver's record the summary lacks %q:\n%s", want, summary)
	}
	back, err := OpenRecord(filepath.Join(out, recordName), replay, fanouttest.FixtureLists{})
	if err != nil {
		t.Fatal(err)
	}
	if err := back.ReadHosts([]string{driversRecord(t, 10, back.Stored, time.Millisecond, time.Time{})}); err != nil {
		t.Fatal(err)
	}
	if summary, err = back.Judge(runProcesses, out); err != nil || !strings.Contains(summary, "each of 10 copies reached its host, by the driver's record") {
		t.Errorf("beside the driver's record: %v, want a pass:\n%s", err, summary)
	}
	if want := "judged by the log, the mailboxes and the driver's record."; !strings.Contains(summary, want) {
		t.Errorf("beside the driver's record the summary lacks %q:\n%s", want, summary)
	}
	if err := back.ReadHosts([]string{driversRecord(t, 10, back.Stored[1:], time.Millisecond, time.Time{})}); err != nil {
		t.Fatal(err)
	}
	summary, err = back.Judge(runProcesses, out)
	named := "the copy of 50 at 900 in the mailbox of a-0"
	if err == nil || !strings.Contains(summary, "IN A MAILBOX AND NEVER AT THEIR HOST, by the driver's record: 1 of 10 copies. Of these, 0 are excused") || !strings.Contains(summary, "1 of 10 stored copies never reached their host") || !strings.Contains(summary, named) {
		t.Errorf("beside a driver's record that lacks a message: %v, want a miss that names %q:\n%s", err, named, summary)
	}
	if rows := strings.Split(unpacked(t, filepath.Join(out, "unreached.tsv.gz")), "\n"); len(rows) != 3 || !strings.HasPrefix(rows[1], "a-0\t") || !strings.Contains(rows[1], "\t900\t50\t") {
		t.Errorf("unreached.tsv.gz holds %q, want the one copy", rows)
	}
}

func TestAServersStopIsNamedWithTheCopiesThatWereLateAfterIt(t *testing.T) {
	judged := func(stop string, short bool) (Result, string) {
		rec, _ := besideRecord(t, "busiest-1h")
		rec.Result.Arrangement.Short = short
		for i, by := range map[int]time.Duration{4: 0, 5: 0, 6: -time.Minute, 7: 11 * time.Minute} {
			rec.Result.Run.LogTimes[3*i] += by.Nanoseconds()
			rec.Stored[i].LogTime += by.Nanoseconds()
			rec.Stored[i].StoredAt += (by + 3*time.Second).Nanoseconds()
		}
		if err := rec.ReadHosts([]string{driversRecord(t, 10, rec.Stored, time.Millisecond, time.Time{})}); err != nil {
			t.Fatal(err)
		}
		if stop != "" {
			if err := rec.NoteStop(stop); err != nil {
				t.Fatal(err)
			}
		}
		out := t.TempDir()
		summary, _ := rec.Judge(runProcesses, out)
		data, err := os.ReadFile(filepath.Join(out, "result.json"))
		if err != nil {
			t.Fatal(err)
		}
		var result Result
		if err := json.Unmarshal(data, &result); err != nil {
			t.Fatal(err)
		}
		return result, summary
	}
	without, unsaid := judged("", false)
	with, summary := judged("n2,2026-12-30T12:02:01.5Z,2026-12-30T12:02:41.5Z", false)
	stop := with.Judged.Stop
	if stop == nil || stop.Server != "n2" || stop.Back.Sub(stop.At) != 40*time.Second || stop.Judged.Copies != 8 || stop.Judged.Late != 2 || stop.LeftOut.Copies != 0 {
		t.Errorf("the stop is %+v; want n2, 40 s, and 2 late ones of the 8 copies under way in the ten minutes after it", stop)
	}
	if want := "server n2 was stopped at 2026-12-30T12:02:01.5Z and was back at 2026-12-30T12:02:41.5Z, 40.0 s later; of the copies under way in the 10m0s after its stop, judged 2 of 8 late"; !strings.Contains(summary, want) {
		t.Errorf("the summary lacks %q:\n%s", want, summary)
	}
	if without.Judged.Stop != nil || without.Outcome != Missed || with.Outcome != Missed || !slices.Equal(with.Failures, without.Failures) {
		t.Errorf("with the stop the run is a %s for %q, and without it a %s for %q; want the same miss", with.Outcome, with.Failures, without.Outcome, without.Failures)
	}
	if want := "NO SERVER'S STOP WAS GIVEN (-server-stop)"; !strings.Contains(unsaid, want) || strings.Contains(summary, want) || strings.Contains(summary, "BEFORE THE WINDOW") {
		t.Errorf("without a stop, want %q and no word of it with one:\n%s\n%s", want, unsaid, summary)
	}
	if _, early := judged("n2,2026-12-30T12:01:59Z,2026-12-30T12:02:30Z", false); !strings.Contains(early, "THAT STOP WAS BEFORE THE WINDOW, which began at 2026-12-30T12:02:00Z") {
		t.Errorf("a stop before the window is not called one:\n%s", early)
	}
	if short, said := judged("n2,2026-12-30T12:02:01.5Z,2026-12-30T12:02:41.5Z", true); !strings.Contains(said, "server n2 was stopped at") || regexp.MustCompile(`[0-9] late`).MatchString(said) || short.Judged.Stop.Judged.Copies != 0 {
		t.Errorf("a short play shows %+v after the stop, want the stop alone:\n%s", short.Judged.Stop, said)
	}
	rec, _ := besideRecord(t, "busiest-1h")
	for stop, want := range map[string]string{
		"n2,2026-12-30T12:30:00Z":                      "is no server's stop",
		",2026-12-30T12:30:00Z,2026-12-30T12:31:00Z":   "is no server's stop",
		"n2,12:30,2026-12-30T12:31:00Z":                "cannot parse",
		"n2,2026-12-30T12:31:00Z,2026-12-30T12:30:00Z": "which is not after",
		"n2,2026-12-30T11:59:59Z,2026-12-30T12:30:00Z": "no load was played at 2026-12-30T11:59:59Z",
		"n2,2026-12-30T13:02:01Z,2026-12-30T13:03:00Z": "no load was played at 2026-12-30T13:02:01Z",
	} {
		if err := rec.NoteStop(stop); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("the stop %q: %v, want a refusal with %q", stop, err, want)
		}
	}
}

func TestTheSummaryAndTheResultNameTheMailOfASessionThatEndedBeforeTheLoad(t *testing.T) {
	a, err := fanouttest.ArrangementOf("busiest-2m")
	if err != nil {
		t.Fatal(err)
	}
	const session = "gone"
	at := func(after time.Duration) time.Time { return stagedFrom.Add(after) }
	replay := stagedDay(t, []string{session},
		fanouttest.ReplayRecord{List: &fanouttest.ReplayList{Time: at(0), Session: session, Kind: fanouttest.ListKind, Topics: []string{"notifications.agent.gone"}}},
		fanouttest.ReplayRecord{List: &fanouttest.ReplayList{Time: at(time.Hour), Session: session, Kind: fanouttest.OwnEndKind, Topics: []string{}}},
		fanouttest.ReplayRecord{Message: &fanouttest.ReplayMessage{Seq: 70, Time: at(a.From + time.Second), Subject: "notifications.agent.gone", To: []int32{0}}},
		fanouttest.ReplayRecord{Message: &fanouttest.ReplayMessage{Seq: 71, Time: at(a.From + 2*time.Second), Subject: "notifications.agent.gone", To: []int32{0}}},
	)
	for _, short := range []bool{false, true} {
		t.Run(fmt.Sprintf("cut short %v", short), func(t *testing.T) {
			of := a
			if short {
				of = a.Cut(5 * time.Second)
			}
			started, out := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC), t.TempDir()
			rec := &Record{Result: boundRun(of), Read: true,
				Loaded: &fanouttest.Loaded{FirstSeq: 1, LastSeq: 32, Messages: 2, Seqs: []uint64{1, 17}, Began: started, Sent: []int64{0, 0}, Blocked: []int64{0, 0}, Ended: started}}
			if rec.window, err = readWindow(replay, of); err != nil {
				t.Fatal(err)
			}
			summary, _ := rec.Judge(runProcesses, out)
			for _, want := range []string{
				"copies: 0 owed, 0 stored, 0 missing",
				"direct mail that the day owes and this load does not, since its session ended before the load: 2 messages, 32 copies",
				"  message 70 of the day to gone, 1 to 16 in the log",
				"  message 71 of the day to gone, 17 to 32 in the log",
			} {
				if !strings.Contains(summary, want+"\n") && !strings.Contains(summary, want+",") {
					t.Errorf("the summary lacks %q:\n%s", want, summary)
				}
			}
			data, err := os.ReadFile(filepath.Join(out, "result.json"))
			if err != nil {
				t.Fatal(err)
			}
			var result Result
			if err := json.Unmarshal(data, &result); err != nil {
				t.Fatal(err)
			}
			if got := result.Judged.EndedBefore; got.Messages != 2 || got.Copies != 32 || len(got.Mail) != 2 || got.Mail[1].LogFirst != 17 {
				t.Errorf("result.json names the mail left out as %+v, want both messages in 16 sets", got)
			}
		})
	}
}

func TestAShortPlayBesideADriversRecordSaysWhatCanBeJudgedAndShowsNoTimeOfIt(t *testing.T) {
	for _, c := range []struct {
		name, load string
		back       time.Duration
		says       string
	}{
		{"a session that came in the load", "busiest-1h", 0, "KNOWN FAULT OF FAN-OUT, no miss for now: 1 copies and 0 gaps "},
		{"sessions that were there", "busiest-1h", 0, "FROM THE LOG TO THE HOST: 10 copies to 10 sessions that were there can be judged. A short play shows none of their times\n"},
		{"sessions that came back", "before-return-4h", time.Hour, "AFTER THE RETURN: 10 sessions for which mail waited came back and can be judged. A short play shows none of their times\n"},
		{"sessions without a return", "before-return-4h", 0, "AFTER THE RETURN: NO RESULT, since by the driver's record the hosts of 10 sessions got mail of the load"},
	} {
		rec, _ := besideRecord(t, c.load)
		rec.Result.Arrangement.Short = true
		if strings.HasPrefix(c.name, "a session ") {
			comesInTheLoad(t, rec)
		}
		var back time.Time
		if c.back != 0 {
			back = rec.Loaded.Ended.Add(c.back)
		}
		if err := rec.ReadHosts([]string{driversRecord(t, 10, rec.Stored, 10*time.Minute, back)}); err != nil {
			t.Fatal(err)
		}
		out := t.TempDir()
		summary, err := rec.Judge(runProcesses, out)
		if err == nil || !strings.Contains(summary, "pace SHORT PLAY ") || !strings.Contains(summary, c.says) {
			t.Errorf("%s: %v, want a short play that says %q:\n%s", c.name, err, c.says, summary)
		}
		result, err := os.ReadFile(filepath.Join(out, "result.json"))
		if err != nil {
			t.Fatal(err)
		}
		if shown := regexp.MustCompile(`[0-9] late|only of the time|had all its mail|waited_times|without a bar|"(late|median|p99|most)": *[1-9]`).FindString(summary + string(result)); shown != "" {
			t.Errorf("%s: a short play whose mail took ten minutes shows it with %q:\n%s", c.name, shown, summary)
		}
	}
}

func TestAShortPlayNeverPassesAndShowsNoLateCopy(t *testing.T) {
	a, err := fanouttest.ArrangementOf("busiest-2m")
	if err != nil {
		t.Fatal(err)
	}
	replay, out := stagedMessage(t, a.From+time.Second), t.TempDir()
	a = a.Cut(5 * time.Second)
	started := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	logged := started.Add(a.Lead + time.Second)
	rec := &Record{Result: playedFrom(t, boundRun(a), replay), Read: true,
		Loaded: &fanouttest.Loaded{FirstSeq: 1, LastSeq: uint64(a.Sets), Messages: 1, Seqs: []uint64{1}, Began: started, Sent: []int64{logged.Sub(started).Nanoseconds()}, Blocked: []int64{0}, Ended: logged}}
	rec.Result.Run.Started, rec.Result.Run.TimesFrom = started, 1
	for set := range a.Sets {
		seq := uint64(set + 1)
		rec.Result.Run.LogTimes = append(rec.Result.Run.LogTimes, logged.Sub(started).Nanoseconds())
		rec.Stored = append(rec.Stored, fanouttest.StoredCopy{Session: fanouttest.SetName("a", set, a.Sets), Context: fanouttest.FixtureContext(fanouttest.SetName("a", set, a.Sets)), Seq: seq, Kind: native.SessionMailCopyKindMessage, LogSeq: seq, LogTime: logged.UnixNano(), StoredAt: logged.Add(3 * time.Second).UnixNano()})
	}
	if err := rec.Write(out); err != nil {
		t.Fatal(err)
	}
	back, err := OpenRecord(filepath.Join(out, recordName), replay, fanouttest.FixtureLists{})
	if err != nil {
		t.Fatal(err)
	}
	summary, err := back.Judge(runProcesses, out)
	if err == nil || !strings.Contains(err.Error(), "never a pass") {
		t.Errorf("a short play whose copies are all stored: %v, want an error that calls it no pass", err)
	}
	if !strings.HasPrefix(summary, "SHORT PLAY of 5s: NO TRIAL AND NO RUN.") || !strings.Contains(summary, "copies: 16 owed, 16 stored, 0 missing") {
		t.Errorf("the summary does not open as a short play's, or lacks its copies:\n%s", summary)
	}
	if strings.Contains(summary, "the record lacks when") {
		t.Errorf("the summary of a whole record says that times are missing:\n%s", summary)
	}
	if !strings.Contains(summary, "requests without an answer: 0 waits") {
		t.Errorf("the summary does not say how often the replica waited for an answer:\n%s", summary)
	}
	result, err := os.ReadFile(filepath.Join(out, "result.json"))
	if err != nil {
		t.Fatal(err)
	}
	late := regexp.MustCompile(`[0-9] late|more than 2s|"(late|p99|most)": *[1-9]`)
	if shown := late.FindString(summary + string(result)); shown != "" {
		t.Errorf("a short play whose copies took 3 s shows it with %q:\n%s", shown, summary)
	}
}
