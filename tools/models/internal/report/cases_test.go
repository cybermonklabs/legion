package report

import (
	"encoding/xml"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/tools/models/internal/verdict"
)

const (
	passedCase = "<testsuites>\n\t<testsuite errors=\"0\" failures=\"0\" tests=\"1\" name=\"example.com/checks.TestOne\">\n\t\t<testcase classname=\"checks\" name=\"TestOne\"></testcase>\n\t</testsuite>\n</testsuites>"
	failedCase = "<testsuites>\n\t<testsuite errors=\"0\" failures=\"1\" tests=\"1\" name=\"example.com/checks.TestTwo\">\n\t\t<testcase classname=\"checks\" name=\"TestTwo\"><failure>a &lt;b&gt; c</failure></testcase>\n\t</testsuite>\n</testsuites>"
	endedCase  = "<testsuites>\n\t<testsuite errors=\"1\" failures=\"0\" tests=\"1\" name=\"example.com/checks.TestTwo\">\n\t\t<testcase classname=\"checks\" name=\"TestTwo\"><error>cut</error></testcase>\n\t</testsuite>\n</testsuites>"
)

func TestTheRunsReportHoldsTheCasesOfEachGoBinary(t *testing.T) {
	for _, tc := range []struct {
		name          string
		second        string
		status        string
		search        string
		interrupted   bool
		cases, suites []string
	}{
		{name: "every binary passed", second: "<testsuites>\n\t<testsuite name=\"example.com/checks.TestTwo\">\n\t\t<testcase name=\"TestTwo\"></testcase>\n\t\t<testcase name=\"TestTwo/a\"></testcase>\n\t</testsuite>\n</testsuites>",
			status: verdict.Pass, search: verdict.Pass, cases: []string{"TestOne", "TestTwo", "TestTwo/a"}, suites: []string{"example.com/checks.TestOne", "example.com/checks.TestTwo"}},
		{name: "a Go case failed", second: failedCase, status: verdict.Fail, search: verdict.Pass, cases: []string{"TestOne", "TestTwo"}, suites: []string{"example.com/checks.TestOne", "example.com/checks.TestTwo"}},
		{name: "a Go case never ended", second: endedCase, status: verdict.NoResult, search: verdict.Pass, cases: []string{"TestOne", "TestTwo"}, suites: []string{"example.com/checks.TestOne", "example.com/checks.TestTwo"}},
		{name: "a check that is no Go case failed", second: passedCase, status: verdict.Pass, search: verdict.Fail},
		{name: "the run was interrupted", second: passedCase, status: verdict.Pass, search: verdict.Pass, interrupted: true},
		{name: "a binary left no report", status: verdict.Pass, search: verdict.Pass},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			first, second := filepath.Join(dir, "first.xml"), filepath.Join(dir, "second.xml")
			write(t, first, passedCase)
			if tc.second != "" {
				write(t, second, tc.second)
			}
			r := fixture()
			r.Interrupted = tc.interrupted
			good, again, bad, fault := result("good", "go-tests", verdict.Pass, nil), result("unknown", "go-tests", verdict.Pass, nil), result("bad", "go-tests", tc.status, nil), result("good", "go-tests", verdict.Pass, nil)
			good.Cases, again.Cases, bad.Cases, fault.Fault = first, first, second, "broken"
			r.Rows = []Row{result("mutex", "simulate", tc.search, nil), good, again, bad, fault}
			names, suites := written(t, r)
			if !slices.Equal(names, tc.cases) || !slices.Equal(suites, tc.suites) {
				t.Fatalf("cases %q in suites %q, want %q in %q", names, suites, tc.cases, tc.suites)
			}
		})
	}
}

func TestARunWithAGoTestThatReportsNoCaseLeavesTheReportToBazel(t *testing.T) {
	path := filepath.Join(t.TempDir(), "first.xml")
	write(t, path, passedCase)
	reported := result("good", "go-tests", verdict.Pass, nil)
	reported.Cases = path
	for name, rows := range map[string][]Row{
		"no Go stage":              {result("mutex", "simulate", verdict.Pass, nil)},
		"a Go test in its sources": {reported, result("bad", "go-tests", verdict.Pass, nil)},
	} {
		t.Run(name, func(t *testing.T) {
			r := fixture()
			r.Rows = rows
			output := filepath.Join(t.TempDir(), "test.xml")
			if err := r.WriteCases(output); err != nil {
				t.Fatal(err)
			}
			if data, err := os.ReadFile(output); !errors.Is(err, fs.ErrNotExist) {
				t.Fatalf("wrote a report, %v:\n%s", err, data)
			}
		})
	}
}

func TestAnUnreadableGoReportIsAnError(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cut.xml")
	write(t, path, passedCase[:len(passedCase)/2])
	row := result("good", "go-tests", verdict.Pass, nil)
	row.Cases = path
	r := fixture()
	r.Rows = []Row{row}
	if err := r.WriteCases(filepath.Join(t.TempDir(), "test.xml")); err == nil {
		t.Fatal("a cut report was read as a whole one")
	}
}

func write(t *testing.T, path, text string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

func written(t *testing.T, r Run) (cases, suites []string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "test.xml")
	if err := r.WriteCases(path); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		XMLName xml.Name `xml:"testsuites"`
		Suites  []struct {
			Name  string `xml:"name,attr"`
			Cases []struct {
				Name string `xml:"name,attr"`
			} `xml:"testcase"`
		} `xml:"testsuite"`
	}
	if err := xml.Unmarshal(data, &doc); err != nil {
		t.Fatalf("%v:\n%s", err, data)
	}
	for _, suite := range doc.Suites {
		suites = append(suites, suite.Name)
		for _, c := range suite.Cases {
			cases = append(cases, c.Name)
		}
	}
	return cases, suites
}
