package specgraph

import (
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"
)

const acme = "example.com/acme/gotest/"

func TestReadGoTestJSONReadsEachOutcome(t *testing.T) {
	t.Parallel()
	readReports(t, []reportRow{
		{"pass.jsonl", []string{"example.com/acme/gotest/pass TestA pass", "example.com/acme/gotest/pass TestAB pass"}},
		{"fail.jsonl", []string{"example.com/acme/gotest/fail TestA fail", "example.com/acme/gotest/fail TestSkipped skip"}},
		{"count2.jsonl", []string{
			acme + "count2 TestSequentialPasses pass", acme + "count2 TestParallelPasses pass", acme + "count2 TestParallelFails fail",
			acme + "count2 TestSequentialPasses pass", acme + "count2 TestParallelPasses pass", acme + "count2 TestParallelFails fail"}},
	})
}

func TestReadGoTestJSONGivesTopLevelTests(t *testing.T) {
	t.Parallel()
	parent := readReport(t, "subtest.jsonl")
	if got, want := outcomes(parent), []string{"example.com/acme/gotest/sub TestParent fail"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("ReadGoTestJSON(subtest.jsonl) = %q, want %q", got, want)
	}
	if !strings.Contains(parent[0].Output, "sub_test.go:11: the third case fails") {
		t.Errorf("TestParent's output holds no line of its subtest three: %q", parent[0].Output)
	}
	twice := readReport(t, "p-and-p-test.jsonl")
	if got, want := outcomes(twice), []string{"example.com/acme/gotest/b TestB pass", "example.com/acme/gotest/b TestB fail"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("ReadGoTestJSON(p-and-p-test.jsonl) = %q, want %q", got, want)
	}
	if !strings.Contains(twice[0].Output, "b_test.go:6: the test of package b\n") || strings.Contains(twice[0].Output, "bx_test.go") {
		t.Errorf("the first TestB's output is not its own: %q", twice[0].Output)
	}
	if !strings.Contains(twice[1].Output, "bx_test.go:6: the test of package b_test fails\n") || strings.Contains(twice[1].Output, "b_test.go:6: the test of package b\n") {
		t.Errorf("the second TestB's output is not its own: %q", twice[1].Output)
	}
}

func TestAKilledTestCouldNotRun(t *testing.T) {
	t.Parallel()
	readReports(t, []reportRow{
		{"timeout.jsonl", []string{"example.com/acme/gotest/timeout TestFast pass", "example.com/acme/gotest/timeout TestSlow could_not_run"}},
		{"killalone.jsonl", []string{acme + "killalone TestSleepsPastTheTimeout could_not_run"}},
		{"killfirst.jsonl", []string{acme + "killfirst TestSleepsPastTheTimeout could_not_run"}},
		{"killparallel.jsonl", []string{acme + "killparallel TestSleeps could_not_run", acme + "killparallel TestPasses pass", acme + "killparallel TestFails fail"}},
	})
}

func TestWhatATestPrintsDecidesNoOutcome(t *testing.T) {
	t.Parallel()
	readReports(t, []reportRow{
		{"printfails.jsonl", []string{acme + "printfails TestPrintsTheKillLineThenFails fail"}},
		{"printpasses.jsonl", []string{acme + "printpasses TestPrintsTheKillLineThenPasses pass"}},
		{"stderr.jsonl", []string{acme + "stderr TestPrintsTheKillLineOnStandardErrorThenFails fail", acme + "stderr TestPrintsTheKillLineOnStandardErrorThenPasses pass"}},
		{"child.jsonl", []string{acme + "child TestChildTimesOut fail", acme + "child TestChildSleeps skip"}},
		{"longline.jsonl", []string{acme + "longline TestPrintsALongLineThatHoldsTheKillLineThenFails fail"}},
		{"silent.jsonl", []string{acme + "silent TestSilent pass", acme + "silent TestLoud pass"}},
		{"silentlog.jsonl", []string{acme + "silentlog TestP1 pass", acme + "silentlog TestP2 pass"}},
		{"subprint.jsonl", []string{acme + "subprint TestParentFails fail", acme + "subprint TestParentPasses pass"}},
		{"logquote.jsonl", []string{acme + "logquote TestLogQuotesTheKillLineThenFails fail", acme + "logquote TestLogQuotesTheKillLineThenPasses pass",
			acme + "logquote TestSubtestLogQuotesTheKillLineThenFails fail"}},
		{"plainlines.jsonl", []string{acme + "plainlines TestPasses pass", acme + "plainlines TestFails fail", acme + "plainlines TestPrinter pass"}},
		{"ownlines.jsonl", []string{acme + "ownlines TestPrintsAFailLineOfItselfThenPasses pass", acme + "ownlines TestPrintsAPassLineOfItselfThenFails fail"}},
		{"t2j-ownlines.jsonl", []string{acme + "ownlines TestPrintsAFailLineOfItselfThenPasses pass", acme + "ownlines TestPrintsAPassLineOfItselfThenFails fail"}},
		{"killprinted.jsonl", []string{acme + "killprinted TestPrintsAPassLineOfItselfThenSleeps could_not_run"}},
		{"t2j-killprinted.jsonl", []string{acme + "killprinted TestPrintsAPassLineOfItselfThenSleeps could_not_run"}},
		{"killprintedfail.jsonl", []string{acme + "killprintedfail TestPrintsAFailLineOfItselfThenSleeps could_not_run"}},
		{"t2j-killprintedfail.jsonl", []string{acme + "killprintedfail TestPrintsAFailLineOfItselfThenSleeps could_not_run"}},
		{"killsibling.jsonl", []string{acme + "killsibling TestSleeps could_not_run", acme + "killsibling TestPrinter pass"}},
		{"t2j-killsibling.jsonl", []string{acme + "killsibling TestSleeps could_not_run", acme + "killsibling TestPrinter could_not_run"}},
	})
}

func TestAStartedTestWithNoEndCouldNotRun(t *testing.T) {
	t.Parallel()
	readReports(t, []reportRow{
		{"exit.jsonl", []string{"example.com/acme/gotest/exit TestFirst pass", "example.com/acme/gotest/exit TestExits could_not_run"}},
		{"exitkill.jsonl", []string{acme + "exitkill TestPrintsTheKillLineThenExits could_not_run"}},
	})
}

func TestAnEndCountsOnlyAfterTheTestsOwnEndLine(t *testing.T) {
	t.Parallel()
	readReports(t, []reportRow{
		{"t2j-killfirst.jsonl", []string{acme + "killfirst TestSleepsPastTheTimeout could_not_run"}},
		{"t2j-exitkill.jsonl", []string{acme + "exitkill TestPrintsTheKillLineThenExits could_not_run"}},
		{"t2j-killstack.jsonl", []string{acme + "killstack TestSleeps could_not_run", acme + "killstack TestPasses could_not_run"}},
		{"t2j-subprint.jsonl", []string{acme + "subprint TestParentFails fail", acme + "subprint TestParentPasses pass"}},
		{"t2j-ownlines.jsonl", []string{acme + "ownlines TestPrintsAFailLineOfItselfThenPasses pass", acme + "ownlines TestPrintsAPassLineOfItselfThenFails fail"}},
	})
}

func TestOverlappingRunsOfOneNameCouldNotRun(t *testing.T) {
	t.Parallel()
	readReports(t, []reportRow{
		{"samename.jsonl", []string{acme + "samename TestSame could_not_run", acme + "samename TestSame could_not_run"}},
		{"killsame.jsonl", []string{acme + "killsame TestSame could_not_run", acme + "killsame TestSame could_not_run"}},
		{"killsamefail.jsonl", []string{acme + "killsamefail TestSame could_not_run", acme + "killsamefail TestSame could_not_run"}},
		{"t2j-killsame.jsonl", []string{acme + "killsame TestSame could_not_run", acme + "killsame TestSame could_not_run"}},
		{"sametime.jsonl", []string{"example.com/finalaudit/sametime TestSame could_not_run", "example.com/finalaudit/sametime TestSame could_not_run"}},
		{"markedrun.jsonl", []string{acme + "markedrun TestPrintsAMarkedRunOfItself could_not_run", acme + "markedrun TestPrintsAMarkedRunOfItself could_not_run"}},
		{"samethree.jsonl", []string{acme + "samethree TestSame could_not_run", acme + "samethree TestSame could_not_run", acme + "samethree TestSame could_not_run"}},
		{"p-and-p-test.jsonl", []string{"example.com/acme/gotest/b TestB pass", "example.com/acme/gotest/b TestB fail"}},
	})
}

func TestAPassStaysWhenThePackageFailsAfterIt(t *testing.T) {
	t.Parallel()
	readReports(t, []reportRow{{"latepanic.jsonl", []string{acme + "latepanic TestCompleted pass"}}})
}

func TestStatedLimitsOfTheReader(t *testing.T) {
	t.Parallel()
	readReports(t, []reportRow{
		{"killsiblingpass.jsonl", []string{acme + "killsiblingpass TestSleeps pass", acme + "killsiblingpass TestPrinter pass"}},
		{"t2j-killsiblingpass.jsonl", []string{acme + "killsiblingpass TestSleeps could_not_run", acme + "killsiblingpass TestPrinter could_not_run"}},
		{"piped-killprinted.jsonl", []string{acme + "killprinted TestPrintsAPassLineOfItselfThenSleeps pass"}},
	})
}

func TestMarkedOutputCanReportAWholeRunOfAnAbsentTest(t *testing.T) {
	t.Parallel()
	const start = `{"Action":"start","Package":"example.com/fixture"}
{"Action":"run","Package":"example.com/fixture","Test":"TestPrinter"}
{"Action":"output","Package":"example.com/fixture","Test":"TestPrinter","Output":"=== RUN   TestPrinter\n","OutputType":"frame"}
`
	const finish = `{"Action":"output","Package":"example.com/fixture","Test":"TestPrinter","Output":"--- PASS: TestPrinter (0.00s)\n","OutputType":"frame"}
{"Action":"pass","Package":"example.com/fixture","Test":"TestPrinter"}
{"Action":"pass","Package":"example.com/fixture"}
`
	const plain = `{"Action":"output","Package":"example.com/fixture","Test":"TestPrinter","Output":"=== RUN   TestAbsent\n"}
{"Action":"output","Package":"example.com/fixture","Test":"TestPrinter","Output":"--- PASS: TestAbsent (0.00s)\n"}
`
	const marked = `{"Action":"run","Package":"example.com/fixture","Test":"TestAbsent"}
{"Action":"output","Package":"example.com/fixture","Test":"TestAbsent","Output":"=== RUN   TestAbsent\n","OutputType":"frame"}
{"Action":"output","Package":"example.com/fixture","Test":"TestAbsent","Output":"--- PASS: TestAbsent (0.00s)\n","OutputType":"frame"}
{"Action":"pass","Package":"example.com/fixture","Test":"TestAbsent"}
`
	for _, tc := range []struct {
		name, printed string
		want          []string
	}{
		{"plain", plain, []string{"example.com/fixture TestPrinter pass"}},
		{"marked", marked, []string{"example.com/fixture TestPrinter pass", "example.com/fixture TestAbsent pass"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			report, err := ReadGoTestJSON(strings.NewReader(start + tc.printed + finish))
			if err != nil {
				t.Fatal(err)
			}
			if got := outcomes(report); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("outcomes = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestASplitEndLineIsReadWhole(t *testing.T) {
	t.Parallel()
	long := acme + "splitlines TestLong" + strings.Repeat("X", 1178) + " pass"
	readReports(t, []reportRow{{"splitlines.jsonl", []string{acme + "splitlines TestPrintsNoLineFeedThenPasses pass", long}}})
}

func TestAnEndLineThatTheCutDropsStillCounts(t *testing.T) {
	t.Parallel()
	report := readReport(t, "killstack.jsonl")
	if got, want := outcomes(report), []string{acme + "killstack TestSleeps could_not_run", acme + "killstack TestPasses pass"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("ReadGoTestJSON(killstack.jsonl) = %q, want %q", got, want)
	}
	if out := report[1].Output; !strings.Contains(out, "\n[The middle of the output is cut here: ") || strings.Contains(out, "--- PASS: TestPasses") {
		t.Errorf("TestPasses's stored output does not hold the cut note in place of its end line: %q … %q", out[:min(len(out), 120)], out[max(0, len(out)-120):])
	}
}

func TestARunWithTwoEndsCouldNotRun(t *testing.T) {
	t.Parallel()
	readReports(t, []reportRow{
		{"markedpass.jsonl", []string{acme + "markedpass TestFails could_not_run", acme + "markedpass TestPrinter pass", acme + "markedpass TestSelfFails could_not_run"}},
		{"markedfail.jsonl", []string{acme + "markedfail TestPasses could_not_run", acme + "markedfail TestPrinter pass", acme + "markedfail TestSelfPasses could_not_run"}},
		{"markedparallel.jsonl", []string{acme + "markedparallel TestRunningFails could_not_run", acme + "markedparallel TestPrinter pass"}},
	})
}

func TestOutputKeepsItsStartAndItsEnd(t *testing.T) {
	t.Parallel()
	report := readReport(t, "long-output.jsonl")
	if len(report) != 1 || report[0].Outcome != "pass" {
		t.Fatalf("ReadGoTestJSON(long-output.jsonl) = %q, want one pass", outcomes(report))
	}
	output := report[0].Output
	if len(output) >= 20*4_000 {
		t.Errorf("report kept %d bytes, want less than the fixture's 80,000 bytes of filler", len(output))
	}
	if !strings.HasPrefix(output, "=== RUN   TestLong\n") {
		t.Errorf("report lost the run header: %q", output[:min(len(output), 80)])
	}
	if !strings.Contains(output, "\nthe last line\n") {
		t.Errorf("report lost the test's final line: %q", output[max(0, len(output)-80):])
	}
}

func TestOutputIsCutAtItsBound(t *testing.T) {
	t.Parallel()
	x := strings.Repeat
	for _, row := range []struct{ name, output, want string }{
		{"64 KiB", x("a", 65536), x("a", 65536)},
		{"one byte more", x("a", 65537),
			x("a", 4096) + "\n[The middle of the output is cut here: 1 of its 65537 bytes.]\n" + x("a", 61440)},
		{"1 MiB between a first and a last line", "the first line\n" + x("x", 1<<20) + "\nthe last line\n",
			"the first line\n" + x("x", 4081) + "\n[The middle of the output is cut here: 983070 of its 1048606 bytes.]\n" + x("x", 61425) + "\nthe last line\n"},
		{"the first cut inside a character of 4 bytes", x("a", 4094) + "😀" + x("b", 70000),
			x("a", 4094) + "\n[The middle of the output is cut here: 8564 of its 74098 bytes.]\n" + x("b", 61440)},
		{"the last cut inside a character of 3 bytes", x("a", 70000) + "€" + x("b", 61438),
			x("a", 4096) + "\n[The middle of the output is cut here: 65907 of its 131441 bytes.]\n" + x("b", 61438)},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			got, err := ReadGoTestJSON(strings.NewReader(reportOf(row.output)))
			if err != nil || len(got) != 1 {
				t.Fatalf("ReadGoTestJSON = %q, %v, want one entry", outcomes(got), err)
			}
			if got[0].Output != row.want {
				g, w := got[0].Output, row.want
				t.Errorf("the output holds %d bytes, want %d: got %q … %q, want %q … %q", len(g), len(w), g[:min(len(g), 120)], g[max(0, len(g)-120):], w[:min(len(w), 120)], w[max(0, len(w)-120):])
			}
		})
	}
}

func TestARunKeepsABoundedPartOfItsOutput(t *testing.T) {
	t.Parallel()
	var r run
	chunk := strings.Repeat("x", 1024)
	for range 1024 {
		r.write(chunk)
	}
	if r.size != 1<<20 || len(r.start) != 4096 || len(r.end) > 122880 {
		t.Errorf("after 1 MiB the run holds size %d, %d bytes of its start and %d of its end, want 1048576, 4096 and at most 122880", r.size, len(r.start), len(r.end))
	}
}

func TestReadGoTestJSONRefusesALineThatIsNoEvent(t *testing.T) {
	t.Parallel()
	if _, err := ReadGoTestJSON(strings.NewReader("{\"Action\":\"run\",\"Package\":\"p\",\"Test\":\"TestA\"}\nok  \tp\t0.1s\n")); err == nil {
		t.Error("ReadGoTestJSON read a line of plain text without an error")
	}
	if got, err := ReadGoTestJSON(strings.NewReader("")); err != nil || len(got) != 0 {
		t.Errorf("ReadGoTestJSON(\"\") = %+v, %v, want no entry and no error", got, err)
	}
}

func TestAReportOfAGoBefore127IsRefused(t *testing.T) {
	t.Parallel()
	f, err := os.Open("testdata/gotest/go1.26-subprint.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if got, err := ReadGoTestJSON(f); err == nil || !strings.Contains(err.Error(), "needs Go 1.27 or later") {
		t.Errorf("ReadGoTestJSON(go1.26-subprint.jsonl) = %q, %v, want the error that the report needs Go 1.27 or later", outcomes(got), err)
	}
}

func TestReadGoTestJSONRefusesAValueWithNoAction(t *testing.T) {
	t.Parallel()
	const event = `{"Action":"run","Package":"p","Test":"TestA"}` + "\n" +
		`{"Action":"output","Package":"p","Test":"TestA","Output":"=== RUN   TestA\n","OutputType":"frame"}`
	for _, row := range []struct{ name, value string }{
		{"a null", "null"},
		{"an empty object", "{}"},
		{"an object of a test with no Action", `{"Package":"p","Test":"TestA","Output":"ok\n"}`},
		{"an object of another tool", `{"name":"TestA","status":"passed"}`},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			for _, report := range []string{row.value + "\n", row.value + "\n" + event + "\n", event + "\n" + row.value + "\n"} {
				if got, err := ReadGoTestJSON(strings.NewReader(report)); err == nil {
					t.Errorf("ReadGoTestJSON(%q) = %q with no error, want an error", report, outcomes(got))
				}
			}
		})
	}
	if got, err := ReadGoTestJSON(strings.NewReader(event + "\n")); err != nil || !reflect.DeepEqual(outcomes(got), []string{"p TestA could_not_run"}) {
		t.Errorf("ReadGoTestJSON(the events alone) = %q, %v, want one entry and no error", outcomes(got), err)
	}
}

type reportRow struct {
	file string
	want []string
}

func readReports(t *testing.T, rows []reportRow) {
	t.Helper()
	for _, row := range rows {
		t.Run(row.file, func(t *testing.T) {
			t.Parallel()
			if got := outcomes(readReport(t, row.file)); !reflect.DeepEqual(got, row.want) {
				t.Errorf("ReadGoTestJSON(%s) = %q, want %q", row.file, got, row.want)
			}
		})
	}
}

func readReport(t *testing.T, file string) []TestOutcome {
	t.Helper()
	f, err := os.Open("testdata/gotest/" + file)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	report, err := ReadGoTestJSON(f)
	if err != nil {
		t.Fatalf("ReadGoTestJSON(%s): %v", file, err)
	}
	return report
}

func reportOf(output string) string {
	var b strings.Builder
	b.WriteString(`{"Action":"run","Package":"p","Test":"TestA"}` + "\n")
	for output != "" {
		n := min(len(output), 1024)
		for n < len(output) && !utf8.RuneStart(output[n]) {
			n--
		}
		event, err := json.Marshal(map[string]string{"Action": "output", "Package": "p", "Test": "TestA", "Output": output[:n]})
		if err != nil {
			panic(err)
		}
		b.Write(append(event, '\n'))
		output = output[n:]
	}
	b.WriteString(`{"Action":"pass","Package":"p","Test":"TestA","Elapsed":0}` + "\n")
	b.WriteString(`{"Action":"output","Package":"p","Output":"PASS\n","OutputType":"frame"}` + "\n")
	return b.String()
}

func outcomes(report []TestOutcome) []string {
	var all []string
	for _, o := range report {
		all = append(all, o.Package+" "+o.Test+" "+o.Outcome)
	}
	return all
}
