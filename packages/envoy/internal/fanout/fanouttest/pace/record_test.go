package pace

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"

	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/fanouttest"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

var stagedFrom = time.Date(2026, 12, 23, 0, 0, 0, 0, time.UTC)

func stagedMessage(t *testing.T, at time.Duration) string {
	t.Helper()
	return stagedDay(t, []string{"a"}, fanouttest.ReplayRecord{Message: &fanouttest.ReplayMessage{Seq: 7, Time: stagedFrom.Add(at), Subject: "notifications.agent.a", DataBytes: 40, To: []int32{0}}})
}

func stagedDay(t *testing.T, sessions []string, records ...fanouttest.ReplayRecord) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "replay.zst")
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	packed, err := zstd.NewWriter(file)
	if err != nil {
		t.Fatal(err)
	}
	end := fanouttest.ReplayEnd{}
	for _, r := range records {
		if r.List != nil {
			end.Lists++
			continue
		}
		end.Messages++
		end.Copies += int64(len(r.Message.To))
	}
	all := append([]fanouttest.ReplayRecord{{Header: &fanouttest.ReplayHeader{Form: fanouttest.ReplayForm, From: stagedFrom, To: stagedFrom.Add(24 * time.Hour), LogFirstSeq: 7, LogEndSeq: 8, Sessions: sessions}}}, records...)
	encoder := json.NewEncoder(packed)
	for _, r := range append(all, fanouttest.ReplayRecord{End: &end}) {
		if err := encoder.Encode(r); err != nil {
			t.Fatal(err)
		}
	}
	if err := packed.Close(); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestARecordIsJudgedAgainAsItWasByABuildThatMakesItsLoad(t *testing.T) {
	replay, out := stagedMessage(t, time.Second), t.TempDir()
	smoke, err := fanouttest.ArrangementOf(fanouttest.Smoke)
	if err != nil {
		t.Fatal(err)
	}
	started := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	rec := &Record{Result: boundRun(smoke), Read: true,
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
	back, err := OpenRecord(filepath.Join(out, recordName), replay)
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
	if _, err := OpenRecord(filepath.Join(out, recordName), replay); err == nil || !strings.Contains(err.Error(), "this build's smoke is") {
		t.Fatalf("a record of a load that this build makes otherwise: %v, want a refusal", err)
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

func TestAShortPlayNeverPassesAndShowsNoLateCopy(t *testing.T) {
	a, err := fanouttest.ArrangementOf("busiest-2m")
	if err != nil {
		t.Fatal(err)
	}
	replay, out := stagedMessage(t, a.From+time.Second), t.TempDir()
	a = a.Cut(5 * time.Second)
	started := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	logged := started.Add(a.Lead + time.Second)
	rec := &Record{Result: boundRun(a), Read: true,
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
	back, err := OpenRecord(filepath.Join(out, recordName), replay)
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
