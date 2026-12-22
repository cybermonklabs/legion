package main

import (
	"bytes"
	"os"
	"runtime/debug"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

// databaseURLEnv names the server the target's postgres service starts (bazel/go/services.bzl).
const databaseURLEnv = "DISPATCH_TEST_DATABASE_URL"

// A cold migration of Dispatch's whole set, on an empty database the command makes from
// template1, uses at most the bound of CPU time, in the server's processes and this race-built
// test binary. Its log prints the binary's build information, the count of migrations, the CPU
// time and the bound, so a reader of the log can tell whether the time counts without a second
// run. CPU time, unlike wall time, holds on a machine running other tests beside this one.
func TestAColdMigrationOfTheWholeSetStaysUnderTheBound(t *testing.T) {
	// Each module's Go tests aim at 60 s, and the store's tests build their templates from one
	// cold migration: a migration over a third of that leaves them less than 40 s.
	const bound = 20 * time.Second
	server := os.Getenv(databaseURLEnv)
	if server == "" {
		testdb.SkipOutsideCI(t, "set %s to the server to time a cold migration on, as the target's postgres service does", databaseURLEnv)
	}
	info, ok := debug.ReadBuildInfo()
	if !ok {
		t.Fatal("the test binary carries no build information, so its log cannot show whether it was built with -race")
	}
	t.Log(goVersionM(os.Args[0], info))
	if os.Getenv("GITHUB_ACTIONS") == "true" {
		if buildSetting(info, "-race") != "true" {
			t.Fatal("the test binary was built without -race, and only a time from a -race build counts: the target needs race = \"on\"")
		}
		t.Log("cold migration: GITHUB_ACTIONS is true, so a missing server or a binary built without -race fails this test")
	}
	var stdout, stderr bytes.Buffer
	code := run([]string{urlFlag, server, "--bound", bound.String()}, &stdout, &stderr)
	for _, out := range []*bytes.Buffer{&stdout, &stderr} {
		for line := range strings.Lines(out.String()) {
			t.Log(strings.TrimSuffix(line, "\n"))
		}
	}
	if code != exitWithin {
		t.Fatalf("cold migration exited %d: the lines above give the time and the bound, or why no measurement was taken", code)
	}
}

// goVersionM is the text `go version -m <path>` prints for a binary whose build information is
// info (cmd/go/internal/version): a test in the sandbox has no go command to run on its own binary.
func goVersionM(path string, info *debug.BuildInfo) string {
	modules := *info
	modules.GoVersion = ""
	text := path + ": " + info.GoVersion
	if mod := modules.String(); mod != "" {
		text += "\n\t" + strings.ReplaceAll(strings.TrimSuffix(mod, "\n"), "\n", "\n\t")
	}
	return text
}

// buildSetting is the value of the build setting key in info, or "" where info has none.
func buildSetting(info *debug.BuildInfo, key string) string {
	for _, setting := range info.Settings {
		if setting.Key == key {
			return setting.Value
		}
	}
	return ""
}
