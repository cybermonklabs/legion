package main

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"
)

func TestProtectsFilesReadByBazelLock(t *testing.T) {
	t.Parallel()
	const tables = `{"moduleExtensions":{"//bazel:extensions.bzl%runtime":{},"@@upstream+//:missing.bzl%other":{}}}`
	repo := fstest.MapFS{
		"MODULE.bazel.lock":    {Data: []byte(tables)},
		"bazel/extensions.bzl": {Data: []byte(`load(":transitive.bzl", "repo")`)},
		"bazel/transitive.bzl": {Data: []byte(`load("//common:leaf.bzl", "source")`)},
		"common/leaf.bzl":      {Data: []byte(`source = "input"`)},
		"common/unused.bzl":    {Data: []byte(`unused = "not hashed"`)},
	}
	protected := make(map[string]bool)
	if err := protectLockedExtensions(repo, protected); err != nil {
		t.Fatal(err)
	}
	if len(protected) != 3 || !protected["bazel/extensions.bzl"] || !protected["bazel/transitive.bzl"] || !protected["common/leaf.bzl"] {
		t.Fatalf("wrong lockfile digest inputs protected: %v", protected)
	}
}

func TestFormatterFailureCancelsAnotherProcess(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	biome := filepath.Join(dir, "biome")
	const script = `#!/bin/sh
set -eu
case "$4" in
slow.ts) printf 'started\n' > started; sleep 8 & wait ;;
bad.ts) IFS= read -r marker < started; printf '%s\n' 'deliberate formatter failure' >&2; exit 42 ;;
*) exit 43 ;;
esac
`
	if err := os.WriteFile(biome, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	if output, err := exec.Command("mkfifo", filepath.Join(dir, "started")).CombinedOutput(); err != nil {
		t.Fatalf("make formatter synchronization pipes: %v: %s", err, output)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	err := formatScripts(ctx, dir, biome, map[string]string{"slow.ts": "1", "bad.ts": "2"}, 2, func(name string, _ []byte) {
		t.Errorf("saved output from an unsuccessful formatter: %s", name)
	})
	if ctx.Err() != nil || err == nil || !strings.Contains(err.Error(), "bad.ts: format the result:") ||
		!strings.Contains(err.Error(), "deliberate formatter failure") {
		t.Fatalf("expected the first formatter error before the deadline; got %v (context: %v)", err, ctx.Err())
	}
}

func TestGoCommentRemoval(t *testing.T) {
	t.Parallel()
	const src = `// Copyright 2026 Example Authors.
// SPDX-License-Identifier: Apache-2.0

//go:build linux
// +build linux

// Package example is public documentation.
package example

import _ "embed"

// Delete even an attached unexported doc.
//go:embed sample.txt
var data string

//go:generate echo keep

// Public appears in the API docs.
func Public() {
	// Delete a body comment.
	_ = "// not a comment" // Delete an end-of-line comment.
}

// Delete a private declaration doc.
func hidden() {
	//nolint:errcheck // keep the lint reason intact
	Public()
}

// keep the docs of the type, not inline implementation comments.
type Exported struct {
	// Delete the field comment.
	Value string
}

const (
	// One appears in the API docs.
	One = 1
	// Delete the private member comment.
	two = 2
)

func TestSerial() {
	// Not parallel: the test changes the environment.
}

//line original.go:42
func Example() {
	/* Delete a block comment. */
	println("literal output")
	// Output:
	// literal output
}
`
	const want = `// Copyright 2026 Example Authors.
// SPDX-License-Identifier: Apache-2.0

//go:build linux
// +build linux

// Package example is public documentation.
package example

import _ "embed"

//go:embed sample.txt
var data string

//go:generate echo keep

// Public appears in the API docs.
func Public() {
	_ = "// not a comment"
}

func hidden() {
	//nolint:errcheck // keep the lint reason intact
	Public()
}

// keep the docs of the type, not inline implementation comments.
type Exported struct {
	Value string
}

const (
	// One appears in the API docs.
	One = 1
	two = 2
)

func TestSerial() {
	// Not parallel: the test changes the environment.
}

//line original.go:42
func Example() {
	println("literal output")
	// Output:
	// literal output
}
`
	checkRewrite(t, "example_test.go", src, want)
}

func TestCgoPreamble(t *testing.T) {
	t.Parallel()
	const src = `package cgoexample

/*
#cgo CFLAGS: -Wall
#include <stdlib.h>
// This comment is inside the cgo preamble.
*/
import "C"

// A private declaration comment goes.
var data C.int

//export CalledFromC
func CalledFromC() {}

//extern external
func external()
`
	const want = `package cgoexample

/*
#cgo CFLAGS: -Wall
#include <stdlib.h>
// This comment is inside the cgo preamble.
*/
import "C"

var data C.int

//export CalledFromC
func CalledFromC() {}

//extern external
func external()
`
	checkRewrite(t, "cgo.go", src, want)
}

func TestGoBlockCommentSeparatesTokens(t *testing.T) {
	t.Parallel()
	checkRewrite(t, "example.go", "package example\nvar/**/x = 1/*\n*/\nvar y = 2\n", "package example\n\nvar x = 1\nvar y = 2\n")
}

func TestShellCommentRemoval(t *testing.T) {
	t.Parallel()
	const src = `#!/usr/bin/env bash
# SPDX-License-Identifier: Apache-2.0

# Delete this line.
# shellcheck disable=SC2034 # keep the reason
value='# not a comment' # delete this suffix
cat <<'DATA'
# data, not a comment
DATA
printf '%s\n' foo \
# A comment after a line continuation terminates the command.
echo bar
last=$(echo '# not a comment' # delete this suffix too
# delete this inside the substitution
)
`
	const want = `#!/usr/bin/env bash
# SPDX-License-Identifier: Apache-2.0

# shellcheck disable=SC2034 # keep the reason
value='# not a comment'
cat <<'DATA'
# data, not a comment
DATA
printf '%s\n' foo \

echo bar
last=$(echo '# not a comment'
)
`
	checkRewrite(t, "script.sh", src, want)
}

func TestStarlarkCommentRemoval(t *testing.T) {
	t.Parallel()
	const src = `# Copyright Example Authors

# gazelle:exclude sample
# Delete this header.
load("//pkg:defs.bzl", "thing")  # keep

thing(
    name = "# literal",  # delete this suffix
    # delete this before an argument
    srcs = [
        "a.go",  # keep: required by another rule
        # delete this before a closing bracket
    ],
    # delete this before the end
)

# Delete the tail.
`
	const want = `# Copyright Example Authors

# gazelle:exclude sample
load("//pkg:defs.bzl", "thing")  # keep

thing(
    name = "# literal",
    srcs = [
        "a.go",  # keep: required by another rule
    ],
)
`
	for _, path := range []string{"BUILD", "BUILD.bazel", "MODULE.bazel", "a.bzl"} {
		checkRewrite(t, path, src, want)
	}
}

func TestStarlarkKeepsCommentUsedByBuildifier(t *testing.T) {
	t.Parallel()
	const sorted = `filegroup(
    name = "sample",
    srcs = [
        "a.txt",
        # Remove this: these inputs already sort in this order.
        "b.txt",
    ],
)
`
	const ordered = `filegroup(
    name = "sample",
    srcs = [
        "b.txt",
        # This line stops Buildifier from reordering the inputs.
        "a.txt",
    ],
)
`
	checkRewrite(t, "BUILD.bazel", "# Remove this file description.\n"+ordered, ordered)
	checkRewrite(t, "BUILD.bazel", sorted, `filegroup(
    name = "sample",
    srcs = [
        "a.txt",
        "b.txt",
    ],
)
`)
}

func TestStarlarkDoesNotCreateTwoBlankLines(t *testing.T) {
	t.Parallel()
	checkRewrite(t, "BUILD.bazel", `filegroup(name = "first")

# Remove this paragraph.

# keep
filegroup(name = "second")
`, `filegroup(name = "first")

# keep
filegroup(name = "second")
`)
	checkRewrite(t, "BUILD.bazel", `filegroup(name = "first")

# Remove this standalone description.

# Remove this description of the next rule.
# keep
filegroup(name = "second")
`, `filegroup(name = "first")

# keep
filegroup(name = "second")
`)
}

func TestStarlarkKeepsBuildifierSortGuardsOutsideLists(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		path   string
		source string
		keep   string
	}{
		{
			path: "BUILD.bazel",
			source: `# Remove this description.
filegroup(
    name = "sample",
    srcs =
        # Hold the wrapper around the ordered inputs.
        (["z.txt", "a.txt"]),
)
`,
			keep: "# Hold the wrapper around the ordered inputs.",
		},
		{
			path: "MODULE.bazel",
			source: `# Remove this description.
ext = use_extension("//:ext.bzl", "ext")

use_repo(
    ext,
    "z",
    # Repositories from the second group.
    "a",
)
`,
			keep: "# Repositories from the second group.",
		},
	} {
		t.Run(tt.path, func(t *testing.T) {
			got, err := rewrite(tt.path, []byte(tt.source))
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Contains(got, []byte(tt.keep)) || bytes.Contains(got, []byte("# Remove this description.")) {
				t.Fatalf("wrong Buildifier comments preserved:\n%s", got)
			}
			again, err := rewrite(tt.path, got)
			if err != nil || !bytes.Equal(got, again) {
				t.Fatalf("second rewrite differs: %v\n%s", err, again)
			}
		})
	}
}

func TestGeneratedAndFixturesAreUntouched(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"testdata/source.go", "a/fixtures/source.go", "a/__fixtures__/source.go", "a/source.generated.go", "a/source_generated.go"} {
		checkRewrite(t, path, "not Go source; do not parse", "not Go source; do not parse")
	}
	const generated = "// Code generated by example. DO NOT EDIT.\n\npackage example\n\n// Do not delete.\nvar x int\n"
	checkRewrite(t, "source.go", generated, generated)
	const wrapped = "// Code generated by example from\n// an input file. DO NOT EDIT.\n\npackage example\n\n// Do not delete.\nvar x int\n"
	checkRewrite(t, "wrapped.go", wrapped, wrapped)
}

func TestKeepsReleaseMarker(t *testing.T) {
	t.Parallel()
	const marker = "// kept for one " + "release: sample\n"
	checkRewrite(t, "example.go", "package example\n\n// Delete.\n"+marker+"var x int\n", "package example\n\n"+marker+"var x int\n")
}

func TestRepositoryCommentConsumers(t *testing.T) {
	t.Parallel()
	checkRewrite(t, "packages/daemon/internal/api/contract_20261222000000_sample.go", "// Contract fixture.\n", "// Contract fixture.\n")
	checkRewrite(t, "packages/envoy/internal/dispatch/api/sample.go",
		"package api\n\n// Delete.\n// Calls refuseClosed here.\nfunc sample() {}\n",
		"package api\n\n// Calls refuseClosed here.\nfunc sample() {}\n")
	checkRewrite(t, "packages/envoy/internal/session/sample.go",
		"package session\n\n// Repair on the next\n// registration.\nfunc sample() {\n\t// Delete.\n}\n",
		"package session\n\n// Repair on the next\n// registration.\nfunc sample() {\n}\n")
	checkRewrite(t, "scripts/daemon-contract.sh", "#!/usr/bin/env bash\n# Help printed by the command.\nset -eu\n# Delete.\ntrue\n",
		"#!/usr/bin/env bash\n# Help printed by the command.\nset -eu\ntrue\n")
}

func TestPreservesShellLineNumbersAndStarlarkLineEndings(t *testing.T) {
	t.Parallel()
	checkRewrite(t, "line.sh",
		"#!/usr/bin/env bash\n# Delete.\nprintf '%s\\n' \"$LINENO\"\n",
		"#!/usr/bin/env bash\n\nprintf '%s\\n' \"$LINENO\"\n")
	checkRewrite(t, "BUILD.bazel", "filegroup(name = \"x\")  # Delete.\r\n", "filegroup(name = \"x\")\r\n")
}

func checkRewrite(t *testing.T, path, src, want string) {
	t.Helper()
	got, err := rewrite(path, []byte(src))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != want {
		t.Fatalf("%s:\ngot:\n%s\nwant:\n%s", path, got, want)
	}
	again, err := rewrite(path, got)
	if err != nil || !bytes.Equal(again, got) {
		t.Fatalf("%s: second pass changed the result: %v\n%s", path, err, again)
	}
}
