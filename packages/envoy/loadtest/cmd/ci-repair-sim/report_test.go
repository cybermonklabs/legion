package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Every read of a head runs the gave-up gap's query (record.go readGaveUp), so the run times it
// beside the step's own query and the view's reading covers both.

func writeExplain(t *testing.T, dir, name string, e Explain) {
	t.Helper()
	b, err := json.Marshal(e)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), b, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestTheViewsReadingFailsOnASlowGaveUpGapQuery(t *testing.T) {
	dir := t.TempDir()
	writeExplain(t, dir, "explain-before.json", Explain{Runs: []float64{12}, MaxMillis: 12, Pass: true,
		GaveUp: &QueryTiming{Head: "simorg/repo-01 at abc", Runs: []float64{150}, MaxMillis: 150, Pass: false}})
	read := viewReading(dir)
	if read.Verdict != Fail {
		t.Errorf("a 150 ms gave-up gap query read %s, want %s", read.Verdict, Fail)
	}
	if !strings.Contains(read.Value, "150.0 ms") {
		t.Errorf("the value %q does not name the gave-up gap query's time", read.Value)
	}
}

func TestTheViewsReadingPassesWhenBothQueriesAreUnder100ms(t *testing.T) {
	dir := t.TempDir()
	writeExplain(t, dir, "explain-after.json", Explain{Runs: []float64{12}, MaxMillis: 12, Pass: true,
		GaveUp: &QueryTiming{Head: "simorg/repo-01 at abc", Runs: []float64{8}, MaxMillis: 8, Pass: true}})
	if read := viewReading(dir); read.Verdict != Pass {
		t.Errorf("both queries under 100 ms read %s, want %s: %s", read.Verdict, Pass, read.Value)
	}
}

func TestTheViewsReadingIsUnknownWithoutAGaveUpGapTiming(t *testing.T) {
	dir := t.TempDir()
	writeExplain(t, dir, "explain-after.json", Explain{Runs: []float64{12}, MaxMillis: 12, Pass: true})
	if read := viewReading(dir); read.Verdict != Unknown {
		t.Errorf("an explain file with no gave-up gap timing read %s, want %s", read.Verdict, Unknown)
	}
}

// worldJSON is a world.json of the brief's phases (1x for an hour, 10x for three, 1x for two) with
// skew, a "Skew" member or "", appended.
func worldJSON(skew string) string {
	return `{"Start":"2026-12-20T08:00:00Z","End":"2026-12-20T14:00:00Z","Phases":[` +
		`{"Name":"1x","Duration":3600000000000,"Scale":1},{"Name":"10x","Duration":10800000000000,"Scale":10},` +
		`{"Name":"1x-after","Duration":7200000000000,"Scale":1}]` + skew + `}`
}

// drawnSkew is a world.json "Skew" member of Step 0b's three pairs, the last with bFirst of its
// 1,000 pairs arriving with the check_suite completed first and largest as its largest skew.
func drawnSkew(bFirst int, largest float64) string {
	return `,"Skew":{"MaxSeconds":120,"Pairs":[` +
		`{"A":"workflow_job completed","B":"check_run completed","Pairs":4000,"BFirst":2010,"P50Seconds":60,"P99Seconds":118.8,"MaxSeconds":120},` +
		`{"A":"check_suite completed","B":"last check_run completed","Pairs":1000,"BFirst":497,"P50Seconds":61,"P99Seconds":118.7,"MaxSeconds":119.9},` +
		fmt.Sprintf(`{"A":"workflow_run completed","B":"check_suite completed","Pairs":1000,"BFirst":%d,"P50Seconds":59,"P99Seconds":118.9,"MaxSeconds":%g}]}`, bFirst, largest)
}

// reportOf runs sim report over a directory holding only world.json, and reads its report.json.
func reportOf(t *testing.T, world string) Report {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "world.json"), []byte(world), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := reportCmd([]string{"-dir", dir}); err != nil {
		t.Fatal(err)
	}
	var r Report
	if err := readJSONFile(filepath.Join(dir, "report.json"), &r); err != nil {
		t.Fatal(err)
	}
	return r
}

// skewReadingOf is r's reading of the drawn skew.
func skewReadingOf(t *testing.T, r Report) Reading {
	t.Helper()
	for _, read := range r.Readings {
		if read.Name == "skew between related deliveries (drawn, not measured)" {
			return read
		}
	}
	t.Fatalf("the report holds no reading of the drawn skew: %+v", r.Readings)
	return Reading{}
}

// Before Step 0b measures production, the report says why its readings are provisional: the skew
// between related deliveries is drawn 0 to 2 minutes apart in either arrival order, not measured,
// and the workflow run's completion arrives on the same side of the suite's as the last check
// run's, so no check run arrives more than 2 minutes after a completion that proves it owed. Where
// world.json names no drawn skew, it says the skew is UNKNOWN instead.
func TestTheReportSaysTheSkewIsDrawnZeroToTwoMinutesInEitherOrder(t *testing.T) {
	r := reportOf(t, worldJSON(drawnSkew(503, 119.9)))
	for _, want := range []string{"drawn, not measured", "0 to 2 minutes apart", "in either order, half each", "Step 0b",
		"the workflow run's completion arrives on the same side of the suite's as the last check run's",
		"no check run arrives more than 2 minutes after either completion"} {
		if !strings.Contains(r.Provisional, want) {
			t.Errorf("the provisional note %q does not say %q", r.Provisional, want)
		}
	}
	if r := reportOf(t, worldJSON("")); !strings.Contains(r.Provisional, "UNKNOWN") || strings.Contains(r.Provisional, "0 to 2 minutes") {
		t.Errorf("with no drawn skew in world.json the provisional note says %q, want the skew UNKNOWN", r.Provisional)
	}
}

// The skew reading posts each of Step 0b's pairs as the world drew it. It passes where no pair is
// more than 2 minutes apart and both arrival orders occur in each; it fails on a pair further
// apart or on one order alone; it is UNKNOWN where world.json names no drawn skew.
func TestTheSkewReadingJudgesEachPairsRangeAndOrders(t *testing.T) {
	for _, c := range []struct {
		name, skew, want string
	}{
		{"each pair within 2 minutes in both orders", drawnSkew(503, 119.9), Pass},
		{"a pair 150 s apart", drawnSkew(503, 150), Fail},
		{"a pair whose check_suite completed never arrives first", drawnSkew(0, 119.9), Fail},
		{"a pair whose check_suite completed always arrives first", drawnSkew(1000, 119.9), Fail},
		{"no drawn skew", "", Unknown},
	} {
		read := skewReadingOf(t, reportOf(t, worldJSON(c.skew)))
		if read.Verdict != c.want {
			t.Errorf("%s: the skew reading is %s (%s), want %s", c.name, read.Verdict, read.Value, c.want)
		}
		if c.want != Unknown && !strings.Contains(read.Value, "workflow_run completed and check_suite completed") {
			t.Errorf("%s: the skew reading's value %q does not name the pair of workflow_run and check_suite completed", c.name, read.Value)
		}
	}
}

// The report tells a run that ran its phases and its tail to the end from one that stopped: the
// run writes ended.json either way. A complete run's end reading passes; a stopped run's is
// UNKNOWN with the reason it stopped, so its report can never read as a pass; a run directory with
// no ended.json is UNKNOWN too.
func TestTheRunsEndReadingTellsAStoppedRunFromACompleteOne(t *testing.T) {
	for _, c := range []struct {
		name, ended, want, says string
	}{
		{"complete", `{"complete":true}`, Pass, "every phase and the tail ran"},
		{"stopped", `{"complete":false,"stopped":"the listener refused every send for 10m0s"}`, Unknown, "the listener refused every send for 10m0s"},
		{"no ended.json", "", Unknown, "ended.json"},
	} {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "world.json"), []byte(worldJSON(drawnSkew(503, 119.9))), 0o600); err != nil {
			t.Fatal(err)
		}
		if c.ended != "" {
			if err := os.WriteFile(filepath.Join(dir, "ended.json"), []byte(c.ended), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if err := reportCmd([]string{"-dir", dir}); err != nil {
			t.Fatal(err)
		}
		var r Report
		if err := readJSONFile(filepath.Join(dir, "report.json"), &r); err != nil {
			t.Fatal(err)
		}
		var end *Reading
		for i := range r.Readings {
			if r.Readings[i].Name == "the run's end" {
				end = &r.Readings[i]
			}
		}
		if end == nil {
			t.Errorf("%s: the report holds no reading of the run's end", c.name)
			continue
		}
		if end.Verdict != c.want || !strings.Contains(end.Value, c.says) {
			t.Errorf("%s: the run's end reads %s (%s), want %s naming %q", c.name, end.Verdict, end.Value, c.want, c.says)
		}
	}
}

// writeFiles writes each named file of files into a new directory and returns it.
func writeFiles(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, text := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// The rig reading counts the sender's losses as sends.json writes them, a list of one line a lost
// delivery: a run with losses fails and names the first, one with none passes. The forced-full
// control (run 20261222T154840Z-46346261adb8-2e49) read UNKNOWN here, a list read as a map.
func TestTheRigReadingCountsTheSendersLossesAsSendsJSONWritesThem(t *testing.T) {
	parked := `{"parked":0}`
	lost := rigReading(writeFiles(t, map[string]string{"parked.json": parked,
		"sends.json": `{"losses":["2026-12-22T16:23:00Z check_run completed run 1 attempt 1: answered 503: service unavailable","x"]}`}))
	if lost.Verdict != Fail || !strings.Contains(lost.Value, "2 deliveries lost") || !strings.Contains(lost.Value, "answered 503") {
		t.Errorf("two losses read %s (%s), want FAIL naming 2 deliveries lost and the first", lost.Verdict, lost.Value)
	}
	for _, none := range []string{`{"losses":[]}`, `{"losses":null}`} {
		if read := rigReading(writeFiles(t, map[string]string{"parked.json": parked, "sends.json": none})); read.Verdict != Pass {
			t.Errorf("sends.json %s read %s (%s), want PASS", none, read.Verdict, read.Value)
		}
	}
}

// A reading whose population is empty has not passed: need 9 with no quiet head in the world, need
// 10 with no need-10 call, and the intake lag with no whole 10x hour in the samples are UNKNOWN, as
// the forced-full control showed them passing on nothing.
func TestAReadingThatEnumeratedNothingIsUnknown(t *testing.T) {
	dir := writeFiles(t, map[string]string{
		"reads.jsonl":   `{"need":"1","read":1}` + "\n",
		"samples.jsonl": `{"at":"2026-12-22T16:30:00Z","metrics":{"envoy_dispatch_ci_intake_lag_messages":"0"}}` + "\n",
	})
	if read := needNineReading(dir, WorldSummary{QuietHeads: map[string]int{}}); read.Verdict != Unknown {
		t.Errorf("need 9 with no quiet head reads %s (%s), want UNKNOWN", read.Verdict, read.Value)
	}
	if read := needTenReading(dir); read.Verdict != Unknown {
		t.Errorf("need 10 with no need-10 call reads %s (%s), want UNKNOWN", read.Verdict, read.Value)
	}
	start := time.Date(2026, 12, 22, 16, 0, 0, 0, time.UTC)
	r := Report{TenXStart: start.Add(10 * time.Minute), TenXEnd: start.Add(30 * time.Minute)}
	if read := lagReading(dir, r); read.Verdict != Unknown {
		t.Errorf("the intake lag with a 20-minute 10x phase reads %s (%s), want UNKNOWN", read.Verdict, read.Value)
	}
}
