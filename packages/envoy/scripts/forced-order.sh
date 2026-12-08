#!/usr/bin/env bash
# packages/envoy/scripts/forced-order.sh [-C <module dir>] [-server 2.15.1|2.15.3|2.10.29] [-drop <hold point>]... [-tags <tags>] [-run <regexp>] [-build-only] <package>...
#
# Runs the forced-order tests of each package on the hooked nats-server: every test named
# TestForcedOrder…, built with -tags odatrace and -race, against a nats-server whose own code
# carries the hold points internal/testnats/hooks.go drives. The hooks are no fork: the script
# copies nats-server's module at that version out of the module cache, applies
# packages/envoy/internal/testnats/testdata/hooked/v<server>/server.patch to the copy, adds the
# shared testdata/hooked/zz_measure.go and that version's zz_measure_write.go to its server
# package, and builds the tests against the copy through
# a replace directive (go refuses an -overlay of a file in the module cache). A module of the
# workspace (go.work) builds in a copy of the workspace file, with absolute `use` paths and the
# replace added, so every other module version is the one CI's own build of it links, except
# where the hooked version requires a later one: 2.10.29 adds go.uber.org/automaxprocs, and 2.15.3
# raises github.com/antithesishq/antithesis-sdk-go, github.com/klauspost/compress,
# github.com/nats-io/jwt/v2 and github.com/nats-io/nkeys to the releases its go.mod requires;
# neither changes any other version. A workspace that does not use the module, or that holds a
# replace, is refused, since the build would then link other module versions than CI's, and so is
# a module whose go.mod replaces nats-server, whose hooked copy would take the replacement's place.
# A module with no workspace builds on a copy of its go.mod with the replace added (go test
# -modfile, which go refuses in a workspace).
# The script reads go's JSON (go work edit -json, go list -m -json, go mod download -json) with jq. Nothing else of
# nats-server changes, and no
# build without this script sees a hook.
#
#   -C <module dir>  the Go module to test, as `go -C` takes it (relative to the caller's
#                    directory); packages/envoy by default. The packages are relative to it.
#   -server <v>      the nats-server the tests link; by default the version the build links
#                    (2.15.1 today, the VM hub's), and 2.15.3, the clustered hub's, and
#                    2.10.29 are the other hooked versions. A version testdata/hooked
#                    has no directory for is refused, so a module that moves to a new
#                    nats-server fails here until its hooks are ported, and so is an empty one,
#                    so a step written `-server "$V"` with V unset does not test the default.
#   -drop <point>    removes the hook calls naming that point, exactly, from the patched copy
#                    before the build, so the point is never reached: the control that a test
#                    holding there fails without it. A name no hook call of that version's hooks
#                    passes is refused before the build, so a mistyped point cannot "fail" a test
#                    on a compile error instead. Repeatable.
#   -tags <tags>     build tags, comma-separated, added to odatrace: natslive for the rows behind
#                    //go:build natslive, natsv2_10_29 for the rows only v2.10.29 runs.
#   -run <regexp>    the tests to run in place of every TestForcedOrder…, as go test -run takes
#                    them: the mode that runs a package's tests of another release in the test
#                    process (the natslive rows of 2.15.3 and 2.10.29). The list step checks each
#                    package for a top-level part of any alternative. A pass or fail counts only
#                    when the test's full name completes a selected path, not when it merely
#                    matches an ancestor needed to discover a selected child. A passing parent
#                    with no child matched, or with every selected child skipped, runs none.
#   -build-only      runs every step up to and including go test -list, which compiles each test
#                    binary, and stops before the run: the mode forced-order-inputs.sh writes the
#                    module lists with and the offline row proves them with.
#
# It fails, naming the package, when a package it is given declares no TestForcedOrder test (no
# test the -run selection names), or runs none (every one it declares skipped, or, for a selection
# of subtests, no subtest it selects passed or failed), so a step that names a package whose tests
# were renamed, moved or skipped goes red rather than green with nothing held; such a package's
# `ok` line is printed as a FAIL line. GO_TEST_TIMEOUT replaces go
# test's 10-minute -timeout, which the CI jobs that run this script count in their time budgets.
# The copies of go.mod and go.sum, or of go.work and go.work.sum, take the checksums of the hooked
# version's committed go.sum (testdata/hooked/v<server>/go.sum, which forced-order-inputs.sh
# writes) and may gain more; the repository's own files are never written.
# scripts/forced-order.test.sh holds it to these refusals.
#
# Where its modules come from: FORCED_ORDER_MODULE_TREE names a module proxy's tree (a path, or
# a path under TEST_SRCDIR, the runfiles of a Bazel target, @go_proxy_tree), and every go command
# of the script then reads modules from that tree or the module cache and nowhere else
# (GOPROXY=file://<tree>,off). Without it the go commands take the environment's GOPROXY.
# FORCED_ORDER_SUMS_OUT=<file> appends to <file>, as the script exits, the checksum lines its
# copy's go.work.sum (or go.sum) gained over the repository's, and the two lines of nats-server's
# own source (its zip and its go.mod), which forced-order-inputs.sh writes the committed go.sum
# from. FORCED_ORDER_HOOKED names a copy of testdata/hooked to read in its place, which the offline
# row's negative controls edit. Each test binary it runs prints the version its NATS server
# reports (internal/testnats, TESTNATS_PRINT_VERSION).
# The log shows Go's verbose output. The script keeps stdout from go test -json in
# $RUNNER_TEMP/go-test-events/forced-order-*.jsonl for the job's artifact, or in its temporary
# directory, removed on exit.
set -euo pipefail

here="$(cd "$(dirname "$0")" && pwd)"
envoy="$(dirname "$here")"
hooked="${FORCED_ORDER_HOOKED:-$envoy/internal/testnats/testdata/hooked}"
nats_server='github.com/nats-io/nats-server/v2'

die() {
  echo "forced-order.sh: $*" >&2
  exit 1
}

usage() {
  echo "usage: forced-order.sh [-C <module dir>] [-server 2.15.1|2.15.3|2.10.29] [-drop <hold point>]... [-tags <tags>] [-run <regexp>] [-build-only] <package>..." >&2
  exit 2
}

module="$envoy"
server=""
drops=()
tags=""
run=""
build_only=""
while [ $# -gt 0 ]; do
  case "$1" in
    -C)
      [ $# -ge 2 ] || usage
      [ -n "$2" ] || die "-C '' names no module directory"
      module="$(cd "$2" && pwd)" || die "no module directory $2"
      shift 2
      ;;
    -server)
      [ $# -ge 2 ] || usage
      [ -n "$2" ] || die "-server '' names no version: give 2.15.1, 2.15.3 or 2.10.29, or leave -server out for the version the build links"
      server="$2"
      shift 2
      ;;
    -drop)
      [ $# -ge 2 ] || usage
      drops+=("$2")
      shift 2
      ;;
    -tags)
      [ $# -ge 2 ] || usage
      [ -n "$2" ] || die "-tags '' names no tag"
      tags="$2"
      shift 2
      ;;
    -run)
      [ $# -ge 2 ] || usage
      [ -n "$2" ] || die "-run '' names no test: it would run every test of the package"
      run="$2"
      shift 2
      ;;
    -build-only)
      build_only=1
      shift
      ;;
    -h | --help) usage ;;
    -*)
      echo "forced-order.sh: unknown flag $1" >&2
      usage
      ;;
    *) break ;;
  esac
done
[ $# -ge 1 ] || usage
command -v patch >/dev/null || die "patch(1) is not installed, and the hooks are a patch"
command -v jq >/dev/null || die "jq is not installed, and the script reads go's JSON with it"

# The tests a run takes, and how the list and run steps name them: every TestForcedOrder… by
# default, the -run selection otherwise. The selection matcher below checks full selected paths,
# not partial-match ancestors, using Go's own regexp engine and testing's slash/alternative rules.
if [ -n "$run" ]; then
  selection="$run"
  list_line='^(Test|Fuzz|Example|Benchmark)'
  ran_pattern=
  named="test matching -run $run"
else
  selection='^TestForcedOrder'
  listed_pattern="$selection"
  list_line='^TestForcedOrder'
  ran_pattern='^TestForcedOrder[^/]*$'
  named="TestForcedOrder test"
fi

# The module tree every go command reads modules from, where FORCED_ORDER_MODULE_TREE names one: a
# directory, or a file at its root (a Bazel target names a file of @go_proxy_tree by its runfiles
# path, under TEST_SRCDIR).
if [ -n "${FORCED_ORDER_MODULE_TREE:-}" ]; then
  tree="$FORCED_ORDER_MODULE_TREE"
  case "$tree" in
    /*) ;;
    *) [ -z "${TEST_SRCDIR:-}" ] || tree="$TEST_SRCDIR/$tree" ;;
  esac
  [ ! -f "$tree" ] || tree="$(dirname "$tree")"
  [ -d "$tree" ] || die "FORCED_ORDER_MODULE_TREE names no module tree: $FORCED_ORDER_MODULE_TREE"
  GOPROXY="file://$(cd "$tree" && pwd),off"
  export GOPROXY
fi

cd "$module"
[ -f go.mod ] || die "$module holds no go.mod"
work="$(mktemp -d)"
# The repository's checksum file the copy started from ("" for none) and the copy's
# (FORCED_ORDER_SUMS_OUT), set once the copy is made.
sums_from=""
sums_copy=""
# record_sums appends to FORCED_ORDER_SUMS_OUT the lines the copy's checksum file holds that the
# repository's does not, and nats-server's own two lines from the source step's go mod download
# -json, which no go.sum records: a go mod download of a module the main module does not require
# writes none.
record_sums() {
  [ -n "${FORCED_ORDER_SUMS_OUT:-}" ] && [ -n "$sums_copy" ] && [ -f "$sums_copy" ] || return 0
  local from=/dev/null
  [ -z "$sums_from" ] || [ ! -f "$sums_from" ] || from="$sums_from"
  {
    comm -13 <(LC_ALL=C sort -u "$from") <(LC_ALL=C sort -u "$sums_copy")
    if [ -s "$work/download.json" ]; then
      jq -r --arg module "$nats_server" 'select(.Sum != null and .GoModSum != null) | "\($module) \(.Version) \(.Sum)", "\($module) \(.Version)/go.mod \(.GoModSum)"' "$work/download.json"
    fi
  } >>"$FORCED_ORDER_SUMS_OUT"
}
trap 'status=$?; record_sums || { echo "forced-order.sh: could not append the checksums to $FORCED_ORDER_SUMS_OUT" >&2; status=1; }; rm -rf "$work"; exit "$status"' EXIT

# -run can select alternatives of different depths, so neither a minimum nor a maximum depth
# establishes that an emitted passing test completes a selected path. This standard-library-only
# helper splits the filter as testing.splitRegexp does and matches each component with Go's regexp
# engine, not jq's different regexp dialect. It marks the streamed events after tee, leaving the
# captured bytes untouched; jq still renders output and refuses packages that ran no selected
# work. Build it only for -run, in the existing scratch directory, with no module dependency.
if [ -n "$run" ]; then
  cat > "$work/selection.go" <<'GO'
package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"regexp"
	"strconv"
	"strings"
	"unicode"
)

// paths follows testing.splitRegexp: only unescaped separators outside character classes and
// parentheses split a path or start an alternative.
func paths(pattern string) [][]string {
	result := [][]string{nil}
	start, brackets, parens := 0, 0, 0
	for i := 0; i < len(pattern); i++ {
		switch pattern[i] {
		case '\\':
			i++
		case '[':
			brackets++
		case ']':
			if brackets > 0 {
				brackets--
			}
		case '(':
			if brackets == 0 {
				parens++
			}
		case ')':
			if brackets == 0 {
				parens--
			}
		case '/', '|':
			if brackets == 0 && parens == 0 {
				result[len(result)-1] = append(result[len(result)-1], pattern[start:i])
				start = i + 1
				if pattern[i] == '|' {
					result = append(result, nil)
				}
			}
		}
	}
	result[len(result)-1] = append(result[len(result)-1], pattern[start:])
	return result
}

// rewrite is testing.rewrite's pattern normalization: whitespace becomes _, and non-printable
// runes become their quoted Go spelling. Test names in the events are already normalized by Go.
func rewrite(pattern string) string {
	var out strings.Builder
	out.Grow(len(pattern))
	for _, r := range pattern {
		switch {
		case unicode.IsSpace(r):
			out.WriteByte('_')
		case !strconv.IsPrint(r):
			quoted := strconv.QuoteRune(r)
			out.WriteString(quoted[1 : len(quoted)-1])
		default:
			out.WriteRune(r)
		}
	}
	return out.String()
}

func run() error {
	selected := paths(os.Args[2])
	if os.Args[1] == "list" {
		top := make([]string, len(selected))
		for i, path := range selected {
			top[i] = "(" + rewrite(path[0]) + ")"
		}
		_, err := fmt.Println(strings.Join(top, "|"))
		return err
	}
	compiled := make([][]*regexp.Regexp, len(selected))
	for i, path := range selected {
		compiled[i] = make([]*regexp.Regexp, len(path))
		for j, component := range path {
			match, err := regexp.Compile(rewrite(component))
			if err != nil {
				return err
			}
			compiled[i][j] = match
		}
	}
	completed := func(name string) bool {
		if name == "" {
			return false
		}
		parts := strings.Split(name, "/")
		for _, path := range compiled {
			if len(parts) < len(path) {
				continue
			}
			matches := true
			for i, component := range path {
				if !component.MatchString(parts[i]) {
					matches = false
					break
				}
			}
			if matches {
				return true
			}
		}
		return false
	}
	reader := bufio.NewReader(os.Stdin)
	for {
		line, readErr := reader.ReadBytes('\n')
		if len(line) != 0 {
			var event *struct {
				Action string
				Test   string
			}
			var err error
			if json.Unmarshal(line, &event) != nil || event == nil || (event.Action != "pass" && event.Action != "fail") {
				_, err = os.Stdout.Write(line)
			} else {
				// Preserve every original field. Only this private mark is added to the stream
				// jq reads, never to the events file, and each event is emitted immediately.
				_, err = fmt.Fprintf(os.Stdout, "{\"_forced_order_selected\":%t,%s\n", completed(event.Test), bytes.TrimSpace(line)[1:])
			}
			if err != nil {
				return err
			}
		}
		if readErr == io.EOF {
			return nil
		}
		if readErr != nil {
			return readErr
		}
	}
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintf(os.Stderr, "forced-order.sh: selection matcher: %v\n", err)
		os.Exit(1)
	}
}
GO
  GOWORK=off go build -o "$work/selection" "$work/selection.go" ||
    die "could not build the selection matcher"
  listed_pattern=$("$work/selection" list "$run")
fi

mark_selected_tests() {
  if [ -n "$run" ]; then
    "$work/selection" events "$run"
  else
    cat
  fi
}

# The workspace and its `use` paths, decoded from go's own JSON and made absolute. A module under
# a workspace that does not use it, or a workspace that replaces a module with a directory (whose
# relative path would mean something else in the copy), is refused: either would build with other
# module versions than CI's build of the module. A replace with a module version (the root
# go.work's gorilla/websocket hold) names the same module wherever the copy is, so it is copied.
workspace="$(go env GOWORK)"
uses=()
in_workspace=""
if [ -n "$workspace" ] && [ "$workspace" != off ]; then
  workspace_dir="$(dirname "$workspace")"
  go work edit -json "$workspace" >"$work/workspace.json" || die "go work edit -json could not read $workspace"
  jq -j '.Use[].DiskPath + "\u0000"' "$work/workspace.json" >"$work/uses" ||
    die "jq could not read the use paths of $workspace"
  while IFS= read -r -d '' use; do
    uses+=("$use")
    [ "$(cd "$workspace_dir" && cd "$use" && pwd)" != "$module" ] || in_workspace=1
  done <"$work/uses"
  [ -n "$in_workspace" ] || die "$workspace names no use path that is $module"
  path_replaces="$(jq '[(.Replace // [])[] | select(.New.Version == null)] | length' "$work/workspace.json")" ||
    die "jq could not read the replaces of $workspace"
  [ "$path_replaces" = 0 ] ||
    die "$workspace replaces $path_replaces module(s) with a directory, which the copy of it cannot carry"
fi

# The copy every go command of this script reads and may write in place of the repository's own
# files: a copy of the workspace file with absolute use paths, or of the module's go.mod and
# go.sum. Even reading the linked version can record checksums (a go.mod moved to a version whose
# checksums go.work.sum lacks), so that read goes to the copy too. Those go commands (go_cmd), the
# tests' builds and runs among them, run without TEST_TARGET: under a harness target it names that
# target, whose package is packages/envoy/scripts, and a test binary go test starts in its own
# package's directory would take that package for its own (testcheckout.Find, where cmdtest's
# builds start) and build there, where no Go file is. Without it the binary takes its working
# directory for its package, as under a plain go test. TEST_SRCDIR, TEST_WORKSPACE, TEST_TMPDIR,
# TEST_UNDECLARED_OUTPUTS_DIR and the services' URLs reach the tests unchanged.
if [ -n "$in_workspace" ]; then
  cp "$workspace" "$work/go.work"
  [ ! -f "$workspace.sum" ] || cp "$workspace.sum" "$work/go.work.sum"
  sums_from="$workspace.sum"
  sums_copy="$work/go.work.sum"
  for use in "${uses[@]}"; do
    go work edit -dropuse="$use" -use="$(cd "$workspace_dir" && cd "$use" && pwd)" "$work/go.work"
  done
  go_cmd=(env -u TEST_TARGET "GOWORK=$work/go.work" go)
  modflags=()
  build="a copy of $workspace"
else
  cp go.mod "$work/go.mod"
  [ ! -f go.sum ] || cp go.sum "$work/go.sum"
  sums_from="$module/go.sum"
  sums_copy="$work/go.sum"
  go_cmd=(env -u TEST_TARGET GOWORK=off "GOFLAGS=${GOFLAGS:+$GOFLAGS }-mod=mod" go)
  modflags=(-modfile="$work/go.mod")
  build="a copy of $module/go.mod, with no workspace"
fi
touch "$sums_copy"
flags=(${modflags[@]+"${modflags[@]}"} -tags "odatrace${tags:+,$tags}" -race)
# The checksums the hooked build needs beyond the repository's: the modules a hooked version raises
# or adds, and nats-server's own, which forced-order-inputs.sh writes into
# testdata/hooked/v<version>/go.sum from a run of this script. add_sums adds a version's file to
# the copy's checksums once. The first go command below reads the linked version's go.mod, so the
# file of the version -server names, or else of the version the module's go.mod requires, goes in
# before it: a module with no go.sum of its own (the summary case of forced-order.test.sh) reads it
# with no checksum database.
added_sums=" "
add_sums() {
  [ -n "$1" ] && [[ $added_sums != *" $1 "* ]] || return 0
  added_sums+="$1 "
  [ ! -f "$hooked/v$1/go.sum" ] || cat "$hooked/v$1/go.sum" >>"$sums_copy"
}
required="$(go mod edit -json go.mod | jq -r --arg module "$nats_server" '(.Require // [])[] | select(.Path == $module) | .Version')" ||
  die "go mod edit -json could not read $module/go.mod"
add_sums "${server:-${required#v}}"
# The version the build requires, and the module that replaces it, if any: for a replaced module
# go list's .Version is the requirement, not what the build links, and the hooked copy's replace
# below would take the replacement's place, so a module that replaces nats-server is refused.
listed="$("${go_cmd[@]}" list ${modflags[@]+"${modflags[@]}"} -m \
  -f '{{.Version}}{{with .Replace}} {{.Path}}{{with .Version}}@{{.}}{{end}}{{end}}' "$nats_server")" ||
  die "go list could not read the nats-server version $build links"
linked="${listed%% *}"
[ "$listed" = "$linked" ] ||
  die "$module's build replaces $nats_server with ${listed#* }: the hooks patch an upstream release, and the hooked copy would replace the replacement, so a replaced nats-server is refused"
[ -n "$server" ] || server="${linked#v}"
patch_dir="$hooked/v$server"
[ -f "$patch_dir/server.patch" ] && [ -f "$patch_dir/zz_measure_write.go" ] ||
  die "no hooks for nats-server $server: $patch_dir holds no server.patch and zz_measure_write.go"
add_sums "$server"

# The points this version's hooks report: the "<area>.<event>" string each hook call passes, in
# the lines the patch adds and in the version's own state writer. -drop takes these names alone,
# and a name that is none is refused here, before anything is fetched, cut or built.
points="$({
  sed -n 's/^+\([^+].*\)$/\1/p' "$patch_dir/server.patch"
  cat "$patch_dir/zz_measure_write.go"
} | grep -E 'measure[A-Za-z]*\(' | grep -oE '"[a-z]+\.[A-Za-z]+"' | tr -d '"' | sort -u)" ||
  die "$patch_dir names no hook point"
for point in ${drops[@]+"${drops[@]}"}; do
  grep -qxF -- "$point" <<<"$points" ||
    die "-drop $point: no hook of nats-server $server reports \"$point\"; its points are $(paste -sd ' ' <<<"$points")"
done

# nats-server's tree, from go mod download -json, which fetches the module's zip whenever the
# cache holds none (cmd/go/internal/modcmd/download.go calls DownloadZip; the CI caches are saved
# without their zips, .github/ci-notes/ci-caches.md#why-the-fills-delete-the-module-zips), from the
# module tree where FORCED_ORDER_MODULE_TREE names one. It runs in a scratch module of the work
# directory whose go.sum is the version's committed go.sum, so go checks nats-server's zip and
# go.mod against those lines and never asks the checksum database, and the repository's own go.sum
# is not touched. It runs whether or not the cache holds the module, so its answer always carries
# the module's two checksums (FORCED_ORDER_SUMS_OUT).
mkdir "$work/source"
printf 'module forcedorder.source\n\ngo 1.21\n' >"$work/source/go.mod"
[ ! -f "$patch_dir/go.sum" ] || cp "$patch_dir/go.sum" "$work/source/go.sum"
(cd "$work/source" && GOWORK=off go mod download -json "$nats_server@v$server") >"$work/download.json" ||
  { cat "$work/download.json" >&2; die "go mod download could not fetch $nats_server@v$server"; }
source_dir="$(jq -r '.Dir // empty' "$work/download.json")" || die "jq could not read go mod download's answer"
[ -n "$source_dir" ] && [ -d "$source_dir" ] || die "go mod download found no source for $nats_server@v$server"
copy="$work/nats-server"
cp -R "$source_dir" "$copy"
chmod -R u+w "$copy"
grep -qF "VERSION = \"$server\"" "$copy/server/const.go" ||
  die "$source_dir is not nats-server $server: its server/const.go declares another VERSION"
patch --batch --forward --fuzz=0 --no-backup-if-mismatch --quiet -p1 -d "$copy" <"$patch_dir/server.patch" ||
  die "$patch_dir/server.patch does not apply to nats-server v$server's own files"
# The hooks' declarations, shared by every version, and the version's own state writer.
cp "$hooked/zz_measure.go" "$copy/server/zz_measure.go"
cp "$patch_dir/zz_measure_write.go" "$copy/server/zz_measure_write.go"

# -drop: the hook calls of the patched files that pass the point, exactly. nats-server's own lines
# call no measure function, so no line of its own is ever cut.
hooked_files=()
while IFS= read -r file; do
  hooked_files+=("$copy/server/$file")
done < <(sed -n 's|^+++ b/server/\(.*\.go\)$|\1|p' "$patch_dir/server.patch")
hooked_files+=("$copy/server/zz_measure.go" "$copy/server/zz_measure_write.go")
for point in ${drops[@]+"${drops[@]}"}; do
  removed=0
  for path in "${hooked_files[@]}"; do
    lines="$(awk -v q="\"$point\"" 'index($0, q) && /measure[A-Za-z]*\(/ { n++ } END { print n + 0 }' "$path")"
    [ "$lines" -gt 0 ] || continue
    awk -v q="\"$point\"" '!(index($0, q) && /measure[A-Za-z]*\(/)' "$path" >"$path.kept"
    mv "$path.kept" "$path"
    removed=$((removed + lines))
  done
  [ "$removed" -gt 0 ] || die "-drop $point: no hook line of the patched server names \"$point\""
  echo "forced-order.sh: dropped $removed hook line(s) naming \"$point\"" >&2
done

if [ -n "$in_workspace" ]; then
  go work edit -replace="$nats_server=$copy" "$work/go.work"
else
  go mod edit -replace="$nats_server=$copy" "$work/go.mod"
fi
echo "forced-order.sh: nats-server v$server, hooked by $patch_dir, in $module, built in $build" >&2

# Every package named must declare a test the run takes: go test -list prints each matching name,
# then the package's own `ok` line, or a `?` line for a package with no test files.
"${go_cmd[@]}" test "${flags[@]}" -list "$listed_pattern" "$@" >"$work/list" ||
  { cat "$work/list" >&2; die "go test -list failed"; }
empty="$(awk -v line="$list_line" '
  $0 ~ line { n++; next }
  /^ok[ \t]/ { if (n == 0) print $2; n = 0; seen++; next }
  /^\?[ \t]/ { print $2; n = 0; seen++; next }
  END { if (seen == 0) print "UNKNOWN: go test -list named no package" }
' "$work/list")"
[ -z "$empty" ] || die "no $named in: $empty"
if [ -n "$build_only" ]; then
  echo "forced-order.sh: built the tests of $* against nats-server v$server, and ran none (-build-only)" >&2
  exit 0
fi

# Every package named must also run one. A package whose tests the run takes all skip would end
# in `ok`: the script prints a FAIL line instead and fails the run.
events_dir="$work"
if [ -n "${RUNNER_TEMP:-}" ]; then
  events_dir="$RUNNER_TEMP/go-test-events"
  mkdir -p "$events_dir"
fi
# go_cpu_record.py's RANDOM_INVOCATIONS reads this filename's shape.
events=$(mktemp --suffix=.jsonl "$events_dir/forced-order-XXXXXX")
# Each test binary prints the version its NATS server reports (internal/testnats' printVersion),
# so the log says which release the run linked.
run_forced_order_tests() {
  TESTNATS_PRINT_VERSION=1 "${go_cmd[@]}" test -json "${flags[@]}" -count=1 -v -timeout "${GO_TEST_TIMEOUT:-10m}" -run "$selection" "$@"
}

# Follow each package's events independently: another package's output may interrupt a line.
# Merge stderr into the log outside the pipeline so it never enters the events file.
{
  run_forced_order_tests "$@" |
    tee --output-error=exit "$events" |
    mark_selected_tests |
    jq --unbuffered -nRj --arg ran "$ran_pattern" --arg selection "$run" --arg named "$named" '
      def start_line: if .open_source == null then "" else "\n" end;

      # The output of a package (source "" for an event with no Package) can leave a line open, and
      # text from another source then starts a new line. A non-JSON line (source false) and the
      # verdict this script writes (source null) always end their line.
      def emit($text; $source):
        if $text == "" then .text = ""
        else
          .text = (if .open_source == $source then $text else start_line + $text end)
          | .open_source = (if $text | endswith("\n") then null else $source end)
        end;

      # Raw inputs are strings. Null marks the end of the stream.
      foreach (inputs, null) as $line (
        {ran: {}, refused: [], text: "", open_source: null};
        if $line == null then .
        else
          ($line | fromjson? // null) as $event
          | if ($event | type) != "object" then emit($line + "\n"; false)
            else
              ($event.Package // "") as $package
              | ($event.Output // "") as $output
              | if $package == "" then emit($output; $package)
                elif ($event.Action == "pass" or $event.Action == "fail")
                  and (if $selection == "" then ($event.Test // "" | test($ran))
                       else $event._forced_order_selected == true end) then
                  .ran[$package] = true | emit($output; $package)
                elif $event.Action == "output" and $event.Test == null
                  and ($output | test("^ok[[:blank:]]")) and (.ran[$package] | not) then
                  .refused += [$package]
                  | emit("FAIL\t\($package)\t(forced-order.sh: every \($named) of the package skipped, so none ran)\n"; null)
                else emit($output; $package) end
            end
        end;
        if $line != null then .text
        elif .refused != [] then
          (start_line + "forced-order.sh: no \($named) ran in: \(.refused | join(" "))\n"),
          ("" | halt_error(1))
        else empty end
      )
    ' || {
    statuses=("${PIPESTATUS[@]}")
    # Keep the first failure, in pipeline order: Go, tee, selection matcher, then jq.
    for status in "${statuses[@]}"; do
      if [ "$status" -ne 0 ]; then
        exit "$status"
      fi
    done
  }
} 2>&1
