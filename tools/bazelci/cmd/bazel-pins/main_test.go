package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/tools/bazelci/pins"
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

func TestRowsChanged(t *testing.T) {
	const manifest = "tools:\n  - name: shellcheck\n    version: 0.11.0\n    digest: abc\n" +
		"  - name: shellcheck-aarch64\n    version: 0.11.0\n" +
		"  - name: bun\n    version: 1.4.4\n"
	for _, tc := range []struct {
		name       string
		base, head string
		code       int
	}{
		{"unchanged", manifest, manifest, 0},
		{"matching field changed", manifest, strings.Replace(manifest, "digest: abc", "digest: def", 1), 1},
		{"matching name changed", manifest, strings.Replace(manifest, "shellcheck-aarch64", "shellcheck-arm64", 1), 1},
		{"matching row removed", manifest, strings.Replace(manifest, "  - name: shellcheck-aarch64\n    version: 0.11.0\n", "", 1), 1},
		{"nonmatching field changed", manifest, strings.Replace(manifest, "1.4.4", "1.4.5", 1), 0},
		{"nonmatching row added", manifest, manifest + "  - name: go\n    version: 1.27.3\n", 0},
		{"comments ignored", manifest, strings.Replace(manifest, "    digest: abc", "    # a comment\n    digest: abc", 1), 0},
		{"raw field spelling changed", manifest, strings.Replace(manifest, "digest: abc", "digest: \"abc\"", 1), 1},
		{"field changed after top-level comment", strings.Replace(manifest, "    digest: abc", "# comment\n    digest: abc", 1), strings.Replace(manifest, "    digest: abc", "# comment\n    digest: def", 1), 1},
		{"unparsed field added", manifest, strings.Replace(manifest, "    digest: abc", "   ignored text\n    digest: abc", 1), 1},
		{"malformed matching row", manifest, strings.Replace(manifest, "digest: abc", "digest: [", 1), 1},
		{"malformed nonmatching row", manifest, manifest + "  - name: go\n    version: [\n", 1},
		{"malformed base", "tools: [", manifest, 1},
		{"identical malformed rows", "tools:\n  - name: shellcheck\n    broken\n", "tools:\n  - name: shellcheck\n    broken\n", 1},
		{"identical unparsed fields", "tools:\n  - name: shellcheck\n    nested:\n      version: 1\n", "tools:\n  - name: shellcheck\n    nested:\n      version: 1\n", 1},
		{"duplicate fields", manifest, strings.Replace(manifest, "    digest: abc", "    digest: old\n    digest: abc", 1), 1},
		{"another YAML document", manifest, manifest + "---\ntools: []\n", 1},
		{"empty head", manifest, "", 1},
		{"no matching head rows", manifest, strings.ReplaceAll(manifest, "shellcheck", "other"), 1},
		{"no matching base rows", strings.ReplaceAll(manifest, "shellcheck", "other"), manifest, 1},
		{"neither has matching rows", "tools: []\n", "tools: []\n", 1},
		{"missing base", "<missing>", manifest, 1},
		{"missing head", manifest, "<missing>", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			base, head := filepath.Join(dir, "base.yaml"), filepath.Join(dir, "head.yaml")
			for path, text := range map[string]string{base: tc.base, head: tc.head} {
				if text != "<missing>" {
					if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
						t.Fatal(err)
					}
				}
			}
			var stdout, stderr bytes.Buffer
			code := run([]string{"rows-changed", "--base", base, "--head", head, "--prefix", "shellcheck"}, &stdout, &stderr)
			if code != tc.code || stdout.Len() != 0 {
				t.Errorf("run = %d, stdout %q, stderr %q; want %d and no stdout", code, stdout.String(), stderr.String(), tc.code)
			}
		})
	}
}
