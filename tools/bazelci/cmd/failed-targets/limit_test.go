package main

import (
	"bytes"
	"encoding/json"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/cievidence"
)

// The bot reads no failed-target file past its bound, which it holds as a read error it retries.
// A file past it keeps whole the failed targets whose entries are smallest that fit, in label
// order, and is not complete, since it explains fewer failures than the leg had.
func TestFailedInputsKeepsTheFileWithinTheBotsBound(t *testing.T) {
	paths := func(dir string, n int) []string {
		inputs := make([]string, n)
		for i := range inputs {
			inputs[i] = dir + "/file" + strconv.Itoa(i) + ".go"
		}
		return inputs
	}
	file := cievidence.FailedTargetsFile{Version: cievidence.FailedTargetsVersion, Complete: true, GlobalNames: []string{"MODULE.bazel"}, GlobalSuffixes: []string{}, GlobalDirs: []string{}, Packages: []string{"", "a", "b", "c"},
		Targets: []cievidence.FailedTarget{
			{Label: "//a:large_test", Status: "FAILED", Inputs: paths("a", 400)},
			{Label: "//b:small_test", Status: "FLAKY", Inputs: paths("b", 10)},
			{Label: "//c:middle_test", Status: "TIMEOUT", Inputs: paths("c", 50)},
		}}
	whole, err := json.Marshal(file)
	if err != nil {
		t.Fatal(err)
	}
	labels := func(f cievidence.FailedTargetsFile) []string {
		var out []string
		for _, target := range f.Targets {
			out = append(out, target.Label)
		}
		return out
	}
	check := func(limit int, want []string) {
		t.Helper()
		data, got, err := limited(file, limit)
		if err != nil {
			t.Fatalf("limit %d: %v", limit, err)
		}
		if encoded, _ := json.Marshal(got); !bytes.Equal(data, encoded) || len(data)+1 > limit {
			t.Fatalf("limit %d: %d bytes, not the returned file within the limit with its newline", limit, len(data))
		}
		left := len(file.Targets) - len(want)
		if !slices.Equal(labels(got), want) || got.Complete != (left == 0) {
			t.Fatalf("limit %d: %v complete=%t; want %v complete=%t", limit, labels(got), got.Complete, want, left == 0)
		}
		if (left > 0) != strings.Contains(got.Reason, strconv.Itoa(left)+" of the leg's 3 failed targets") {
			t.Fatalf("limit %d: reason %q for %d targets left out", limit, got.Reason, left)
		}
	}
	check(len(whole)+1, []string{"//a:large_test", "//b:small_test", "//c:middle_test"})
	check(len(whole), []string{"//b:small_test", "//c:middle_test"})
	// About 300 bytes of file, 180 of //b:small_test and 750 of //c:middle_test: 800 holds the first.
	check(800, []string{"//b:small_test"})
	if data, _, err := limited(file, 200); err == nil || data != nil {
		t.Fatalf("a bound no target fits within wrote %d bytes (%v); want no file", len(data), err)
	}
	// An incomplete file keeps its own reason beside the one the bound adds.
	file.Complete, file.Reason = false, "the build events do not read"
	if _, got, err := limited(file, len(whole)); err != nil || !strings.HasPrefix(got.Reason, "the build events do not read; ") {
		t.Fatalf("an incomplete file's reason: %q (%v)", got.Reason, err)
	}
}

// The command holds the file to --limit: past it, it writes no file and fails, so the leg's step
// warns and the bot reads the leg's failure as unexplained.
func TestFailedInputsCommandWritesNoFileNoTargetFitsIn(t *testing.T) {
	f := newWriterFixture(t, "failure", "//:fail_test\n")
	if status, output := f.run(t, "--limit=64"); status == 0 || !strings.Contains(output, "64 bytes") {
		t.Fatalf("exit %d: %s; want a failure that names the bound", status, output)
	}
	if _, err := os.Stat(f.out); !os.IsNotExist(err) {
		t.Fatalf("a file past the bound was written: %v", err)
	}
}
