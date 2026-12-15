package specgraph

import (
	"os"
	"reflect"
	"strings"
	"testing"
)

// R48: "A build tool's reuse of an unchanged run of the test counts as a run there." go test can
// answer a run of a package from its test cache, and it then replays the run's events as they
// were, frames and all, so each run of the package keeps the outcome of the run that filled the
// cache. Go 1.27 marks such a package in one place, its summary line
// "ok  \t<import path>\t(cached)", with what came after the elapsed time after it; the reader
// reads no such line, so a replayed report and the report it replays give the same outcomes. Each
// report is a real run of Go 1.27.3 that testdata/gotest/cached/make-reports.sh makes, and each
// replayed report sits beside the first run of the same package, its control. The package of
// cached-long.jsonl has an import path of 1,133 bytes, so go test's converter writes its summary
// line in two output events. The TestMain of the package of cached-mainline.jsonl prints a marked
// run line of TestZ after the tests, so the converter writes the package's end as an end of TestZ
// and the report holds no end of its package: each run of it reads could_not_run, replayed or not.
func TestARunThatGoTestReplaysFromItsCacheKeepsItsOutcome(t *testing.T) {
	t.Parallel()
	const cached = "example.com/acme/gotest/cached "
	const mainline = "example.com/acme/gotest/mainline "
	long := "example.com/acme/gotest/long" + strings.Repeat("/x"+strings.Repeat("y", 219), 5) + " "
	readReports(t, []reportRow{
		{"cached/first.jsonl", []string{cached + "TestA pass", cached + "TestB skip"}},
		{"cached/cached.jsonl", []string{cached + "TestA pass", cached + "TestB skip"}},
		{"cached/cached-cover.jsonl", []string{cached + "TestA pass", cached + "TestB skip"}},
		{"cached/cached-two.jsonl", []string{cached + "TestA pass", cached + "TestB skip", "example.com/acme/gotest/fresh TestFresh pass"}},
		{"cached/first-long.jsonl", []string{long + "TestA pass"}},
		{"cached/cached-long.jsonl", []string{long + "TestA pass"}},
		{"cached/first-mainline.jsonl", []string{mainline + "TestA could_not_run", mainline + "TestZ could_not_run"}},
		{"cached/cached-mainline.jsonl", []string{mainline + "TestA could_not_run", mainline + "TestZ could_not_run"}},
	})
	// The form " [no tests to run]" holds no run, so it gives no entry.
	if got := readReport(t, "cached/cached-norun.jsonl"); len(got) != 0 {
		t.Errorf("ReadGoTestJSON(cached/cached-norun.jsonl) = %q, want no entry", outcomes(got))
	}
}

// A report can end before its package's own end event, as a capture cut short does. The prefix
// cannot say that the run of the package ended, so each run of it reads could_not_run. Its
// control is the whole report, the row "cached/cached.jsonl" above, where TestA reads pass.
func TestAReportCutBeforeItsPackagesEndReadsCouldNotRun(t *testing.T) {
	t.Parallel()
	content, err := os.ReadFile("testdata/gotest/cached/cached.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	events := strings.Split(strings.TrimSuffix(string(content), "\n"), "\n")
	got, err := ReadGoTestJSON(strings.NewReader(strings.Join(events[:6], "\n") + "\n"))
	if err != nil || !reflect.DeepEqual(outcomes(got), []string{"example.com/acme/gotest/cached TestA could_not_run"}) {
		t.Errorf("ReadGoTestJSON(the cached report before its package's end) = %q, %v; want TestA could_not_run", outcomes(got), err)
	}
}

// The reader reads no summary line, so a test that prints its own package's cached summary line
// changes no outcome: the three reports below differ only in the line that TestA prints, and each
// gives the same two passes. A printed line of another package, and one of its own package that
// ran, change nothing either. Each report ends with the package's own end event, as go test writes
// it.
func TestAPrintedCachedLineChangesNoOutcome(t *testing.T) {
	t.Parallel()
	// run is a report of package pkg where TestA prints line and passes, and then TestB prints
	// nothing and passes.
	run := func(pkg, line string) string {
		test := func(name, printed string) string {
			of := `"Package":"` + pkg + `","Test":"` + name + `"`
			report := `{"Action":"run",` + of + `}` + "\n" +
				`{"Action":"output",` + of + `,"Output":"=== RUN   ` + name + `\n","OutputType":"frame"}` + "\n"
			if printed != "" {
				report += `{"Action":"output",` + of + `,"Output":"` + printed + `\n"}` + "\n"
			}
			return report + `{"Action":"output",` + of + `,"Output":"--- PASS: ` + name + ` (0.00s)\n","OutputType":"frame"}` + "\n" +
				`{"Action":"pass",` + of + `,"Elapsed":0}` + "\n"
		}
		return test("TestA", line) + test("TestB", "") + `{"Action":"pass","Package":"` + pkg + `","Elapsed":0}` + "\n"
	}
	want := []string{"p TestA pass", "p TestB pass"}
	for _, row := range []struct {
		name, report string
	}{
		{"its own package's cached summary line", run("p", `ok  \tp\t(cached)`)},
		{"another package's line", run("p", `ok  \tq\t(cached)`)},
		{"a line of its own package that ran", run("p", `ok  \tp\t0.01s`)},
	} {
		got, err := ReadGoTestJSON(strings.NewReader(row.report))
		if err != nil || !reflect.DeepEqual(outcomes(got), want) {
			t.Errorf("%s: ReadGoTestJSON = %q, %v; want %q", row.name, outcomes(got), err, want)
		}
	}
}
