package specgraph

import (
	"os"
	"reflect"
	"strings"
	"testing"
)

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
	if got := readReport(t, "cached/cached-norun.jsonl"); len(got) != 0 {
		t.Errorf("ReadGoTestJSON(cached/cached-norun.jsonl) = %q, want no entry", outcomes(got))
	}
}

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

func TestAPrintedCachedLineChangesNoOutcome(t *testing.T) {
	t.Parallel()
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
