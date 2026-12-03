package main

import (
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// The fixtures of testdata/ are captured from real runs of testdata/sample/, each with the command
// that captured it, run from packages/envoy. The sample package sits under testdata, which ./...
// never builds, so its failing and panicking samples run only when a command names it.
//
//	go test -count=1 -json -run '^TestSamplePasses$' ./scripts/edit-cost-job/verdict/testdata/sample/ > scripts/edit-cost-job/verdict/testdata/pass.json
//	go test -count=1 -json -run '^TestSampleFailsNamed$' ./scripts/edit-cost-job/verdict/testdata/sample/ > scripts/edit-cost-job/verdict/testdata/fail-marked.json
//	go test -count=1 -json -run '^TestSampleFailsOther$' ./scripts/edit-cost-job/verdict/testdata/sample/ > scripts/edit-cost-job/verdict/testdata/fail-other.json
//	go test -count=1 -json -run '^TestSamplePanics$' ./scripts/edit-cost-job/verdict/testdata/sample/ > scripts/edit-cost-job/verdict/testdata/fail-panic.json
//	go test -count=1 -json -run '^TestSampleSkips$' ./scripts/edit-cost-job/verdict/testdata/sample/ > scripts/edit-cost-job/verdict/testdata/skip.json
//	go test -count=1 -json -run '^(TestSamplePasses|TestSampleMissing)$' ./scripts/edit-cost-job/verdict/testdata/sample/ > scripts/edit-cost-job/verdict/testdata/missing.json
//	go test -count=1 -json -run '^$' -bench '^BenchmarkSample$' -benchmem -benchtime=6x -count=6 ./scripts/edit-cost-job/verdict/testdata/sample/ > scripts/edit-cost-job/verdict/testdata/bench.json
//
// bench-missing.json is bench.json with one benchmark line cut, so a row ran five times:
//
//	awk 'NR != 80' scripts/edit-cost-job/verdict/testdata/bench.json > scripts/edit-cost-job/verdict/testdata/bench-missing.json
//
// bench-split.json is bench.json with its line 80 split as the route benchmark's access log splits
// a row: the name left open, a log line, then the numbers:
//
//	python3 -c 'import json; out = []
//	for n, line in enumerate(open("bench.json"), 1):
//	    if n != 80: out.append(line); continue
//	    e = json.loads(line); name, rest = e["Output"].split("\t", 1)
//	    for text in (name + "\t", "2026/12/03 15:10:27 INFO dispatch: request method=POST status=200\n", rest):
//	        out.append(json.dumps(dict(e, Output=text), separators=(",", ":")) + "\n")
//	open("bench-split.json", "w").writelines(out)'   # run in scripts/edit-cost-job/verdict/testdata

// fixture reads one captured file of testdata/.
func fixture(t *testing.T, name string) *reading {
	t.Helper()
	read, err := readReading(filepath.Join("testdata", name))
	if err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	return read
}

// aPass is what the table holds a parity test, or a test of new behaviour at the head of an
// acceptance run, to; aNamedFailure is what it holds a test of new behaviour at the base to.
var (
	aPass         = expectation{Pass: true}
	aNamedFailure = expectation{Row: "the sample's named row"}
)

func TestTheVerdictReadsEachCapturedOutcome(t *testing.T) {
	t.Parallel()

	for _, row := range []struct {
		name    string
		file    string
		test    string
		want    expectation
		verdict string // the empty string where the outcome is the one the table holds
	}{
		{"a pass where the table holds a pass", "pass.json", "TestSamplePasses", aPass, ""},
		{"a pass where the table holds the base's failure", "pass.json", "TestSamplePasses", aNamedFailure, "it passed, where this tree holds its failure on the sample's named row"},
		{"the named failure, counted only with its marker", "fail-marked.json", "TestSampleFailsNamed", aNamedFailure, ""},
		{"the named failure where the table holds a pass", "fail-marked.json", "TestSampleFailsNamed", aPass, "it failed"},
		{"a failure for another reason", "fail-other.json", "TestSampleFailsOther", aNamedFailure, "it failed without the EDITCOST-EXPECTED marker"},
		{"a failure for another reason where the table holds a pass", "fail-other.json", "TestSampleFailsOther", aPass, "it failed"},
		{"a panic, marker and all", "fail-panic.json", "TestSamplePanics", aNamedFailure, "it panicked"},
		{"a panic where the table holds a pass", "fail-panic.json", "TestSamplePanics", aPass, "it panicked"},
		{"a skip", "skip.json", "TestSampleSkips", aPass, "it skipped"},
		{"a skip where the table holds the base's failure", "skip.json", "TestSampleSkips", aNamedFailure, "it skipped"},
		{"a name the run holds nothing of", "missing.json", "TestSampleMissing", aPass, "the run holds no event of it"},
		{"the name the same run did run", "missing.json", "TestSamplePasses", aPass, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			got := judge(fixture(t, row.file), row.test, row.want)
			switch {
			case row.verdict == "" && got != "":
				t.Fatalf("%s of %s: the verdict refused it: %s", row.test, row.file, got)
			case row.verdict != "" && !strings.Contains(got, row.verdict):
				t.Fatalf("%s of %s: the verdict answered %q, which does not name %q", row.test, row.file, got, row.verdict)
			}
		})
	}

	t.Run("the marker the fixture printed", func(t *testing.T) {
		t.Parallel()
		read := fixture(t, "fail-marked.json")
		test := read.Tests["TestSampleFailsNamed"]
		if test == nil {
			t.Fatal("fail-marked.json holds no TestSampleFailsNamed")
		}
		if want := "EDITCOST-EXPECTED c-edit-cost the sample's named row"; test.Marker != want {
			t.Fatalf("the marker read %q, and the fixture printed %q", test.Marker, want)
		}
		if read.Panicked {
			t.Fatal("a named failure was read as a panic")
		}
	})

	t.Run("a test that logs the word panic is no panic", func(t *testing.T) {
		t.Parallel()
		// The testing package indents what a test logs, and a panic's own first line stands at
		// the line's first column.
		if panicLine("    sample_test.go:49: panic: the row recovers this one\n") {
			t.Fatal("a logged line was read as a panic")
		}
		if !panicLine("panic: runtime error: index out of range [1] with length 0\n") {
			t.Fatal("a panic's first line was not read as one")
		}
	})

	t.Run("six runs of each benchmark row", func(t *testing.T) {
		t.Parallel()
		rows, err := readBench(filepath.Join("testdata", "bench.json"))
		if err != nil {
			t.Fatalf("read bench.json: %v", err)
		}
		if len(rows) != 8 {
			t.Fatalf("bench.json holds %d rows, and the capture ran 8", len(rows))
		}
		taken, err := medians(rows, benchRuns)
		if err != nil {
			t.Fatalf("the medians of bench.json: %v", err)
		}
		warm := taken["BenchmarkSample/size=100KiB/warm"]
		for _, metric := range []string{"ns/op", bytesPerOp, "allocs/op", markdownBytes} {
			if _, held := warm[metric]; !held {
				t.Fatalf("the 100 KiB warm row reported no %s; it reported %v", metric, warm)
			}
		}
		if warm[markdownBytes] != 101112 {
			t.Fatalf("the 100 KiB warm row reports %v markdown-bytes, and the fixture is 101,112 bytes", warm[markdownBytes])
		}
		if warm[bytesPerOp] < float64(101112) {
			t.Fatalf("the 100 KiB warm row allocates %v bytes, below the one copy it makes", warm[bytesPerOp])
		}
	})

	t.Run("a missing benchmark row", func(t *testing.T) {
		t.Parallel()
		rows, err := readBench(filepath.Join("testdata", "bench-missing.json"))
		if err != nil {
			t.Fatalf("read bench-missing.json: %v", err)
		}
		_, err = medians(rows, benchRuns)
		if err == nil {
			t.Fatal("the medians of a file with a benchmark line cut were taken all the same")
		}
		if !strings.Contains(err.Error(), "ran 5 times, not 6") {
			t.Fatalf("the refusal reads %v, and it does not name the row's five runs", err)
		}
	})

	t.Run("a benchmark row split by the row's own output", func(t *testing.T) {
		t.Parallel()
		whole, err := readBench(filepath.Join("testdata", "bench.json"))
		if err != nil {
			t.Fatalf("read bench.json: %v", err)
		}
		split, err := readBench(filepath.Join("testdata", "bench-split.json"))
		if err != nil {
			t.Fatalf("read bench-split.json: %v", err)
		}
		if !reflect.DeepEqual(split, whole) {
			t.Fatalf("the split file reads as %d rows, %v of the 1 MiB render row; the whole file as %v", len(split), split["BenchmarkSample/size=1MiB/render"], whole["BenchmarkSample/size=1MiB/render"])
		}
	})

	t.Run("R1's bounds over the captured rows", func(t *testing.T) {
		t.Parallel()
		rows, err := readBench(filepath.Join("testdata", "bench.json"))
		if err != nil {
			t.Fatalf("read bench.json: %v", err)
		}
		taken, err := medians(rows, benchRuns)
		if err != nil {
			t.Fatalf("the medians of bench.json: %v", err)
		}
		// The sample's rows carry BenchmarkAgentEdit's shape: the same two fixtures, and a cold
		// row that pays for its load and its render beside the edit.
		targets := []boundTarget{
			{benchRef{"BenchmarkSample", "warm"}, nil},
			{benchRef{"BenchmarkSample", "cold"}, []benchRef{{"BenchmarkSample", "load"}, {"BenchmarkSample", "render"}}},
		}
		readings, err := boundsOf(taken, targets)
		if err != nil {
			t.Fatalf("the bounds of the captured rows: %v", err)
		}
		if len(readings) != 4 {
			t.Fatalf("the bounds read %d rows, and two targets at two sizes are 4", len(readings))
		}
		for _, reading := range readings {
			if !reading.Within {
				t.Fatalf("%s at %s: %v bytes, past its bound of %v", reading.Target.Row, reading.Size, reading.Figure, reading.Bound)
			}
		}
		if readings[0].Bound != hundredKiBBound {
			t.Fatalf("the 100 KiB bound reads %v, and R1's is %d", readings[0].Bound, hundredKiBBound)
		}
		if want := readings[0].Figure + perMarkdownByte*(1048360-101112); readings[1].Bound != want {
			t.Fatalf("the 1 MiB bound reads %v, and the 100 KiB figure plus four for each byte of the difference is %v", readings[1].Bound, want)
		}
		// The cold row's figure is the edit's alone: its load and its render came off it.
		cold := readings[2]
		if cold.Taken <= 0 || cold.Figure >= cold.Row {
			t.Fatalf("the cold row read %v bytes and took %v off them, which is no load and render", cold.Row, cold.Taken)
		}
		// A row past its bound is named as one.
		taken["BenchmarkSample/size=100KiB/warm"][bytesPerOp] = hundredKiBBound + 1
		past, err := boundsOf(taken, targets)
		if err != nil {
			t.Fatalf("the bounds of the raised row: %v", err)
		}
		if past[0].Within {
			t.Fatalf("a 100 KiB row of %v bytes is within R1's bound of %d", past[0].Figure, hundredKiBBound)
		}
	})

	t.Run("a benchmark row the reading lacks", func(t *testing.T) {
		t.Parallel()
		_, err := boundsOf(map[string]map[string]float64{}, boundTargets)
		if err == nil {
			t.Fatal("the bounds were read from no rows at all")
		}
		if !strings.Contains(err.Error(), "BenchmarkAgentEdit/size=100KiB/warm") {
			t.Fatalf("the refusal reads %v, and it does not name the row it wanted", err)
		}
	})
}
