#!/usr/bin/env bash
# red-at-base.test.sh - Drives scripts/red-at-base.sh against a scratch git repository this test
# makes in its own temporary directory: a base commit, and a change after it that fixes three faults
# of the base (calc.Add adds one too many, lib's total of an empty list is -1, version.txt says 1)
# and adds tests that prove each fix. The test runs the tool over lists of lines and reads what it
# prints for each line and how it exits:
#
# - three lines together, a test the base fails, a test the base passes and a regex that matches
#   nothing, read RED, GREEN and NO-TEST, and the tool exits 1;
# - each kind reads each verdict it can give: go (a test that does not build at the base, a skip, a
#   subtest, a parent that fails before its subtest starts, a base that does not build without the
#   line's files, a file the checkout has not committed, GOFLAGS passed through, a passing test
#   that prints failure lines, regexes whose alternatives stand at different depths, a base whose
#   every file of the package a build constraint leaves out, a package the base lacks, a subtest
#   whose name holds a no-break space, a run that ends inside the test the regex names, a build
#   that needs a module the cache does not hold, a module no go.work lists, and a test file the
#   change renames), bun (a workspace package that must resolve to the base's copy, an installed
#   package that must resolve at all, a skip, no match, an import the base
#   lacks, a package nobody installed, a teardown whose assertion the base breaks, a setup that
#   fails, two files in one line), e2e (a case that fails in the worktree and would pass in the
#   checkout, a case that passes, a case the script does not have, two cases in one line, a case
#   that skips, one that prints its start and no result, one that dies after its start, a driver
#   that the line's Go file keeps from building at the base, a base whose own driver does not
#   build, a driver that builds after the copy, and unavailable-dependency drivers under private
#   writable and inherited read-only caches) and cmd (a script that reads the base and exits
#   non-zero, a command that exits 0, a command and a directory the base lacks, a script the line
#   does not copy, an interpreter that is not there, an interpreter the line's own file lacks, a
#   command that exits 127 itself, a script bash finds on PATH, the line's own TMPDIR, a bash
#   command string, exported BASHOPTS and SHELLOPTS unchanged by the launcher, PWD and OLDPWD for
#   a non-shell command);
# - a source file the change renames away stays at the base, where the line's test reads it: a bun
#   module that another module imports, a Go file beside one that does not read it, and a Go file
#   beside one that reads it; and a test file the checkout renames and has not committed stays at
#   the base too, and its second declaration of a test reads NO-TEST at a go line and at an e2e
#   driver;
# - four controls run in the checkout before the cases, so that the base and not the test is what
#   fails there: the teardown that checks the empty total, the subtest whose name holds a no-break
#   space, the version check and the e2e driver cases. The other lines that must read red are not
#   controlled that way, and three of them fail in the checkout too (the setup that throws, the
#   command that exits 127, and the case that dies): the tool reads a line at the base alone, so
#   RED there is the change's evidence only for a line that passes at the head;
# - a list whose every line is red, a BUILD-FAILED among them, exits 0;
# - the tool leaves nothing behind in the checkout, in its git directory or in TMPDIR, even when a
#   TERM stops it while a test runs;
# - a bad list or argument exits 2 before any test runs, and so does a list that holds no line, a
#   cmd line with no field -- and one with no command after it; a TMPDIR inside the checkout is
#   refused before any test runs, and a file named through a symlink of the base that leads out of
#   the worktree is refused mid-run, after the lines before it have printed.
# - genuine captured Go JSON and plain build logs exercise the shared decoder, retaining source
#   errors as BUILD-FAILED and filesystem/offline refusals as NO-TEST;
# - only the offline-policy fixtures get private empty writable GOMODCACHE directories, to reach
#   GOPROXY=off. Other cases inherit the caller's module cache, which Bazel mounts read-only.
set -euo pipefail

# Hermetic: the developer's global and system git configuration (commit.gpgsign, core.hooksPath)
# must not reach the scratch repository or the tool under test.
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1

project_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
readonly project_root
readonly tool="${project_root}/scripts/red-at-base.sh"
scratch="$(mktemp -d "${TMPDIR:-/tmp}/red-at-base-test.XXXXXX")"
readonly scratch
readonly repo="${scratch}/repo"
# The TMPDIR of every run of the tool, so this test can read what a run left there.
readonly tool_tmp="${scratch}/tool-tmp"
background_pid=''

# A run this test started in the background is stopped by the process id it recorded, and the
# scratch directory, which holds the repository and every worktree the tool made of it, is removed
# by its own path.
cleanup() {
  if [[ -n $background_pid ]]; then
    kill "$background_pid" 2>/dev/null || true
    wait "$background_pid" 2>/dev/null || true
  fi
  rm -rf -- "$scratch"
}
trap cleanup EXIT

# A no-break space, U+00A0, as UTF-8: a field of a list may hold it, and Go rewrites it to _.
readonly nbsp=$'\xc2\xa0'

for program in git go bun awk realpath python3; do
  command -v "$program" >/dev/null || {
    echo "red-at-base.test.sh: $program is not on PATH, and the tool needs it" >&2
    exit 1
  }
done

scratch_git() {
  git -C "$repo" -c user.name='Scratch' -c user.email='scratch@example.com' -c commit.gpgsign=false "$@"
}

# write <path> <text>: one file of the scratch repository.
write() {
  mkdir -p "$(dirname "${repo}/$1")"
  printf '%s\n' "$2" >"${repo}/$1"
}

mkdir -p "$repo" "$tool_tmp"
git init -q -b main "$repo"

# ---- the base ------------------------------------------------------------------------------------
write .gitignore 'node_modules/'
write go.mod 'module example.com/scratch

go 1.22'
# A workspace that lists the root module alone: a module of the change beside it is a module the
# workspace does not list, which a run of go that reads this file could not build.
write go.work 'go 1.22

use .'
write calc/calc.go 'package calc

// Add is wrong at the base: it adds one too many.
func Add(a, b int) int { return a + b + 1 }

func Neg(a int) int { return -a }'
write calc/neg_test.go 'package calc

import "testing"

func TestNeg(t *testing.T) {
	if Neg(2) != -2 {
		t.Fatal("Neg(2) is not -2")
	}
}'
# A package that does not build at the base by itself.
write broken/half.go 'package broken

func Half(a int) int { return a / two }'
write package.json '{ "name": "scratch", "private": true }'
write lib/package.json '{ "name": "@scratch/lib", "version": "1.0.0", "main": "index.ts" }'
write lib/index.ts '// total is wrong at the base for an empty list.
export function total(xs: number[]): number {
  return xs.length === 0 ? -1 : xs.reduce((a, b) => a + b);
}'
write web/package.json '{ "name": "@scratch/web", "private": true }'
# A package whose every Go file a build constraint leaves out: at the base it builds nothing.
write live/live.go '//go:build scratchlive

package live

func Ready() bool { return true }'
write live/live_test.go '//go:build scratchlive

package live

import "testing"

func TestLiveIsReady(t *testing.T) {
	if !Ready() {
		t.Fatal("not ready")
	}
}'
# Two packages whose e2e test binaries are the drivers of scripts/e2e/scratch-driver.sh, as the
# repository's live proofs build theirs (go test -c -tags e2e): e2edriver builds at the base, and
# e2ebroken's own e2e test file calls Three, which the base lacks, so its driver does not build
# there.
write e2edriver/driver.go 'package e2edriver

func Ready() bool { return true }'
write e2edriver/ready_e2e_test.go '//go:build e2e

package e2edriver

import "testing"

func TestReady(t *testing.T) {
	if !Ready() {
		t.Fatal("not ready")
	}
}'
write e2ebroken/broken.go 'package e2ebroken

func Two() int { return 2 }'
write e2ebroken/broken_e2e_test.go '//go:build e2e

package e2ebroken

import "testing"

func TestThree(t *testing.T) {
	if Three() != 3 {
		t.Fatal("three is not three")
	}
}'
# This separate driver builds at the base without an external dependency. The line later copies
# a module requirement and the captured unavailable-dependency test into it, so a refusal must
# come from the post-copy driver check, not the base preflight.
write e2eoffline/go.mod 'module example.com/offline

go 1.22'
write e2eoffline/driver.go 'package offline

func Ready() bool { return true }'
write e2eoffline/ready_e2e_test.go '//go:build e2e

package offline

import "testing"

func TestReady(t *testing.T) {
	if !Ready() {
		t.Fatal("not ready")
	}
}'
# Programs of the base exercise PATH lookup, a failed exec, and the command's own exit status.
write bin/pass-on-path.sh 'echo "pass-on-path ran"'
write bin/bad-interpreter '#!/no/such/interpreter
echo "the interpreter ran"'
write bin/exits-127 '#!/usr/bin/env bash
echo "about to exit 127"
exit 127'
chmod +x "${repo}/bin/bad-interpreter" "${repo}/bin/exits-127"
write bin/exec-then-continue.sh 'exec /no/such/program-for-launch-probe
echo "continued after failed exec"
exit 0'
# shellcheck disable=SC2016 # the script reports its own inherited options
write bin/shell-options.sh 'printf "BASHOPTS=%s\nSHELLOPTS=%s\nend-of-options\n" "$BASHOPTS" "$SHELLOPTS"'
write bin/pass-executable '#!/usr/bin/env bash
echo "pass-executable ran"'
chmod +x "${repo}/bin/pass-executable"
write bin/check-directory.py 'import os
import sys

cwd = os.getcwd()
print("PWD=" + os.environ.get("PWD", "<absent>"), flush=True)
print("cwd=" + cwd, flush=True)
assert os.environ.get("PWD") == cwd, "PWD does not identify the working directory"
assert os.environ.get("OLDPWD") == sys.argv[1], "OLDPWD does not identify the launch directory"
print("PWD matches the working directory; OLDPWD matches the launch directory")'
write version.txt '1'
# Files of the base that the change renames away: a module that another module imports, a Go file
# beside one that does not read it, and a Go file beside one that reads it.
write web/src/util.ts 'export function twice(n: number): number {
  return n * 2;
}'
write web/src/sum.ts 'import { twice } from "./util";

export function sumTwice(a: number, b: number): number {
  return twice(a + b);
}'
write shape/area.go 'package shape

func Area(w, h int) int { return w * h }'
write shape/shape.go 'package shape

type Rect struct{ W, H int }'
write scale/scale.go 'package scale

// Double is wrong at the base: it adds one too many.
func Double(a int) int { return a + a + 1 }'
write scale/quad.go 'package scale

func Quad(a int) int { return Double(Double(a)) }'
# Test files of the base that the checkout renames and has not committed: one of go test, and one
# of the e2e driver.
write staged/staged.go 'package staged

func One() int { return 1 }'
write staged/one_test.go 'package staged

import "testing"

func TestOne(t *testing.T) {
	if One() != 1 {
		t.Fatal("One() is not 1")
	}
}'
write staged/one_e2e_test.go '//go:build e2e

package staged

import "testing"

func TestOneE2E(t *testing.T) {
	if One() != 1 {
		t.Fatal("One() is not 1")
	}
}'
# A directory of the base that is a symlink out of the checkout, and the Go test file it leads to,
# which lives beside the repository and not in it: a line that names a file through the link reads
# a path of the worktree that leads out of the worktree, and the tool refuses it.
mkdir -p "${scratch}/outside"
printf '%s\n' 'package escape

import "testing"

func TestEscape(t *testing.T) {}' >"${scratch}/outside/escape_test.go"
ln -s ../outside "${repo}/escape"
scratch_git add -A
scratch_git commit -q -m 'the base'
base_commit="$(scratch_git rev-parse HEAD)"
readonly base_commit

# ---- the change: the fixes and the tests that prove them --------------------------------------------
write calc/calc.go 'package calc

func Add(a, b int) int { return a + b }

func Neg(a int) int { return -a }

func Mul(a, b int) int { return a * b }'
write calc/add_test.go 'package calc

import "testing"

func TestAddOfTwoAndTwoIsFour(t *testing.T) {
	if got := Add(2, 2); got != 4 {
		t.Fatalf("Add(2, 2) = %d, want 4", got)
	}
}'
# The change renames a test file of the base and adds a test to the file it renames it to. No list
# can name the base's own copy, which declares TestNeg as well: the tool removes it.
scratch_git mv calc/neg_test.go calc/negation_test.go
write calc/negation_test.go 'package calc

import "testing"

func TestNeg(t *testing.T) {
	if Neg(2) != -2 {
		t.Fatal("Neg(2) is not -2")
	}
}

func TestNegOfZero(t *testing.T) {
	if Neg(0) != 0 {
		t.Fatal("Neg(0) is not 0")
	}
}'
# A test that ends the run inside itself where the base breaks its first assertion: go reports the
# test's start and no result of it.
write calc/exit_test.go 'package calc

import (
	"os"
	"testing"
)

func TestExitsInsideItself(t *testing.T) {
	if Add(2, 2) != 4 {
		os.Exit(3)
	}
}'
write calc/neg_more_test.go 'package calc

import "testing"

func TestNegOfNegIsItself(t *testing.T) {
	if Neg(Neg(3)) != 3 {
		t.Fatal("Neg(Neg(3)) is not 3")
	}
}'
write calc/mul_test.go 'package calc

import "testing"

func TestMulOfTwoAndThree(t *testing.T) {
	if Mul(2, 3) != 6 {
		t.Fatal("Mul(2, 3) is not 6")
	}
}'
write calc/skip_test.go 'package calc

import "testing"

func TestNeedsADatabase(t *testing.T) {
	t.Skip("no database was given")
}'
write calc/sub_test.go 'package calc

import "testing"

func TestTable(t *testing.T) {
	t.Run("zero", func(t *testing.T) {
		if Neg(0) != 0 {
			t.Fatal("Neg(0) is not 0")
		}
	})
	t.Run("two_and_two", func(t *testing.T) {
		if Add(2, 2) != 4 {
			t.Fatal("Add(2, 2) is not 4")
		}
	})
}

func TestWithSetup(t *testing.T) {
	if Add(0, 0) != 0 {
		t.Fatal("setup: Add(0, 0) is not 0")
	}
	t.Run("new", func(t *testing.T) {})
}'
write calc/tagged_test.go '//go:build scratchtag

package calc

import "testing"

func TestTagged(t *testing.T) {
	if Add(1, 1) != 2 {
		t.Fatal("Add(1, 1) is not 2")
	}
}'
write broken/half.go 'package broken

func Half(a int) int { return a / 2 }'
write broken/half_test.go 'package broken

import "testing"

func TestHalfOfFour(t *testing.T) {
	if Half(4) != 2 {
		t.Fatal("Half(4) is not 2")
	}
}'
# A test that prints a transcript holding failure lines of its own, and passes at the base too.
write calc/transcript_test.go 'package calc

import (
	"fmt"
	"testing"
)

func TestLoggedTranscript(t *testing.T) {
	fmt.Println("--- FAIL: ExampleNestedProcess (0.00s)")
	fmt.Println("--- FAIL: TestLoggedTranscript (0.00s)")
	fmt.Println("offline_test.go:6:2: mkdir /module-cache/cache: read-only file system")
	fmt.Println("offline_test.go:6:2: open /module-cache/cache/download/dependency.lock: permission denied")
	fmt.Println("offline_test.go:6:2: module lookup disabled by GOPROXY=off")
	fmt.Println("go: toolchain not available")
	if Neg(1) != -1 {
		t.Fatal("Neg(1) is not -1")
	}
}

func TestFailingLoggedTranscript(t *testing.T) {
	fmt.Println("offline_test.go:6:2: mkdir /module-cache/cache: read-only file system")
	fmt.Println("offline_test.go:6:2: open /module-cache/cache/download/dependency.lock: permission denied")
	fmt.Println("offline_test.go:6:2: module lookup disabled by GOPROXY=off")
	fmt.Println("go: toolchain not available")
	if Add(2, 2) != 4 {
		t.Fatal("Add(2, 2) is not 4")
	}
}'
# An untagged test, new beside the base's tagged files, and a test in a package the base lacks.
write live/version_test.go 'package live

import (
	"os"
	"strings"
	"testing"
)

func TestVersionIsTwo(t *testing.T) {
	version, err := os.ReadFile("../version.txt")
	if err != nil || strings.TrimSpace(string(version)) != "2" {
		t.Fatalf("version.txt holds %q (%v)", version, err)
	}
}'
write fresh/fresh_test.go 'package fresh

import (
	"os"
	"strings"
	"testing"
)

func TestFreshPackageReadsTwo(t *testing.T) {
	version, err := os.ReadFile("../version.txt")
	if err != nil || strings.TrimSpace(string(version)) != "2" {
		t.Fatalf("version.txt holds %q (%v)", version, err)
	}
}'
# A module of its own whose test needs a module nobody downloaded. Its go.sum lets Go try the
# module lookup. A private writable cache reaches GOPROXY=off; the inherited read-only cache can
# refuse the write first. Both mean no test ran, not a source error at the base.
write offline/go.mod 'module example.com/offline

go 1.22

require example.com/absent v1.0.0'
write offline/go.sum 'example.com/absent v1.0.0 h1:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=
example.com/absent v1.0.0/go.mod h1:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA='
write offline/offline_test.go 'package offline

import (
	"testing"

	"example.com/absent"
)

func TestNeedsADownload(t *testing.T) {
	if absent.Answer() != 42 {
		t.Fatal("the answer is not 42")
	}
}'
# The e2e consumer uses the same dependency and test body as the genuine driver capture, adding
# only the e2e build tag. The base has a buildable driver before these files are copied.
cp -- "${repo}/offline/go.mod" "${repo}/e2eoffline/go.mod"
cp -- "${repo}/offline/go.sum" "${repo}/e2eoffline/go.sum"
{
  printf '//go:build e2e\n\n'
  cat "${repo}/offline/offline_test.go"
} >"${repo}/e2eoffline/needs_download_e2e_test.go"
# A module of its own that the base's go.work does not list, and a test of it that the base fails.
write apart/go.mod 'module example.com/apart

go 1.22'
write apart/apart_test.go 'package apart

import (
	"os"
	"strings"
	"testing"
)

func TestApartReadsTwo(t *testing.T) {
	version, err := os.ReadFile("../version.txt")
	if err != nil || strings.TrimSpace(string(version)) != "2" {
		t.Fatalf("version.txt holds %q (%v)", version, err)
	}
}'
# A program of the change whose interpreter is not there: a command the line itself copies in.
write bin/new-tool '#!/no/such/interpreter
echo "the new tool ran"'
chmod +x "${repo}/bin/new-tool"
write lib/index.ts 'export function total(xs: number[]): number {
  return xs.reduce((a, b) => a + b, 0);
}

export function count(xs: number[]): number {
  return xs.length;
}'
write web/src/total.test.ts 'import { expect, test } from "bun:test";
import { total } from "@scratch/lib";
import { pad } from "pad-local";

test("total of an empty list is zero", () => {
  expect(total([])).toBe(0);
});

test("total of one and two is three", () => {
  expect(total([1, 2])).toBe(3);
});

test("pads a number", () => {
  expect(pad(7)).toBe("007");
});

test.skip("waits for a server", () => {});'
write web/src/count.test.ts 'import { expect, test } from "bun:test";
import { count } from "@scratch/lib";

test("counts", () => {
  expect(count([1, 2, 3])).toBe(3);
});'
write web/src/missing.test.ts 'import { expect, test } from "bun:test";
import { nothing } from "not-installed-anywhere";

test("imports", () => {
  expect(nothing).toBeDefined();
});'
# Hooks that fail: bun counts each as a failed test named (unnamed). The teardown asserts a
# postcondition that the base breaks (the total of an empty list) and the change keeps.
write web/src/hooks.test.ts 'import { afterAll, expect, test } from "bun:test";
import { total } from "@scratch/lib";

afterAll(() => {
  expect(total([])).toBe(0);
});

test("passes before a teardown that checks the empty total", () => {
  expect(1).toBe(1);
});

test("totals an empty list beside a checking teardown", () => {
  expect(total([])).toBe(0);
});'
write web/src/setup.test.ts 'import { beforeAll, expect, test } from "bun:test";

beforeAll(() => {
  throw new Error("the setup fails");
});

test("never runs after a failing setup", () => {
  expect(1).toBe(1);
});'
# shellcheck disable=SC2016 # the script's own expansions, run by its bash
write scripts/e2e/scratch-cases.sh '#!/usr/bin/env bash
# The cases of SCRATCH_CASES_E2E_CASES, commas between them, each read against the checkout it runs in.
set -euo pipefail
root=$(git rev-parse --show-toplevel)
for case in ${SCRATCH_CASES_E2E_CASES//,/ }; do
  case $case in
  version-is-two)
    echo "== $case"
    version=$(<"$root/version.txt")
    [[ $version == 2 ]] || { echo "FAIL $case: version.txt holds $version"; exit 1; }
    echo "ok $case"
    ;;
  version-file-exists)
    echo "== $case"
    [[ -f $root/version.txt ]] || { echo "FAIL $case: no version.txt"; exit 1; }
    echo "ok $case"
    ;;
  waits)
    echo "== $case"
    : >"$RED_AT_BASE_TEST_MARK"
    sleep 3
    echo "ok $case"
    ;;
  skips)
    echo "== $case"
    echo "SKIP $case: no database was given"
    ;;
  start-only)
    echo "== $case"
    ;;
  dies)
    echo "== $case"
    exit 3
    ;;
  *)
    echo "scratch-cases.sh: no case is named $case" >&2
    exit 2
    ;;
  esac
done'
# The change gives e2edriver Fresh and a test of it, and gives e2ebroken the Three its own e2e test
# calls, with one more e2e test. The driver script builds the driver of each case's package before
# the case starts, as a live proof does, and says so when the build fails.
write e2edriver/driver.go 'package e2edriver

func Ready() bool { return true }

func Fresh() int { return 2 }'
write e2edriver/fresh_e2e_test.go '//go:build e2e

package e2edriver

import "testing"

func TestFresh(t *testing.T) {
	if Fresh() != 2 {
		t.Fatal("fresh is not two")
	}
}'
write e2ebroken/broken.go 'package e2ebroken

func Two() int { return 2 }

func Three() int { return 3 }'
write e2ebroken/more_e2e_test.go '//go:build e2e

package e2ebroken

import "testing"

func TestBroken(t *testing.T) {
	if Two() != 2 {
		t.Fatal("two is not two")
	}
}'
# shellcheck disable=SC2016 # the script's own expansions, run by its bash
write scripts/e2e/scratch-driver.sh '#!/usr/bin/env bash
# The cases of SCRATCH_DRIVER_E2E_CASES, commas between them, each run by the e2e test binary of its
# package, which the script builds before the case starts.
set -euo pipefail
[[ -z ${RED_AT_BASE_TEST_MARK:-} ]] || : >"$RED_AT_BASE_TEST_MARK"
root=$(git rev-parse --show-toplevel)
work=$(mktemp -d "${TMPDIR:-/tmp}/scratch-driver.XXXXXX")
trap '"'"'rm -rf -- "$work"'"'"' EXIT
for case in ${SCRATCH_DRIVER_E2E_CASES//,/ }; do
  test="Test${case^}"
  case $case in
  fresh | ready) package=e2edriver ;;
  broken) package=e2ebroken ;;
  needs-download) package=e2eoffline; test=TestNeedsADownload ;;
  *)
    echo "scratch-driver.sh: no case is named $case" >&2
    exit 2
    ;;
  esac
  go -C "$root/$package" test -c -tags e2e -o "$work/driver" . || {
    echo "FAIL driver: the driver did not build"
    exit 1
  }
  echo "== $case"
  "$work/driver" -test.count=1 -test.run "^${test}\$" || {
    echo "FAIL $case: the driver failed"
    exit 1
  }
  echo "ok $case"
done'
# A subtest whose name holds a no-break space (U+00A0), which the testing package rewrites to _ in
# both the name and the pattern.
write calc/unicode_test.go 'package calc

import "testing"

func TestUnicode(t *testing.T) {
	t.Run("a\u00a0b", func(t *testing.T) {
		if Add(2, 3) != 5 {
			t.Fatal("Add(2, 3) is not 5")
		}
	})
	t.Run("other", func(t *testing.T) {})
}'
# Two scripts a cmd line runs: one that reads the checkout it runs in, and one that reads its TMPDIR.
# shellcheck disable=SC2016 # the script's own expansions, run by its bash
write scripts/version-check.sh '#!/usr/bin/env bash
echo "reading version.txt"
version=$(<version.txt)
echo "version.txt holds $version"
[[ $version == 2 ]] || { echo "want 2"; exit 4; }
echo "version is two"'
# shellcheck disable=SC2016 # the script's own expansions, run by its bash
write scripts/tmp-check.sh '#!/usr/bin/env bash
case $TMPDIR in */red-at-base.*/cmd-tmp) ;; *) echo "TMPDIR is $TMPDIR, no directory of the tool"; exit 5 ;; esac
[[ -d $TMPDIR && -z $(ls -A "$TMPDIR") ]] || { echo "TMPDIR $TMPDIR is no empty directory"; exit 6; }
: >"$TMPDIR/written"
echo "TMPDIR is the line'"'"'s own, and empty"'
# The change renames util.ts to format.ts, and adds a test of the module that imports it.
scratch_git mv web/src/util.ts web/src/format.ts
write web/src/sum.ts 'import { twice } from "./format";

export function sumTwice(a: number, b: number): number {
  return twice(a + b);
}'
write web/src/sum.test.ts 'import { expect, test } from "bun:test";
import { sumTwice } from "./sum";

test("sums twice", () => {
  expect(sumTwice(1, 2)).toBe(6);
});'
# It renames area.go to rect.go, and adds a test of Area.
scratch_git mv shape/area.go shape/rect.go
write shape/area_test.go 'package shape

import "testing"

func TestAreaOfTwoByThree(t *testing.T) {
	if Area(2, 3) != 6 {
		t.Fatal("Area(2, 3) is not 6")
	}
}'
# It renames scale.go to double.go as it fixes Double, and adds a test of the fix.
scratch_git mv scale/scale.go scale/double.go
write scale/double.go 'package scale

func Double(a int) int { return a + a }'
write scale/double_test.go 'package scale

import "testing"

func TestDoubleOfTwoIsFour(t *testing.T) {
	if Double(2) != 4 {
		t.Fatalf("Double(2) = %d, want 4", Double(2))
	}
}'
write version.txt '2'
scratch_git add -A
scratch_git commit -q -m 'the change'
# A test the checkout has not committed: the tool copies what the working tree holds.
write calc/wip_test.go 'package calc

import "testing"

func TestWorkInProgress(t *testing.T) {
	if Add(5, 5) != 10 {
		t.Fatal("Add(5, 5) is not 10")
	}
}'
# Renames of test files that the checkout stages and has not committed, each to a file that
# declares the test of the base's file again and adds one.
scratch_git mv staged/one_test.go staged/first_test.go
write staged/first_test.go 'package staged

import "testing"

func TestOne(t *testing.T) {
	if One() != 1 {
		t.Fatal("One() is not 1")
	}
}

func TestFirst(t *testing.T) {
	if One() != 1 {
		t.Fatal("the first is not 1")
	}
}'
scratch_git mv staged/one_e2e_test.go staged/first_e2e_test.go
write staged/first_e2e_test.go '//go:build e2e

package staged

import "testing"

func TestOneE2E(t *testing.T) {
	if One() != 1 {
		t.Fatal("One() is not 1")
	}
}

func TestFirstE2E(t *testing.T) {
	if One() != 1 {
		t.Fatal("the first is not 1")
	}
}'

# ---- the installed packages, laid out as bun's isolated install lays them out -------------------------
# An installed package lives in the root's store, node_modules/.bun, and each package's own
# node_modules holds a relative link into the store, or to a workspace package of the repository.
# Git ignores all of it, so a worktree of the base has none of it until the tool mirrors it.
store_pad="node_modules/.bun/pad-local@1.0.0/node_modules/pad-local"
mkdir -p "${repo}/${store_pad}" "${repo}/node_modules/@scratch" "${repo}/web/node_modules/@scratch"
printf '%s\n' '{ "name": "pad-local", "version": "1.0.0", "type": "module", "main": "index.js" }' \
  >"${repo}/${store_pad}/package.json"
printf '%s\n' 'export function pad(n) { return String(n).padStart(3, "0"); }' >"${repo}/${store_pad}/index.js"
ln -s ".bun/pad-local@1.0.0/node_modules/pad-local" "${repo}/node_modules/pad-local"
ln -s "../../lib" "${repo}/node_modules/@scratch/lib"
ln -s "../../node_modules/.bun/pad-local@1.0.0/node_modules/pad-local" "${repo}/web/node_modules/pad-local"
ln -s "../../../lib" "${repo}/web/node_modules/@scratch/lib"

# ---- the harness -------------------------------------------------------------------------------------
# What the checkout holds, but its git directory: the tool must leave every entry as it found it.
snapshot() {
  (cd "$repo" && find . -path ./.git -prune -o -printf '%y %p %s %T@ %l\n' | LC_ALL=C sort)
}

status=0
output=''
# show: what the run just read printed, for the log of this test: its case, its exit status and
# the tool's stdout.
show() {
  echo "-- ${case_name} (exit ${status})"
  [[ -z $output ]] || while IFS= read -r printed; do echo "   $printed"; done <<<"$output"
}

# run_tool <list file> [NAME=value]...: the tool, at the top of the scratch repository, against the
# base, with the variables given; its exit status in status, its stdout in output, its stderr in
# ${scratch}/err.
run_tool() {
  local list=$1
  shift
  set +e
  (cd "$repo" && env TMPDIR="$tool_tmp" "$@" bash "$tool" --base "$base_commit" --list "$list" \
    >"${scratch}/out" 2>"${scratch}/err")
  status=$?
  set -e
  output="$(<"${scratch}/out")"
  show
}

# list <name> <line>...: a list file of the lines given.
list() {
  local file="${scratch}/$1.list"
  shift
  printf '%s\n' "$@" >"$file"
  printf '%s' "$file"
}

failures=0
case_name=''
# fail <text>: one expectation the case did not meet, with what the tool printed.
fail() {
  failures=$((failures + 1))
  {
    echo "FAIL: ${case_name}: $1"
    echo "  stdout:"
    while IFS= read -r printed; do echo "    $printed"; done <<<"$output"
    echo "  the last lines of stderr:"
    tail -n 25 "${scratch}/err" 2>/dev/null | sed 's/^/    /'
  } >&2
}

expect_status() {
  [[ $status == "$1" ]] || fail "expected exit $1, got $status"
}

# expect_verdict <line number> <verdict> [text the line names]: the tool's line for that line of
# the list reads that verdict, and names the text when one is given.
expect_verdict() {
  local line
  line="$(grep -E "^[A-Z-]+ line $1: " <<<"$output" || true)"
  [[ $line == "$2 line $1: "* ]] || fail "expected line $1 to read $2, got \"${line}\""
  [[ -z ${3:-} || $line == *"$3"* ]] || fail "expected line $1 to name \"$3\", got \"${line}\""
}

# expect_lines <count>: the tool printed one line for each line of the list, and nothing else.
expect_lines() {
  local count=0
  [[ -z $output ]] || count="$(wc -l <<<"$output")"
  [[ $count == "$1" ]] || fail "expected $1 lines on stdout, got $count"
}

# expect_nothing_left: no worktree entry in the repository's git directory, no directory of the
# tool in TMPDIR, and the checkout as it was.
expect_nothing_left() {
  local worktrees entries=()
  worktrees="$(git -C "$repo" worktree list --porcelain | grep -c '^worktree ' || true)"
  [[ $worktrees == 1 ]] || fail "expected the checkout alone in git worktree list, got $worktrees worktrees"
  if [[ -d ${repo}/.git/worktrees ]]; then
    shopt -s nullglob dotglob
    entries=("${repo}/.git/worktrees"/*)
    shopt -u nullglob dotglob
  fi
  ((${#entries[@]} == 0)) || fail "the repository's git directory still holds ${entries[*]##*/}"
  if compgen -G "${tool_tmp}/red-at-base.*" >/dev/null; then
    fail "TMPDIR still holds $(compgen -G "${tool_tmp}/red-at-base.*" | tr '\n' ' ')"
  fi
  [[ $(snapshot) == "$checkout_before" ]] ||
    fail "the checkout changed: $(diff <(printf '%s\n' "$checkout_before") <(snapshot) | head -n 5 | tr '\n' ' ')"
}

# ---- genuine decoder fixtures --------------------------------------------------------------------
# Build the actual helper from a writable source copy, as the tool does. The data retains each
# original stream, without headers or rewritten paths; provenance.json records their commands,
# source identities, exit statuses and hashes.
readonly captured_builds="${project_root}/scripts/red-at-base/fixtures/go-build"
readonly decoder_module="${scratch}/decoder-module"
readonly decoder="${scratch}/go-verdict"
cp -R -- "${project_root}/scripts/red-at-base" "$decoder_module"
env -u GOFLAGS GOWORK=off GOTOOLCHAIN=local GOPROXY=off \
  go -C "$decoder_module" build -o "$decoder" ./go-verdict

# captured_verdict <id> <verdict or empty> <diagnostic text> <helper argument>...:
# replay the received-order log, not a reconstructed or expected compiler message.
captured_verdict() {
  local id=$1 expected=$2 diagnostic=$3
  shift 3
  case_name="captured Go build: $id"
  status=0
  output="$("$decoder" "$@" <"${captured_builds}/${id}/stdout-stderr.txt" 2>"${scratch}/err")" || status=$?
  show
  expect_status 0
  if [[ -z $expected ]]; then
    [[ -z $output ]] || fail "expected no failure verdict for the successful build, got \"$output\""
  else
    [[ $output == "$expected"$'\t'* ]] || fail "expected $expected, got \"$output\""
    [[ $output == *"$diagnostic"* ]] || fail "expected the actual diagnostic \"$diagnostic\", got \"$output\""
  fi
}

captured_verdict a NO-TEST 'read-only file system' json '^TestNeedsADownload$' 1
captured_verdict b NO-TEST 'GOPROXY=off' json '^TestNeedsADownload$' 1
captured_verdict c BUILD-FAILED 'no such file or directory' json '^TestNeedsADownload$' 1
captured_verdict d NO-TEST 'read-only file system' build-log 'the captured driver' 1
captured_verdict e NO-TEST 'GOPROXY=off' build-log 'the captured driver' 1
captured_verdict go-source-error BUILD-FAILED 'undefined: Mul' json '^TestMulOfTwoAndThree$' 1
captured_verdict e2e-positive '' '' build-log 'the captured driver' 0
captured_verdict e2e-source-error BUILD-FAILED 'undefined: Fresh' build-log 'the captured driver' 1
# These are genuine compiler-error bytes, not a line verdict. The e2ebroken consumer below must
# still report NO-TEST: its pre-copy base check refuses the line before check_line_driver runs.
captured_verdict e2e-broken-base BUILD-FAILED 'undefined: Three' build-log 'the captured base build' 1

# ---- the controls pass in the checkout -----------------------------------------------------------------
# A line that must read red at the base proves the tool right only if its test passes at the change,
# so the base and not the test is what fails. Each test below runs in the checkout first.
case_name='the teardown that checks the empty total passes in the checkout'
set +e
(cd "${repo}/web" && bun test --no-install ./src/hooks.test.ts -t '^passes\sbefore\sa\steardown\sthat\schecks\sthe\sempty\stotal$') \
  >"${scratch}/out" 2>&1
status=$?
set -e
output="$(<"${scratch}/out")"
expect_status 0
[[ $output == *" 1 pass"* && $output == *" 0 fail"* ]] || fail 'expected bun to count 1 pass and 0 fail'
case_name='the subtest whose name holds a no-break space runs and passes in the checkout'
set +e
go -C "${repo}/calc" test -count=1 -v -run "^TestUnicode\$/^a${nbsp}b\$" . >"${scratch}/out" 2>&1
status=$?
set -e
output="$(<"${scratch}/out")"
expect_status 0
[[ $output == *"--- PASS: TestUnicode/a_b"* ]] || fail 'expected go to run and pass TestUnicode/a_b'
case_name='the version check passes in the checkout'
set +e
(cd "$repo" && bash scripts/version-check.sh) >"${scratch}/out" 2>&1
status=$?
set -e
output="$(<"${scratch}/out")"
expect_status 0
case_name='the e2e driver cases pass in the checkout'
set +e
(cd "$repo" && SCRATCH_DRIVER_E2E_CASES=fresh,broken,ready bash scripts/e2e/scratch-driver.sh) >"${scratch}/out" 2>&1
status=$?
set -e
output="$(<"${scratch}/out")"
expect_status 0
[[ $output == *"ok fresh"* && $output == *"ok broken"* && $output == *"ok ready"* ]] ||
  fail 'expected scratch-driver.sh to pass fresh, broken and ready in the checkout'
checkout_before="$(snapshot)"
readonly checkout_before

# ---- the cases -----------------------------------------------------------------------------------------
case_name='a red test, a green test and a regex that matches nothing read RED, GREEN and NO-TEST, and the tool exits 1'
run_tool "$(list three \
  'go calc ^TestAddOfTwoAndTwoIsFour$ calc/add_test.go' \
  'go calc ^TestNegOfNegIsItself$ calc/neg_more_test.go' \
  'go calc ^TestNoSuchTest$ calc/add_test.go')"
expect_status 1
expect_lines 3
expect_verdict 1 RED 'TestAddOfTwoAndTwoIsFour'
expect_verdict 2 GREEN 'TestNegOfNegIsItself'
expect_verdict 3 NO-TEST 'no tests to run'
expect_nothing_left

case_name='go: each verdict of a go line'
# The offline-policy row must reach the proxy refusal rather than the sandbox's cache write
# refusal. This empty writable cache belongs only to this fixture run, never the inherited cache.
mkdir -- "${scratch}/offline-policy-cache"
run_tool "$(list go \
  'go calc ^TestMulOfTwoAndThree$ calc/mul_test.go' \
  'go calc ^TestNeedsADatabase$ calc/skip_test.go' \
  'go calc ^TestTable$/^two_and_two$ calc/sub_test.go' \
  'go calc ^TestTable$/^zero$ calc/sub_test.go' \
  'go calc ^TestWithSetup$/^new$ calc/sub_test.go' \
  'go broken ^TestHalfOfFour$ broken/half_test.go' \
  'go calc ^TestWorkInProgress$ calc/wip_test.go' \
  'go calc ^TestTagged$ calc/tagged_test.go' \
  'go calc ^TestLoggedTranscript$ calc/transcript_test.go' \
  'go calc ^TestWithSetup$/^new$|^TestAbsent$ calc/sub_test.go' \
  'go calc ^TestTable$/^absent$|^TestAbsent$ calc/sub_test.go' \
  'go calc ^TestTable$/^two_and_two$|^TestAbsent$ calc/sub_test.go' \
  'go calc ^TestNegOfNegIsItself$|^TestTable$/^zero$ calc/neg_more_test.go calc/sub_test.go' \
  'go live ^TestVersionIsTwo$ live/version_test.go' \
  'go fresh ^TestFreshPackageReadsTwo$ fresh/fresh_test.go' \
  "go calc ^TestUnicode\$/^a${nbsp}b\$ calc/unicode_test.go" \
  'go calc ^TestExitsInsideItself$ calc/exit_test.go' \
  'go offline ^TestNeedsADownload$ offline/go.mod offline/go.sum offline/offline_test.go' \
  'go apart ^TestApartReadsTwo$ apart/go.mod apart/apart_test.go')" GOMODCACHE="${scratch}/offline-policy-cache"
expect_status 1
expect_lines 19
expect_verdict 1 BUILD-FAILED 'undefined: Mul'
expect_verdict 2 NO-TEST 'skipped'
expect_verdict 3 RED 'TestTable/two_and_two'
expect_verdict 4 GREEN 'TestTable/zero'
# The parent fails before the subtest the regex names starts: no test it names ran.
expect_verdict 5 NO-TEST 'before a test the regex names ran: --- FAIL: TestWithSetup'
# The base's own package does not build: no fault of the line's file, so no BUILD-FAILED.
expect_verdict 6 NO-TEST 'does not build'
expect_verdict 7 RED 'TestWorkInProgress'
# With no build tag, the tagged file is no part of the build, and the base's own test file of calc
# is one the change renames away, which the tool removes: the package is left with no test file.
expect_verdict 8 NO-TEST 'the package has no test files'
# The test prints two failure lines of its own and passes: only its result counts.
expect_verdict 9 GREEN '--- PASS: TestLoggedTranscript'
# An alternative at another depth changes nothing about the parent that ran only to reach new,
expect_verdict 10 NO-TEST 'before a test the regex names ran: --- FAIL: TestWithSetup'
# nor about a parent that passed with no subtest the regex names: go printed no tests to run.
expect_verdict 11 NO-TEST 'no tests to run'
expect_verdict 12 RED 'TestTable/two_and_two'
expect_verdict 13 GREEN
# The base builds no Go file in live (each holds a build tag), nor any in fresh, which it lacks:
# the line's file is the package, and it runs.
expect_verdict 14 RED 'TestVersionIsTwo'
expect_verdict 15 RED 'TestFreshPackageReadsTwo'
# Go rewrites the no-break space to _ in the subtest's name and in the pattern alike: the selected
# subtest ran, and fails at the base.
expect_verdict 16 RED '--- FAIL: TestUnicode/a_b'
# The run ended inside the test the regex names, which started and reported no result.
expect_verdict 17 RED 'TestExitsInsideItself started and did not end'
# The build asks for a module nobody downloaded, and the tool reads no network.
expect_verdict 18 NO-TEST 'GOPROXY=off'
# The base's go.work does not list this module, and the tool reads each module's own go.mod.
expect_verdict 19 RED 'TestApartReadsTwo'
expect_nothing_left

case_name='go: a single unavailable-dependency line inherits the read-only module cache and cannot read all-red'
run_tool "$(list offline-inherited \
  'go offline ^TestNeedsADownload$ offline/go.mod offline/go.sum offline/offline_test.go')"
expect_status 1
expect_lines 1
expect_verdict 1 NO-TEST 'offline_test.go:'
expect_nothing_left

case_name='go: selected-test output that looks like build diagnostics is still a test result'
run_tool "$(list diagnostic-output \
  'go calc ^TestLoggedTranscript$ calc/transcript_test.go' \
  'go calc ^TestFailingLoggedTranscript$ calc/transcript_test.go')"
expect_status 1
expect_lines 2
expect_verdict 1 GREEN '--- PASS: TestLoggedTranscript'
expect_verdict 2 RED '--- FAIL: TestFailingLoggedTranscript'
expect_nothing_left

case_name='go: a test added to a file the change renames reads no red'
run_tool "$(list renamed 'go calc ^TestNegOfZero$ calc/negation_test.go')"
expect_status 1
expect_lines 1
# The base holds calc/neg_test.go, which the change renames away, and it declares TestNeg as the
# line's file does: a list cannot name a path the checkout no longer has, so the tool removes the
# test file the change removes in the line's package. TestNegOfZero passes at the base, and a line
# that proves nothing must say so rather than read red from two declarations of one name.
expect_verdict 1 GREEN 'TestNegOfZero'
expect_nothing_left

# A source file the change renames away stays at the base, as code the line tests. Each line runs
# alone, so that the exit says what its one verdict is.
case_name='bun: a module the change renames away stays at the base'
run_tool "$(list renamed-module 'bun web ^sums\stwice$ web/src/sum.test.ts')"
expect_status 1
expect_lines 1
# The base's sum.ts imports util.ts, which the change renames to format.ts: the test loads, and
# passes, only where the base keeps util.ts.
expect_verdict 1 GREEN '1 pass'
expect_nothing_left

case_name='go: a Go file the change renames away stays at the base'
run_tool "$(list renamed-go 'go shape ^TestAreaOfTwoByThree$ shape/area_test.go')"
expect_status 1
expect_lines 1
# The base's area.go declares Area, which the change renames to rect.go, and the test reads Area.
expect_verdict 1 GREEN 'TestAreaOfTwoByThree'
expect_nothing_left

case_name='go: a Go file the change renames away as it fixes it stays at the base, where the test of the fix fails'
run_tool "$(list renamed-fix 'go scale ^TestDoubleOfTwoIsFour$ scale/double_test.go')"
expect_status 0
expect_lines 1
# The base's quad.go reads Double from scale.go, which the change renames to double.go as it fixes
# Double: the base builds only where it keeps scale.go, and there the test of the fix fails.
expect_verdict 1 RED '--- FAIL: TestDoubleOfTwoIsFour'
expect_nothing_left

case_name='a test file the checkout renames and has not committed declares its test twice, and reads no red'
run_tool "$(list staged \
  'go staged ^TestFirst$ staged/first_test.go' \
  'e2e scripts/e2e/scratch-driver.sh first scripts/e2e/scratch-driver.sh staged/first_e2e_test.go')"
expect_status 1
expect_lines 2
# The tool removes only what the change's commits remove, so the base's one_test.go stays beside
# first_test.go, and both declare TestOne: the reader of go's stream reads that build as no test.
expect_verdict 1 NO-TEST 'the build declares one name twice'
# The base's one_e2e_test.go stays beside first_e2e_test.go, and both declare TestOneE2E: the
# build of the e2e driver reads it as no test.
expect_verdict 2 NO-TEST 'the e2e driver in staged declares one name twice'
expect_nothing_left

case_name='go: the caller GOFLAGS reaches go test'
run_tool "$(list goflags 'go calc ^TestTagged$ calc/tagged_test.go')" GOFLAGS="${GOFLAGS:+$GOFLAGS }-tags=scratchtag"
expect_status 0
expect_lines 1
expect_verdict 1 RED 'TestTagged'
expect_nothing_left

case_name='bun: each verdict of a bun line'
run_tool "$(list bun \
  'bun web total\sof\san\sempty\slist\sis\szero web/src/total.test.ts' \
  'bun web ^total\sof\sone\sand\stwo\sis\sthree$ web/src/total.test.ts' \
  'bun web ^pads\sa\snumber$ web/src/total.test.ts' \
  'bun web ^waits\sfor\sa\sserver$ web/src/total.test.ts' \
  'bun web ^no\ssuch\stest$ web/src/total.test.ts' \
  'bun web ^counts$ web/src/count.test.ts' \
  'bun web ^imports$ web/src/missing.test.ts' \
  'bun web ^passes\sbefore\sa\steardown\sthat\schecks\sthe\sempty\stotal$ web/src/hooks.test.ts' \
  'bun web ^totals\san\sempty\slist\sbeside\sa\schecking\steardown$ web/src/hooks.test.ts' \
  'bun web ^never\sruns\safter\sa\sfailing\ssetup$ web/src/setup.test.ts' \
  'bun web ^counts$|^total\sof\sone\sand\stwo\sis\sthree$ web/src/total.test.ts web/src/count.test.ts')"
expect_status 1
expect_lines 11
# Red only when @scratch/lib resolves to the base's lib, where the total of an empty list is -1.
expect_verdict 1 RED 'total of an empty list is zero'
expect_verdict 2 GREEN
# Green only when pad-local, an installed package of the checkout, resolves at the base.
expect_verdict 3 GREEN
expect_verdict 4 NO-TEST
expect_verdict 5 NO-TEST 'matched 0 tests'
expect_verdict 6 BUILD-FAILED "Export named 'count' not found"
# A package nobody installed is no fault of the test's code at the base.
expect_verdict 7 NO-TEST 'not-installed-anywhere'
# A teardown asserts the postcondition that the base breaks, after the named test passed (the
# checkout passes it, above): the failure is the test's, so RED, never GREEN or BUILD-FAILED. A setup
# that fails is a failure of the file's tests too.
expect_verdict 8 RED 'a hook failed, which bun counts as a failed test named (unnamed): error: expect(received).toBe(expected)'
expect_verdict 9 RED 'totals an empty list beside a checking teardown'
expect_verdict 10 RED 'a hook failed, which bun counts as a failed test named (unnamed): error: the setup fails'
# Each file runs on its own, and the line reads the more red of the two.
expect_verdict 11 BUILD-FAILED "web/src/count.test.ts: the file does not load at the base"
expect_nothing_left

case_name='cmd: each verdict of a cmd line'
run_tool "$(list cmd \
  'cmd . version-check scripts/version-check.sh -- bash scripts/version-check.sh' \
  'cmd . version-file-exists -- test -f version.txt' \
  'cmd . no-command -- no-such-command-anywhere version.txt' \
  'cmd . unlisted-script -- bash scripts/version-check.sh' \
  'cmd web in-its-directory web/src/count.test.ts -- test -f src/count.test.ts' \
  'cmd fresh no-directory-at-base -- true' \
  'cmd . own-tmpdir scripts/tmp-check.sh -- bash scripts/tmp-check.sh' \
  'cmd . a-command-string -- bash -c true' \
  'cmd . bad-interpreter -- ./bin/bad-interpreter' \
  'cmd . exits-127 -- ./bin/exits-127' \
  'cmd . no-permission -- ./bin/pass-on-path.sh' \
  'cmd . new-tool bin/new-tool -- ./bin/new-tool')"
expect_status 1
expect_lines 12
# Red only when the script reads the base's version.txt, which holds 1; the checkout's holds 2.
expect_verdict 1 RED 'exit 4 from bash scripts/version-check.sh: reading version.txt | version.txt holds 1 | want 2'
expect_verdict 2 GREEN 'exit 0 from test -f version.txt'
# The exec itself returned: nothing of the command ran, and the command is no file of the line.
expect_verdict 3 NO-TEST 'the command never started, and it is no file of the line'
[[ $output == *'the exec of no-such-command-anywhere failed:'* ]] || fail 'expected line 3 to quote why the exec failed'
# The script is the change's, and only a line that lists it copies it to the base. Bash started and
# found no script, so the run is bash's own, a RED: a line that proves nothing of the change, which
# is why a cmd line lists each script of the change its command runs.
expect_verdict 4 RED 'exit 127 from bash scripts/version-check.sh: bash: scripts/version-check.sh: No such file or directory'
expect_verdict 5 GREEN 'exit 0 from test -f src/count.test.ts'
# fresh is the change's directory, and the line copies nothing into it: the launcher cannot enter
# it, and `true` tells the base from nothing.
expect_verdict 6 NO-TEST 'so nothing of the base ran: could not enter '
[[ $output == *'fresh: no such file or directory'* ]] || fail 'expected line 6 to quote why the directory could not be entered'
expect_verdict 7 GREEN "TMPDIR is the line's own, and empty"
expect_verdict 8 GREEN 'exit 0 from bash -c true'
# The file is the base's, there and executable, and the exec of it fails, since its interpreter is
# not there: the base's own program, no file of the line.
expect_verdict 9 NO-TEST 'the command never started, and it is no file of the line'
[[ $output == *'fork/exec ./bin/bad-interpreter: no such file or directory'* ]] || fail 'expected line 9 to quote why the exec failed'
# It started and exited 127 itself, the status of a command that cannot start: its own run, a RED.
expect_verdict 10 RED 'exit 127 from ./bin/exits-127: about to exit 127'
expect_verdict 11 NO-TEST 'fork/exec ./bin/pass-on-path.sh: permission denied'
# The command is a file the line copies in, so its failure to start is the line's own.
expect_verdict 12 BUILD-FAILED 'the command, a file of the line, never started'
[[ $output == *'fork/exec ./bin/new-tool: no such file or directory'* ]] ||
  fail 'expected line 12 to quote why the exec of the line'"'"'s own file failed'
expect_nothing_left

case_name='cmd: a script bash finds on PATH runs at the base'
# PATH holds bin, relative to the line's directory, the top of the worktree; bash, given a script
# name with no slash that is no file of that directory, searches PATH for it.
run_tool "$(list path \
  'cmd . path-script -- bash pass-on-path.sh' \
  'cmd . path-executable -- pass-executable')" PATH="bin:${PATH}"
expect_status 1
expect_lines 2
expect_verdict 1 GREEN 'exit 0 from bash pass-on-path.sh: pass-on-path ran'
expect_verdict 2 GREEN 'exit 0 from pass-executable: pass-executable ran'
expect_nothing_left

# Compare with a direct run as well as literal verdicts: the launcher must not add execfail,
# remove the caller's execfail, or add its own errexit, nounset and pipefail to a measured bash.
for bashopts in extquote execfail:extquote; do
  case_name="cmd: exported BASHOPTS=$bashopts preserves a failed exec and the caller's options"
  set +e
  (cd "$repo" && env BASHOPTS="$bashopts" bash bin/exec-then-continue.sh) >"${scratch}/direct" 2>&1
  direct_status=$?
  set -e
  echo "-- direct BASHOPTS=$bashopts (exit $direct_status)"
  cat "${scratch}/direct"
  if [[ $bashopts == extquote ]]; then
    [[ $direct_status == 127 ]] || fail "expected the direct exec failure to exit 127, got $direct_status"
    expected_verdict=RED
  else
    [[ $direct_status == 0 ]] || fail "expected the caller's execfail to continue, got $direct_status"
    expected_verdict=GREEN
  fi
  direct_options="$(cd "$repo" && env BASHOPTS="$bashopts" bash bin/shell-options.sh)"
  run_tool "$(list bashopts \
    'cmd . exec-then-continue -- bash bin/exec-then-continue.sh' \
    'cmd . shell-options -- bash bin/shell-options.sh')" BASHOPTS="$bashopts"
  expect_status 1
  expect_lines 2
  expect_verdict 1 "$expected_verdict" "exit $direct_status from bash bin/exec-then-continue.sh"
  expect_verdict 2 GREEN "${direct_options//$'\n'/ | }"
  expect_nothing_left
done

case_name='cmd: exported errexit distinguishes a failed start from the command exiting 127'
direct_options="$(cd "$repo" && env SHELLOPTS=errexit bash bin/shell-options.sh)"
run_tool "$(list errexit \
  'cmd . bad-interpreter -- ./bin/bad-interpreter' \
  'cmd . exits-127 -- ./bin/exits-127' \
  'cmd . shell-options -- bash bin/shell-options.sh')" SHELLOPTS=errexit
expect_status 1
expect_lines 3
expect_verdict 1 NO-TEST 'the command never started'
expect_verdict 2 RED 'exit 127 from ./bin/exits-127: about to exit 127'
expect_verdict 3 GREEN "${direct_options//$'\n'/ | }"
expect_nothing_left

case_name='cmd: a non-shell command sees the base directory in PWD and the launch directory in OLDPWD'
directory_base="${scratch}/directory-base"
scratch_git worktree add --detach --quiet "$directory_base" "$base_commit"
for directory in . web; do
  set +e
  (cd "$repo" && export OLDPWD=not-the-launch-directory && cd "${directory_base}/${directory}" &&
    python3 "${directory_base}/bin/check-directory.py" "$repo") >"${scratch}/direct" 2>&1
  direct_status=$?
  set -e
  echo "-- direct non-shell directory check in $directory (exit $direct_status)"
  cat "${scratch}/direct"
  [[ $direct_status == 0 ]] || fail "expected the direct non-shell directory check to pass, got $direct_status"
done
scratch_git worktree remove --force "$directory_base"
run_tool "$(list directory-environment \
  "cmd . directory-environment -- python3 bin/check-directory.py $repo" \
  "cmd web nested-directory-environment -- python3 ../bin/check-directory.py $repo")" OLDPWD=not-the-launch-directory
expect_status 1
expect_lines 2
expect_verdict 1 GREEN 'PWD matches the working directory; OLDPWD matches the launch directory'
expect_verdict 2 GREEN 'PWD matches the working directory; OLDPWD matches the launch directory'
expect_nothing_left

case_name='e2e: each verdict of an e2e line'
run_tool "$(list e2e \
  'e2e scripts/e2e/scratch-cases.sh version-is-two scripts/e2e/scratch-cases.sh' \
  'e2e scripts/e2e/scratch-cases.sh version-file-exists scripts/e2e/scratch-cases.sh' \
  'e2e scripts/e2e/scratch-cases.sh no-such-case scripts/e2e/scratch-cases.sh' \
  'e2e scripts/e2e/scratch-cases.sh version-file-exists,version-is-two scripts/e2e/scratch-cases.sh' \
  'e2e scripts/e2e/scratch-cases.sh skips scripts/e2e/scratch-cases.sh' \
  'e2e scripts/e2e/scratch-cases.sh start-only scripts/e2e/scratch-cases.sh' \
  'e2e scripts/e2e/scratch-cases.sh dies scripts/e2e/scratch-cases.sh' \
  'e2e scripts/e2e/scratch-cases.sh version-file-exists,skips scripts/e2e/scratch-cases.sh')"
expect_status 1
expect_lines 8
# Red only when the script reads the base's version.txt, which holds 1; the checkout's holds 2.
expect_verdict 1 RED 'FAIL version-is-two: version.txt holds 1'
expect_verdict 2 GREEN 'ok version-file-exists'
expect_verdict 3 NO-TEST 'no line == <case>'
expect_verdict 4 RED 'version.txt holds 1'
# A case that started and printed no ok, in a run that exits 0, has no result to read.
expect_verdict 5 NO-TEST 'skips started and printed no ok'
expect_verdict 6 NO-TEST 'start-only started and printed no ok'
expect_verdict 7 RED 'exit 3 after == dies'
expect_verdict 8 NO-TEST 'skips started and printed no ok'
expect_nothing_left

case_name='e2e: the driver of the line'"'"'s Go files, built at the base before and after the copy'
run_tool "$(list e2e-driver \
  'e2e scripts/e2e/scratch-driver.sh fresh scripts/e2e/scratch-driver.sh e2edriver/fresh_e2e_test.go' \
  'e2e scripts/e2e/scratch-driver.sh broken scripts/e2e/scratch-driver.sh e2ebroken/more_e2e_test.go' \
  'e2e scripts/e2e/scratch-driver.sh ready scripts/e2e/scratch-driver.sh e2edriver/ready_e2e_test.go')"
expect_status 1
expect_lines 3
# The base's own driver builds, and with the line's file it does not: the file reads Fresh, which
# the base lacks. That is the test's failure, read before the script runs, and the line names it.
expect_verdict 1 BUILD-FAILED 'what the base lacks: Fresh'
# The base's own driver does not build without the line's file, so no build failure after the copy
# would be the file's.
expect_verdict 2 NO-TEST 'does not build in e2ebroken with -tags e2e'
# A driver that builds after the copy runs the script, and the case decides.
expect_verdict 3 GREEN 'ok ready'
expect_nothing_left

# No GOMODCACHE argument is supplied for the inherited row. Bazel makes that shared cache
# read-only. Only the other offline-policy fixture gets an empty private writable cache.
for cache_kind in inherited private; do
  case_name="e2e: an unavailable post-copy driver with the $cache_kind module cache never starts the script"
  cache_environment=()
  if [[ $cache_kind == private ]]; then
    mkdir -- "${scratch}/offline-driver-cache"
    cache_environment+=("GOMODCACHE=${scratch}/offline-driver-cache")
  fi
  driver_mark="${scratch}/unavailable-driver-${cache_kind}.mark"
  run_tool "$(list "e2e-unavailable-${cache_kind}" \
    'e2e scripts/e2e/scratch-driver.sh needs-download scripts/e2e/scratch-driver.sh e2eoffline/go.mod e2eoffline/go.sum e2eoffline/needs_download_e2e_test.go')" \
    "RED_AT_BASE_TEST_MARK=$driver_mark" "${cache_environment[@]}"
  expect_status 1
  expect_lines 1
  # The base has no needs_download_e2e_test.go. Quoting that file proves this is the post-copy
  # refusal, not an older pre-copy failure. The script records its start before building anything.
  expect_verdict 1 NO-TEST 'needs_download_e2e_test.go:'
  [[ ! -e $driver_mark ]] || fail 'the script started despite an unavailable driver'
  expect_nothing_left
done

case_name='a list of red lines, a BUILD-FAILED among them, exits 0; comments and blank lines are passed over'
run_tool "$(list red \
  '# The tests of the change, each red at the base.' \
  'go calc ^TestAddOfTwoAndTwoIsFour$ calc/add_test.go' \
  '' \
  'go calc ^TestMulOfTwoAndThree$ calc/mul_test.go' \
  'bun web total\sof\san\sempty\slist web/src/total.test.ts' \
  'bun web ^counts$ web/src/count.test.ts' \
  'e2e scripts/e2e/scratch-cases.sh version-is-two scripts/e2e/scratch-cases.sh')"
expect_status 0
expect_lines 5
expect_verdict 2 RED
expect_verdict 4 BUILD-FAILED
expect_verdict 5 RED
expect_verdict 6 BUILD-FAILED
expect_verdict 7 RED
expect_nothing_left

case_name='a TERM while a test runs leaves nothing behind'
term_list="$(list term 'e2e scripts/e2e/scratch-cases.sh waits scripts/e2e/scratch-cases.sh')"
(cd "$repo" && exec env TMPDIR="$tool_tmp" RED_AT_BASE_TEST_MARK="${scratch}/mark" \
  bash "$tool" --base "$base_commit" --list "$term_list" >"${scratch}/out" 2>"${scratch}/err") &
background_pid=$!
for _ in $(seq 1 300); do
  [[ -e ${scratch}/mark ]] && break
  sleep 0.1
done
[[ -e ${scratch}/mark ]] || fail 'the case that waits never started'
kill -TERM "$background_pid" 2>/dev/null || fail 'the run had ended before the TERM'
set +e
wait "$background_pid"
status=$?
set -e
background_pid=''
output="$(<"${scratch}/out")"
show
expect_status 143
expect_lines 0
expect_nothing_left

case_name='a file named through a symlink of the base that leads out of the worktree is refused, after the line before it has printed'
run_tool "$(list symlink \
  'go calc ^TestAddOfTwoAndTwoIsFour$ calc/add_test.go' \
  'go escape ^TestEscape$ escape/escape_test.go')"
# escape is a symlink of the base to a directory beside the checkout, so escape/escape_test.go is
# a file of the checkout and no file of the worktree: the copy is refused, mid-run, after the line
# before it has read its verdict.
expect_status 2
expect_lines 1
expect_verdict 1 RED 'TestAddOfTwoAndTwoIsFour'
grep -q 'leads out of the worktree of the base' "${scratch}/err" ||
  fail 'expected stderr to say the path leads out of the worktree of the base'
expect_nothing_left

# A refusal comes before any test runs, so it prints no line on stdout.
refused() {
  case_name=$1
  shift
  run_tool "$@"
  expect_status 2
  expect_lines 0
  [[ -s ${scratch}/err ]] || fail 'expected a reason on stderr'
}

refused 'a list that holds no line proves nothing, and exits 2' "$(list empty '# nothing but a comment' '')"
grep -q 'holds no line' "${scratch}/err" || fail 'expected stderr to say the list holds no line'
refused 'a file the checkout does not have exits 2' \
  "$(list nofile 'go calc ^TestAddOfTwoAndTwoIsFour$ calc/add_test.go' 'go calc ^TestX$ calc/absent_test.go')"
grep -q 'calc/absent_test.go' "${scratch}/err" || fail 'expected stderr to name the absent file'
refused 'a kind the tool does not have exits 2' "$(list kind 'rust calc ^TestX$ calc/add_test.go')"
refused 'a path out of the checkout exits 2' "$(list parent 'go calc ^TestX$ ../outside_test.go')"
refused 'a line of fewer than four fields exits 2' "$(list short 'go calc ^TestX$')"
refused 'a bun line with no test file under its directory exits 2' "$(list nobuntest 'bun web ^x$ lib/index.ts')"
refused 'an e2e line whose script is no .sh file of the checkout exits 2' \
  "$(list noscript 'e2e scripts/e2e/absent.sh some-case scripts/e2e/scratch-cases.sh')"
refused 'a cmd line with no field -- exits 2' "$(list nodashes 'cmd . no-dashes version.txt true')"
grep -q 'has no field --' "${scratch}/err" || fail 'expected stderr to say the line has no field --'
refused 'a cmd line with nothing after -- exits 2' "$(list nocommand 'cmd . no-command version.txt --')"
grep -q 'names no command' "${scratch}/err" || fail 'expected stderr to say the line names no command'

case_name='a base that names no commit exits 2'
set +e
(cd "$repo" && env TMPDIR="$tool_tmp" bash "$tool" --base no-such-ref --list "$(list one 'go calc ^TestX$ calc/add_test.go')" \
  >"${scratch}/out" 2>"${scratch}/err")
status=$?
set -e
output="$(<"${scratch}/out")"
show
expect_status 2
expect_lines 0

case_name='no arguments print the usage and exit 2'
set +e
(cd "$repo" && bash "$tool" >"${scratch}/out" 2>"${scratch}/err")
status=$?
set -e
output="$(<"${scratch}/out")"
show
expect_status 2
grep -q 'usage: ' "${scratch}/err" || fail 'expected the usage on stderr'

case_name='after every case'
expect_nothing_left

# Last, after the checkout's own snapshot is read for the last time: this case writes a directory
# in the checkout to give the tool a TMPDIR inside it, which the snapshot would otherwise read as
# a change the tool left behind.
case_name='a TMPDIR inside the checkout is refused before any test runs'
inside_tmp="${repo}/tmp-inside-the-checkout"
mkdir -p "$inside_tmp"
run_tool "$(list inside 'go calc ^TestAddOfTwoAndTwoIsFour$ calc/add_test.go')" TMPDIR="$inside_tmp"
expect_status 2
expect_lines 0
grep -q 'is inside the checkout, and the tool writes nothing there' "${scratch}/err" ||
  fail 'expected stderr to say TMPDIR is inside the checkout'
[[ -z "$(ls -A "$inside_tmp")" ]] || fail "the tool left $(ls -A "$inside_tmp") in the TMPDIR it refused"
rm -rf -- "$inside_tmp"

if ((failures > 0)); then
  echo "red-at-base.test.sh: ${failures} expectation(s) failed" >&2
  exit 1
fi
echo 'red-at-base.test.sh: every case passed'
