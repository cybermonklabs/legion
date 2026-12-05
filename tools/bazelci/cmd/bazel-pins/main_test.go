package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/bazelci/pins"
)

// root is the repository's root, from this package's directory, in a go test run and in Bazel's
// runfiles tree alike.
const root = "../../../.."

// build-args prints the tree's build arguments, one --build-arg line each, as BuildArgs makes them.
func TestBuildArgsPrintsOneLineAnArgument(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := run([]string{"build-args", "-root", root}, &stdout, &stderr); code != 0 {
		t.Fatalf("run = %d, stderr %q", code, stderr.String())
	}
	in, err := pins.ReadInputs(root)
	if err != nil {
		t.Fatal(err)
	}
	args, err := pins.BuildArgs(in)
	if err != nil {
		t.Fatal(err)
	}
	var want strings.Builder
	for _, arg := range args {
		want.WriteString(arg.String() + "\n")
	}
	if stdout.String() != want.String() || stderr.Len() != 0 {
		t.Errorf("run printed %q and %q, want %q and nothing", stdout.String(), stderr.String(), want.String())
	}
}

func TestUsageAndUnreadablePins(t *testing.T) {
	for name, tc := range map[string]struct {
		args []string
		code int
		want string
	}{
		"no subcommand":       {nil, 2, "usage: bazel-pins build-args"},
		"another subcommand":  {[]string{"pins"}, 2, "usage: bazel-pins build-args"},
		"an extra argument":   {[]string{"build-args", "x"}, 2, "usage: bazel-pins build-args"},
		"a root without pins": {[]string{"build-args", "-root", t.TempDir()}, 1, "bazel-pins: open "},
	} {
		t.Run(name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code := run(tc.args, &stdout, &stderr)
			if code != tc.code || stdout.Len() != 0 || !strings.Contains(stderr.String(), tc.want) {
				t.Errorf("run(%q) = %d, %q, %q; want %d, nothing, and %q", tc.args, code, stdout.String(), stderr.String(), tc.code, tc.want)
			}
		})
	}
}
