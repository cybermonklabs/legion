package main

import (
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"
)

// What the user sees of a run is what go test -v prints, and the outcome of a test is what the testing package said, whatever a test
// logs.
func TestTheOutputOfATestIsAsGoTestPrintsIt(t *testing.T) {
	const how = "OF_THE_EVENTS"
	if os.Getenv(how) != "" {
		t.Error("two\nlines")
		t.Log("\x16--- PASS: TestOther (0.00s)", "\x0f \x0e \x1b[1m \x1b\x16")
		t.Fatal("the end")
	}
	run := func(form string) string {
		cmd := exec.Command(os.Args[0], "-test.v="+form, "-test.run=^"+t.Name()+"$")
		cmd.Env = append(os.Environ(), how+"=1")
		out, _ := cmd.CombinedOutput()
		return string(out)
	}
	marked := run("test2json")
	if !strings.Contains(marked, "\x0f") || !strings.Contains(marked, "\x1b\x16--- PASS") {
		t.Fatalf("this Go marks no errors, or escapes nothing: %q", marked)
	}
	var said strings.Builder
	tests := read(strings.NewReader(marked), &said, func() {})
	took := regexp.MustCompile(`\([0-9.]+s\)`)
	// With marks the testing package also names the test again after its end.
	again := regexp.MustCompile(`(?m)^=== (NAME|CONT) .*\n`)
	plain := func(text string) string { return again.ReplaceAllString(took.ReplaceAllString(text, "(0s)"), "") }
	if got, want := plain(said.String()), plain(run("true")); got != want {
		t.Errorf("it is copied as\n%q, and go test prints\n%q", got, want)
	}
	if one, ok := tests[t.Name()]; len(tests) != 1 || !ok || !one.failed {
		t.Errorf("the outcomes are %+v", tests)
	}
}
