package main

import (
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"os"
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
//	EDITCOST_SAMPLE_FAIL_AFTER=1 go test -count=1 -json -run '^TestSamplePasses$' ./scripts/edit-cost-job/verdict/testdata/sample/ > scripts/edit-cost-job/verdict/testdata/pass-package-fails.json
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
//
// bench-no-benchmem.json is bench.json with the B/op and allocs/op columns cut from every
// benchmark line, as a run that reports no allocation writes them:
//
//	python3 -c 'import json
//	out = []
//	for line in open("bench.json"):
//	    e = json.loads(line)
//	    text = e.get("Output", "")
//	    if "ns/op" in text:
//	        fields = [f for f in text.rstrip("\n").split("\t") if not f.endswith(" B/op") and not f.endswith(" allocs/op")]
//	        e = dict(e, Output="\t".join(fields) + "\n")
//	    out.append(json.dumps(e, separators=(",", ":")) + "\n")
//	open("bench-no-benchmem.json", "w").writelines(out)'   # run in scripts/edit-cost-job/verdict/testdata

// fixture reads one captured file of testdata/.
func fixture(t *testing.T, name string) *reading {
	t.Helper()
	read, err := readReading(filepath.Join("testdata", name))
	if err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	return read
}

// withoutRun is ran less one run of it, the Job having run everything else it holds.
func withoutRun(ran map[ranIn]bool, less ranIn) map[ranIn]bool {
	left := maps.Clone(ran)
	delete(left, less)
	return left
}

func withRun(ran map[ranIn]bool, more ranIn) map[ranIn]bool {
	ran[more] = true
	return ran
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
		taken, err := medians(rows, benchRuns("head"))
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

	t.Run("a base tree that ran each row once beside a head that ran each six times", func(t *testing.T) {
		t.Parallel()
		captured, err := os.ReadFile(filepath.Join("testdata", "bench.json"))
		if err != nil {
			t.Fatalf("read bench.json: %v", err)
		}
		once := firstRunOfEachRow(t, string(captured))
		run := func(base string) error {
			out := t.TempDir()
			files := map[string]string{"base-bench-docs.json": base, "head-bench-docs.json": string(captured)}
			var records strings.Builder
			for _, tree := range []string{"base", "head"} {
				if err := os.WriteFile(filepath.Join(out, tree+"-bench-docs.json"), []byte(files[tree+"-bench-docs.json"]), 0o600); err != nil {
					t.Fatalf("write the %s tree's capture: %v", tree, err)
				}
				records.WriteString(`{"mode":"baseline","tree":"` + tree + `","name":"bench-docs","pkg":"./internal/dispatch/docs/",` +
					`"run":"^$","bench":"^BenchmarkSample$","trees":"base,head","json":"` + tree + `-bench-docs.json","exit":0}` + "\n")
			}
			if err := os.WriteFile(filepath.Join(out, "runs.jsonl"), []byte(records.String()), 0o600); err != nil {
				t.Fatalf("write runs.jsonl: %v", err)
			}
			return bench(io.Discard, "baseline", out)
		}
		if err := run(once); err != nil {
			t.Fatalf("a base tree's one run of each row beside the head's six runs was refused: %v", err)
		}
		err = run(string(captured))
		if err == nil {
			t.Fatal("a base tree that ran each row six times was read as one run of each")
		}
		if !strings.Contains(err.Error(), "the base tree") || !strings.Contains(err.Error(), "ran 6 times, not 1") {
			t.Fatalf("the refusal reads %v, and it does not name the base tree's six runs", err)
		}
	})

	t.Run("an in-order run beside the rows measured each in a process of its own", func(t *testing.T) {
		t.Parallel()
		captured, err := os.ReadFile(filepath.Join("testdata", "bench.json"))
		if err != nil {
			t.Fatalf("read bench.json: %v", err)
		}
		run := func(diagnostic string) (string, error) {
			out := t.TempDir()
			files := map[string]string{"head-bench-rows.json": string(captured), "head-bench-in-order.json": firstRunOfEachRow(t, string(captured))}
			var records strings.Builder
			for _, name := range []string{"bench-rows", "bench-in-order"} {
				if err := os.WriteFile(filepath.Join(out, "head-"+name+".json"), []byte(files["head-"+name+".json"]), 0o600); err != nil {
					t.Fatalf("write the head's %s capture: %v", name, err)
				}
				marked := "false"
				if name == "bench-in-order" {
					marked = diagnostic
				}
				records.WriteString(`{"mode":"baseline","tree":"head","name":"` + name + `","pkg":"./internal/dispatch/docs/",` +
					`"run":"^$","bench":"^BenchmarkSample$","trees":"base,head","json":"head-` + name + `.json","exit":0,"diagnostic":` + marked + `}` + "\n")
			}
			if err := os.WriteFile(filepath.Join(out, "runs.jsonl"), []byte(records.String()), 0o600); err != nil {
				t.Fatalf("write runs.jsonl: %v", err)
			}
			var printed strings.Builder
			err := bench(&printed, "baseline", out)
			return printed.String(), err
		}
		printed, err := run("true")
		if err != nil {
			t.Fatalf("the head's six runs of each row beside its in-order diagnostic were refused: %v", err)
		}
		if !strings.Contains(printed, "the head tree's in-order run, a diagnostic held to no bound") {
			t.Fatalf("the reading printed no in-order table:\n%s", printed)
		}
		_, err = run("false")
		if err == nil || !strings.Contains(err.Error(), "ran 7 times, not 6") {
			t.Fatalf("an in-order run not marked as a diagnostic was read as the measured rows' own: %v", err)
		}
	})

	t.Run("a benchmark command that selects one row of a benchmark", func(t *testing.T) {
		t.Parallel()
		names, err := patternNames("^BenchmarkAgentEdit$/^size=1MiB$/^cold-anchored-load$")
		if err != nil || len(names) != 1 || names[0] != "BenchmarkAgentEdit" {
			t.Fatalf("the row's pattern names %v (%v), want the benchmark it selects a row of", names, err)
		}
		if names, err := patternNames("^size=1MiB$/^BenchmarkAgentEdit$"); err == nil {
			t.Fatalf("a pattern whose first level names no benchmark was read as naming %v", names)
		}
	})

	t.Run("every row the bounds read is a row job.sh measures", func(t *testing.T) {
		t.Parallel()
		taken := map[string]map[string]float64{}
		for at, size := range benchSizes {
			for _, row := range measuredRows(boundTargets) {
				taken[row.key(size)] = map[string]float64{bytesPerOp: float64(1000 * (at + 1)), markdownBytes: float64(101112 + at*947248)}
			}
		}
		if _, err := boundsOf(taken, boundTargets); err != nil {
			t.Fatalf("the measured rows leave the bounds short of a row: %v", err)
		}
	})

	t.Run("the bounds read each row from its own process alone", func(t *testing.T) {
		t.Parallel()
		named := benchRef{routeBench, "warm-named"}
		// Every measured row allocates 1,000 bytes on the 100 KiB fixture and 2,000 on the 1 MiB one,
		// within both bounds, each row a bound subtracts a quarter of that, so no difference falls
		// below zero, and each later pass 3,000; past names one row's 1 MiB figure instead, and a
		// zero leaves it out.
		arms := map[benchRef]bool{}
		for _, target := range boundTargets {
			for _, ref := range target.Subtract {
				arms[ref] = true
			}
		}
		reading := func(runs int, past map[benchRef]float64) string {
			var lines strings.Builder
			write := func(line string) {
				encoded, err := json.Marshal(map[string]string{"Action": "output", "Output": line})
				if err != nil {
					t.Fatal(err)
				}
				for range runs {
					lines.Write(encoded)
					lines.WriteByte('\n')
				}
			}
			for at, size := range benchSizes {
				for _, row := range measuredRows(boundTargets) {
					allocated, raised := past[row]
					if !raised || at == 0 {
						allocated = float64(1000 * (at + 1))
						if arms[row] {
							allocated /= 4
						}
					}
					if raised && allocated == 0 {
						continue
					}
					write(fmt.Sprintf("%s\t%d\t100 ns/op\t%.0f B/op\t10 allocs/op\t%d markdown-bytes\n", row.key(size), 6, allocated, 101112+at*947248))
				}
				for _, pass := range laterPasses {
					metrics := "3000 B/op"
					if pass.Metric != bytesPerOp {
						metrics += "\t3000 " + pass.Metric
					}
					write(fmt.Sprintf("%s\t%d\t100 ns/op\t%s\t10 allocs/op\t%d markdown-bytes\n", pass.key(size), 6, metrics, 101112+at*947248))
				}
			}
			return lines.String()
		}
		run := func(measured, inOrder string) error {
			out := t.TempDir()
			var records strings.Builder
			for _, run := range []struct {
				name, body string
				diagnostic bool
			}{{"bench-rows", measured, false}, {"bench-in-order", inOrder, true}} {
				if err := os.WriteFile(filepath.Join(out, "head-"+run.name+".json"), []byte(run.body), 0o600); err != nil {
					t.Fatalf("write the head's %s reading: %v", run.name, err)
				}
				fmt.Fprintf(&records, `{"mode":"acceptance","tree":"head","name":%q,"pkg":"./internal/dispatch/docs/","run":"^$","bench":"^BenchmarkAgentEdit$","trees":"base,head","json":"head-%s.json","exit":0,"diagnostic":%t}`+"\n",
					run.name, run.name, run.diagnostic)
			}
			if err := os.WriteFile(filepath.Join(out, "runs.jsonl"), []byte(records.String()), 0o600); err != nil {
				t.Fatalf("write runs.jsonl: %v", err)
			}
			return bench(io.Discard, "acceptance", out)
		}
		bound := 1000 + perMarkdownByte*947248.0
		everyRowPast := map[benchRef]float64{}
		for _, row := range measuredRows(boundTargets) {
			everyRowPast[row] = bound + 1
		}
		if err := run(reading(6, nil), reading(1, everyRowPast)); err != nil {
			t.Fatalf("rows within their bounds in their own processes failed on the in-order run's figures: %v", err)
		}
		err := run(reading(6, map[benchRef]float64{named: bound + 1}), reading(1, nil))
		if err == nil || !strings.Contains(err.Error(), named.key("1MiB")) {
			t.Fatalf("a row past its bound in its own process passed on the in-order run's figure: %v", err)
		}
		err = run(reading(6, map[benchRef]float64{named: 0}), reading(1, nil))
		if err == nil || !strings.Contains(err.Error(), "missing") || !strings.Contains(err.Error(), named.key("1MiB")) {
			t.Fatalf("a row its own process did not measure was read from the in-order run: %v", err)
		}
	})

	t.Run("a missing benchmark row", func(t *testing.T) {
		t.Parallel()
		rows, err := readBench(filepath.Join("testdata", "bench-missing.json"))
		if err != nil {
			t.Fatalf("read bench-missing.json: %v", err)
		}
		_, err = medians(rows, benchRuns("head"))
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

	t.Run("the allocation bounds over the captured rows", func(t *testing.T) {
		t.Parallel()
		rows, err := readBench(filepath.Join("testdata", "bench.json"))
		if err != nil {
			t.Fatalf("read bench.json: %v", err)
		}
		taken, err := medians(rows, benchRuns("head"))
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
			t.Fatalf("the 100 KiB bound reads %v, and the bound is %d", readings[0].Bound, hundredKiBBound)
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
			t.Fatalf("a 100 KiB row of %v bytes is within the bound of %d", past[0].Figure, hundredKiBBound)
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

	t.Run("a benchmark row that reported no allocation", func(t *testing.T) {
		t.Parallel()
		rows, err := readBench(filepath.Join("testdata", "bench-no-benchmem.json"))
		if err != nil {
			t.Fatalf("read bench-no-benchmem.json: %v", err)
		}
		taken, err := medians(rows, benchRuns("head"))
		if err != nil {
			t.Fatalf("the medians of bench-no-benchmem.json: %v", err)
		}
		readings, err := boundsOf(taken, []boundTarget{{benchRef{"BenchmarkSample", "warm"}, nil}})
		if err == nil {
			t.Fatalf("a row that reported no B/op was held to the bound all the same: %+v", readings)
		}
		if want := "BenchmarkSample/size=100KiB/warm reported no B/op"; !strings.Contains(err.Error(), want) {
			t.Fatalf("the refusal reads %v, and it does not name %q", err, want)
		}
	})

	t.Run("an acceptance run whose head made no benchmark row", func(t *testing.T) {
		t.Parallel()
		out := t.TempDir()
		captured, err := os.ReadFile(filepath.Join("testdata", "bench.json"))
		if err != nil {
			t.Fatalf("read bench.json: %v", err)
		}
		if err := os.WriteFile(filepath.Join(out, "base-bench-docs.json"), captured, 0o600); err != nil {
			t.Fatalf("write the base's capture: %v", err)
		}
		record := `{"mode":"acceptance","tree":"base","name":"bench-docs","pkg":"./internal/dispatch/docs/",` +
			`"run":"^$","bench":"^BenchmarkSample$","trees":"base,head","json":"base-bench-docs.json","exit":0}` + "\n"
		if err := os.WriteFile(filepath.Join(out, "runs.jsonl"), []byte(record), 0o600); err != nil {
			t.Fatalf("write runs.jsonl: %v", err)
		}
		err = bench(io.Discard, "acceptance", out)
		if err == nil {
			t.Fatal("an acceptance run that measured the base alone passed the allocation bounds")
		}
		if want := "no benchmark row of the head tree"; !strings.Contains(err.Error(), want) {
			t.Fatalf("the refusal reads %v, and it does not name %q", err, want)
		}
	})

	t.Run("a row of the table that a tree did not run", func(t *testing.T) {
		t.Parallel()
		trees := []string{"base", "head"}
		// Every row run where its own row holds it: a head-only row at the head, every other row
		// in both trees, each in the package its row names.
		whole := map[ranIn]bool{}
		for _, test := range plannedTests {
			whole[ranIn{Name: test.Name, Tree: "head", Pkg: test.Pkg}] = true
			if test.Kind != headOnly {
				whole[ranIn{Name: test.Name, Tree: "base", Pkg: test.Pkg}] = true
			}
		}
		if missing := missingRuns("acceptance", trees, whole); len(missing) != 0 {
			t.Fatalf("a run of every row where its row holds it is missing %v", missing)
		}
		// A baseline run holds no head-only command, and the head-only rows are not wanted there.
		baseline := map[ranIn]bool{}
		for key := range whole {
			if planned[key.Name].Kind != headOnly {
				baseline[key] = true
			}
		}
		if missing := missingRuns("baseline", trees, baseline); len(missing) != 0 {
			t.Fatalf("a baseline run of every two-tree row is missing %v", missing)
		}
		parityRow := ranIn{Name: "TestAnEditsIndexWritesWhatTheWholeIndexWrites", Tree: "base", Pkg: docsPkg}
		for _, row := range []struct {
			name string
			ran  map[ranIn]bool
			want string
		}{
			{"a parity row the base did not run", withoutRun(whole, parityRow), "is in no command the Job ran in the base tree"},
			{"the same row run in another package", withRun(withoutRun(whole, parityRow), ranIn{Name: parityRow.Name, Tree: "base", Pkg: pmdocPkg}), "is in no command the Job ran in the base tree"},
			{"a head-only row the head did not run", withoutRun(whole, ranIn{Name: "TestAgentEditsRecordNoWholeWork", Tree: "head", Pkg: docsPkg}), "is in no command the Job ran in the head tree"},
			{"the verdict replay scope row the head did not run", withoutRun(whole, ranIn{Name: "TestTheReplayRenameScopesMintedIdsToTheirShape", Tree: "head", Pkg: verdictPkg}), "TestTheReplayRenameScopesMintedIdsToTheirShape"},
		} {
			t.Run(row.name, func(t *testing.T) {
				t.Parallel()
				missing := missingRuns("acceptance", trees, row.ran)
				if len(missing) != 1 || !strings.Contains(missing[0], row.want) {
					t.Fatalf("the verdict answered %v; one row naming %q is what this run is missing", missing, row.want)
				}
			})
		}
	})

	t.Run("a test whose file the base no longer holds", func(t *testing.T) {
		t.Parallel()
		// The head's run of one existing command names TestSamplePasses, of pkg/gone_test.go,
		// which the base tree does not hold, and the base's run of it names none of that file's
		// tests. listed is what missing-at-base.txt holds, none where it is empty.
		verdictOf := func(t *testing.T, listed string) (string, error) {
			t.Helper()
			root := t.TempDir()
			out, base, head := filepath.Join(root, "out"), filepath.Join(root, "base"), filepath.Join(root, "head")
			captured, err := os.ReadFile(filepath.Join("testdata", "pass.json"))
			if err != nil {
				t.Fatalf("read pass.json: %v", err)
			}
			files := map[string]string{
				filepath.Join(head, "pkg", "gone_test.go"): "package pkg\n\nfunc TestSamplePasses(t *testing.T) {}\nfunc TestWriteCorpusReadsOnce(t *testing.T) {}\nfunc TestAnEditsIndexWritesWhatTheWholeIndexWrites(t *testing.T) {}\n",
				filepath.Join(head, "pkg", "kept_test.go"): "package pkg\n\nfunc TestSampleKept(t *testing.T) {}\n",
				filepath.Join(base, "pkg", "kept_test.go"): "package pkg\n\nfunc TestSampleKept(t *testing.T) {}\n",
				filepath.Join(out, "base-existing.json"):   string(captured),
				filepath.Join(out, "head-existing.json"):   string(captured),
				filepath.Join(out, "runs.jsonl"): `{"mode":"acceptance","tree":"base","name":"existing","pkg":"pkg","run":"^$","bench":"","trees":"base,head","json":"base-existing.json","exit":0}` + "\n" +
					`{"mode":"acceptance","tree":"head","name":"existing","pkg":"pkg","run":"^TestSamplePasses$","bench":"","trees":"base,head","json":"head-existing.json","exit":0}` + "\n",
			}
			if listed != "" {
				files[filepath.Join(out, missingAtBase)] = listed
			}
			for path, content := range files {
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			var printed strings.Builder
			err = outcomes(&printed, "acceptance", out, map[string]string{"base": base, "head": head})
			if err == nil {
				t.Fatal("a Job that ran no row of the table passed the verdict")
			}
			return printed.String(), err
		}
		const notDeclared = "declares no TestSamplePasses in the base tree"

		printed, err := verdictOf(t, "pkg/gone_test.go:TestSamplePasses\n")
		if strings.Contains(err.Error(), notDeclared) || strings.Contains(err.Error(), "TestSamplePasses:") {
			t.Fatalf("a test absent at the base was read as a failure: %v", err)
		}
		for _, want := range []string{"TestSamplePasses (pkg/gone_test.go)", "absent: the base declares no test from pkg/gone_test.go"} {
			if !strings.Contains(printed, want) {
				t.Fatalf("the verdict printed no %q:\n%s", want, printed)
			}
		}
		for line := range strings.Lines(printed) {
			if strings.HasPrefix(line, "base ") && strings.Contains(line, "TestSamplePasses") && strings.Contains(line, "as wanted") {
				t.Fatalf("a test absent at the base was read as a pass there: %q", line)
			}
		}

		// The control: with no file listed, the same base is read as one that lacks the test.
		printed, err = verdictOf(t, "")
		if !strings.Contains(err.Error(), notDeclared) {
			t.Fatalf("a base lacking a test its head's command named, and no file listed, was not refused for it: %v", err)
		}
		if strings.Contains(printed, "absent") {
			t.Fatalf("with no file listed the verdict read a test as absent:\n%s", printed)
		}

		// A file the base does hold is the runner's error.
		if _, err := verdictOf(t, "pkg/kept_test.go\n"); !strings.Contains(err.Error(), "names pkg/kept_test.go, which the base tree holds") {
			t.Fatalf("a listed file the base holds was not refused: %v", err)
		}
		for _, test := range []string{"TestWriteCorpusReadsOnce", "TestAnEditsIndexWritesWhatTheWholeIndexWrites"} {
			if _, err := verdictOf(t, "pkg/gone_test.go:"+test+"\n"); !strings.Contains(err.Error(), "cannot waive required base-side test "+test) {
				t.Fatalf("a required base-side test was waived: %v", err)
			}
		}
	})

	t.Run("a package that fails after its named tests pass", func(t *testing.T) {
		t.Parallel()
		verdictOf := func(t *testing.T, capture string, exit int) error {
			t.Helper()
			root := t.TempDir()
			out, head := filepath.Join(root, "out"), filepath.Join(root, "head")
			captured, err := os.ReadFile(filepath.Join("testdata", capture))
			if err != nil {
				t.Fatalf("read %s: %v", capture, err)
			}
			files := map[string]string{
				filepath.Join(head, "pkg", "x_test.go"): "package pkg\n\nfunc TestSamplePasses(t *testing.T) {}\n",
				filepath.Join(out, "head-x.json"):       string(captured),
				filepath.Join(out, "runs.jsonl"):        fmt.Sprintf(`{"mode":"acceptance","tree":"head","name":"x","pkg":"pkg","run":"^TestSamplePasses$","bench":"","trees":"head","json":"head-x.json","exit":%d}`, exit) + "\n",
			}
			for path, content := range files {
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			return outcomes(io.Discard, "acceptance", out, map[string]string{"head": head})
		}
		const packageFailed = `each named test must pass here, and the package ended "fail" with exit 1`
		if err := verdictOf(t, "pass-package-fails.json", 1); err == nil || !strings.Contains(err.Error(), packageFailed) {
			t.Fatalf("a package that failed after its named test passed was judged without its own result: %v", err)
		}
		// The control: the same named pass in a package that passed raises no such problem.
		if err := verdictOf(t, "pass.json", 0); err != nil && strings.Contains(err.Error(), "the package ended") {
			t.Fatalf("a package that passed was refused for its own result: %v", err)
		}
	})
}

// firstRunOfEachRow is captured, a `go test -json` file, with each benchmark row's lines after its
// first cut: one run of each row, as a tree that measures once writes it.
func firstRunOfEachRow(t *testing.T, captured string) string {
	t.Helper()
	var once []string
	seen := map[string]bool{}
	for _, line := range strings.Split(strings.TrimSuffix(captured, "\n"), "\n") {
		var event struct{ Output string }
		if err := json.Unmarshal([]byte(line), &event); err != nil {
			t.Fatalf("read a line of the capture: %v", err)
		}
		if sample, ok := parseBenchLine(event.Output); ok {
			if seen[sample.Name] {
				continue
			}
			seen[sample.Name] = true
		}
		once = append(once, line)
	}
	return strings.Join(once, "\n") + "\n"
}
