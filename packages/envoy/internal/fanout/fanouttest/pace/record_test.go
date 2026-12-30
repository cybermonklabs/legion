package pace

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/listenerwire/native"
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
		Stored: []fanouttest.StoredCopy{{Session: "a", Seq: 1, Kind: native.SessionMailCopyKindMessage, LogSeq: 1, LogTime: started.UnixNano(), StoredAt: started.Add(time.Second).UnixNano()}}}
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
		rec.Stored = append(rec.Stored, fanouttest.StoredCopy{Session: fanouttest.SetName("a", set, a.Sets), Seq: seq, Kind: native.SessionMailCopyKindMessage, LogSeq: seq, LogTime: logged.UnixNano(), StoredAt: logged.Add(3 * time.Second).UnixNano()})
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
