package junit

import (
	"slices"
	"testing"
)

func TestParseMarksACaseThatPassedAfterAFailedTry(t *testing.T) {
	t.Parallel()
	const report = `<testsuite name="S">` +
		`<testcase name="plain"/>` +
		`<testcase name="failure"><flakyFailure message="first try"/></testcase>` +
		`<testcase name="error"><flakyError message="first try"/><system-out>second try</system-out></testcase>` +
		`</testsuite>`
	cases, err := Parse([]byte(report))
	if err != nil {
		t.Fatal(err)
	}
	want := []Case{
		{Name: "plain", Status: "PASSED"},
		{Name: "failure", Status: "PASSED", Retried: true},
		{Name: "error", Status: "PASSED", Retried: true},
	}
	if !slices.Equal(cases, want) {
		t.Fatalf("Parse read %+v, want %+v", cases, want)
	}
}
