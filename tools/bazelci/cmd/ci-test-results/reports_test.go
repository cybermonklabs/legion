package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const docsPackage = "github.com/sjawhar/envoy/internal/dispatch/docs"

func writeEvents(t *testing.T, lines ...string) string {
	t.Helper()
	name := filepath.Join(t.TempDir(), "events.jsonl")
	if err := os.WriteFile(name, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return name
}

// passingDocs are the events of one passing test of docsPackage and the package's result.
var passingDocs = []string{
	`{"Action":"start","Package":"` + docsPackage + `"}`,
	`{"Action":"run","Package":"` + docsPackage + `","Test":"TestA"}`,
	`{"Action":"pass","Package":"` + docsPackage + `","Test":"TestA","Elapsed":0.1}`,
	`{"Action":"pass","Package":"` + docsPackage + `","Elapsed":0.2}`,
}

// go test -json reports the build of a package's test binary under its ImportPath, with no
// Package, as each envoy-go-race-docs leg's go-test-events file holds it.
func TestInspectEventsReadsATestBinarysBuildEventsAsNoTestEvent(t *testing.T) {
	t.Parallel()
	for _, importPath := range []string{docsPackage, docsPackage + ".test", docsPackage + " [" + docsPackage + ".test]"} {
		build := `{"ImportPath":"` + importPath + `","Action":"build-output","Output":"# ` + importPath + `\ncheckfinalizers: queue: 0 finalizers + 0 cleanups\n"}`
		events, terminal, failed, err := inspectEvents(writeEvents(t, append([]string{build}, passingDocs...)...), docsPackage, false)
		if err != nil || events != len(passingDocs) || terminal != "pass" || failed != 0 {
			t.Errorf("%s: events=%d terminal=%q failed=%d err=%v, want %d events, pass, 0 failed", importPath, events, terminal, failed, err, len(passingDocs))
		}
	}
}

// A test binary that does not build fails its package with no test-level fail event, and its
// report is refused as before.
func TestInspectEventsRefusesAFailedBuild(t *testing.T) {
	t.Parallel()
	variant := docsPackage + " [" + docsPackage + ".test]"
	name := writeEvents(t,
		`{"ImportPath":"`+variant+`","Action":"build-output","Output":"# `+variant+`\ndocs_test.go:1:1: undefined: x\n"}`,
		`{"ImportPath":"`+variant+`","Action":"build-fail"}`,
		`{"Action":"start","Package":"`+docsPackage+`"}`,
		`{"Action":"output","Package":"`+docsPackage+`","Output":"FAIL\t`+docsPackage+` [build failed]\n"}`,
		`{"Action":"fail","Package":"`+docsPackage+`","Elapsed":0,"FailedBuild":"`+variant+`"}`,
	)
	if _, _, _, err := inspectEvents(name, docsPackage, false); err == nil || !strings.Contains(err.Error(), "package failed without test-level fail events") {
		t.Errorf("err = %v, want the refusal of a package failure with no test-level fail event", err)
	}
}

func TestInspectEventsRefusesAnotherPackagesBuildEvent(t *testing.T) {
	t.Parallel()
	other := "github.com/sjawhar/envoy/internal/dispatch/api"
	build := `{"ImportPath":"` + other + `.test","Action":"build-output","Output":"# ` + other + `.test\n"}`
	if _, _, _, err := inspectEvents(writeEvents(t, append([]string{build}, passingDocs...)...), docsPackage, false); err == nil || !strings.Contains(err.Error(), "build of another package") {
		t.Errorf("err = %v, want the refusal of another package's build event", err)
	}
}
