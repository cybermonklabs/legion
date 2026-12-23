#!/usr/bin/env bash
# forced-order.sh [-C <module dir>] [-server <version>] [-drop <point>]... [-timeout <duration>] [-run <pattern>] [-count <n>] [-compile <dir>] <package>...
# forced-order.sh [-C <module dir>] [-server <version>] [-drop <point>]... -prepare <dir>
#
# Runs the forced-order tests of each package on the hooked nats-server: every test named
# TestForcedOrder…, built with -tags odatrace and -race, against a nats-server whose own code
# carries the hold points internal/testnats/hooks.go drives. The hooks are no fork: the script
# copies nats-server's module at that version out of the module cache, applies
# packages/envoy/internal/testnats/testdata/hooked/v<server>/server.patch to the copy, adds the
# shared testdata/hooked/zz_measure.go and that version's zz_measure_write.go to its server
# package, and builds the tests against the copy through
# a replace directive (go refuses an -overlay of a file in the module cache). A module of the
# workspace (go.work) builds with a private copy of the workspace file that resolves the same
# `use` paths and adds the replacement, so every other module version is the one CI links, except
# where the hooked version requires a later one: 2.10.29 adds go.uber.org/automaxprocs and
# changes no other version. A workspace that does not use the module, or that replaces a
# module with a directory, is refused. Replacements whose targets are module versions remain in
# the copied workspace. A module whose build replaces nats-server with a directory is refused,
# since the hooks patch a released module. One whose build replaces it with a module version (the
# nats-server fork's release) is hooked at that version: without -server, the script copies the
# replacement module, and the hooked copy's replace takes the replacement's place.
# A module with no workspace builds on a copy of its go.mod with the replace added (go test
# -modfile, which go refuses in a workspace).
# The script reads go's JSON (go work edit -json, go list -m -json, go mod download -json) with jq. Nothing else of
# nats-server changes, and no
# build without this script sees a hook.
#
#   -C <module dir>  the Go module to test, as `go -C` takes it (relative to the caller's
#                    directory); packages/envoy by default. The packages are relative to it.
#   -server <v>      the nats-server the tests link; by default the one the build links: the
#                    module version that replaces nats-server where the build replaces it (the
#                    nats-server fork's release, whose VERSION is 2.15.4, today), and otherwise the
#                    version it requires. 2.10.29, the other hooked version, is always the upstream
#                    release. A version testdata/hooked
#                    has no directory for is refused, so a module that moves to a new
#                    nats-server fails here until its hooks are ported, and so is an empty one,
#                    so a step written `-server "$V"` with V unset does not test the default.
#   -drop <point>    removes the hook calls naming that point, exactly, from the patched copy
#                    before the build, so the point is never reached: the control that a test
#                    holding there fails without it. A name no hook call of that version's hooks
#                    passes is refused before the build, so a mistyped point cannot "fail" a test
#                    on a compile error instead. Repeatable.
#   -timeout <d>     go test's -timeout, in place of its 10 minutes (go's duration syntax: 25m).
#                    An empty value is refused, so a step written `-timeout "$T"` with T unset does
#                    not take the default.
#   -run <pattern>   go test's -run in place of ^TestForcedOrder: the forced-order tests, or
#                    their subtests, it selects, as a stress step runs one of them many times. It
#                    must start with ^TestForcedOrder, so it selects forced-order tests alone, and
#                    an empty one is refused. A package where it selects no test fails as one
#                    whose forced-order tests all skipped does.
#   -count <n>       go test's -count, in place of 1: how many times each selected test runs, a
#                    whole number of 1 or more. Any other value is refused.
#   -prepare <dir>   runs no test and takes no package: builds the hooked copy and the copied
#                    workspace file in <dir>, an existing directory, as before a test run, and
#                    prints `GOWORK=<that file>`, so another command (the sleep check, //.github/scripts:check_test_sleeps)
#                    can load the odatrace files against the hooked nats-server. A missing <dir>
#                    is refused, and so is a module with no workspace, which no workspace file
#                    builds.
#
#   -compile <dir>  build the test binaries into this directory and run none. Bazel uses this
#                    mode in a build action, then runs the binaries without the Go compiler.
#
# It fails, naming the package, when a package it is given declares no TestForcedOrder test, or
# runs none (every one it declares skipped), so a step that names a package whose tests were
# renamed, moved or skipped goes red rather than green with nothing held; such a package's `ok`
# line is printed as a FAIL line. The -timeout flag takes precedence over GO_TEST_TIMEOUT.
# Without the flag, GO_TEST_TIMEOUT sets the timeout, defaulting to 10m if unset or empty.
# The CI jobs count that timeout in their time budgets. The copies of go.mod and go.sum, or of
# go.work and go.work.sum, may gain the checksums the build needs; the repository's own files are
# never written. scripts/forced-order.test.sh holds it to the refusal of a package whose tests all
# skipped, and -prepare to its refusal of a missing directory and to the workspace file it prints.
# The log shows Go's verbose output. The script keeps stdout from go test -json in
# $RUNNER_TEMP/go-test-events/forced-order-*.jsonl where RUNNER_TEMP is set, or in its temporary
# directory, removed on exit.
set -euo pipefail

here="$(cd "$(dirname "$0")" && pwd)"
envoy="$(dirname "$here")"
hooked="$envoy/internal/testnats/testdata/hooked"
nats_server='github.com/nats-io/nats-server/v2'

die() {
  echo "forced-order.sh: $*" >&2
  exit 1
}

usage() {
  echo "usage: forced-order.sh [-C <module dir>] [-server <version>] [-drop <point>]... [-timeout <duration>] [-run <pattern>] [-count <n>] [-compile <dir>] <package>..." >&2
  echo "       forced-order.sh [-C <module dir>] [-server <version>] [-drop <point>]... -prepare <dir>" >&2
  exit 2
}

module="$envoy"
server=""
output=""
drops=()
run='^TestForcedOrder'
count=1
preparing=""
prepare=""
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
      [ -n "$2" ] || die "-server '' names no version: give 2.15.4 or 2.10.29, or leave -server out for the version the build links"
      server="$2"
      shift 2
      ;;
    -drop)
      [ $# -ge 2 ] || usage
      drops+=("$2")
      shift 2
      ;;
    -timeout)
      [ $# -ge 2 ] || usage
      [ -n "$2" ] || die "-timeout '' names no duration: give one in go's syntax, such as 25m, or leave -timeout out for go test's 10 minutes"
      GO_TEST_TIMEOUT="$2"
      shift 2
      ;;
    -run)
      [ $# -ge 2 ] || usage
      [ -n "$2" ] || die "-run '' selects no test: give a pattern that starts with ^TestForcedOrder, or leave -run out for every forced-order test"
      case "$2" in
        '^TestForcedOrder'*) ;;
        *) die "-run $2 does not start with ^TestForcedOrder, so it could select a test that holds nothing" ;;
      esac
      run="$2"
      shift 2
      ;;
    -count)
      [ $# -ge 2 ] || usage
      case "$2" in
        '' | *[!0-9]* | 0*) die "-count '$2' is no whole number of 1 or more" ;;
      esac
      count="$2"
      shift 2
      ;;
    -prepare)
      [ $# -ge 2 ] || usage
      preparing=1
      prepare="$2"
      shift 2
      ;;
    -compile)
      [ $# -ge 2 ] || usage
      [ -n "$2" ] || die "-compile names no output directory"
      output="$(realpath -m -- "$2")"
      shift 2
      ;;
    -h | --help) usage ;;
    -*)
      echo "forced-order.sh: unknown flag $1" >&2
      usage
      ;;
    *) break ;;
  esac
done
if [ -n "$preparing" ]; then
  [ $# -eq 0 ] || usage
  [ -z "$output" ] || usage
  [ -d "$prepare" ] || die "-prepare '$prepare' names no directory"
  prepare="$(cd "$prepare" && pwd)"
else
  [ $# -ge 1 ] || usage
fi
command -v patch >/dev/null || die "patch(1) is not installed, and the hooks are a patch"
command -v jq >/dev/null || die "jq is not installed, and the script reads go's JSON with it"

cd "$module"
[ -f go.mod ] || die "$module holds no go.mod"
workfile=""
cleanup() {
  if [ -n "$workfile" ]; then rm -f -- "$workfile" "$workfile.sum"; fi
  rm -rf -- "$work"
}
if [ -n "$preparing" ]; then
  work="$prepare"
else
  work="$(mktemp -d)"
  trap cleanup EXIT
fi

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
[ -z "$preparing" ] || [ -n "$in_workspace" ] ||
  die "-prepare prints a workspace file, and $module builds with no workspace"

# Go commands read and can update checksums, so build against a copy of go.work or go.mod and
# its sum file, not the originals.
if [ -n "$in_workspace" ]; then
  if [ -n "$output" ]; then
    # The build action owns this source tree. Keep the workspace relative to it, so Go
    # does not rebase its use paths through the build sandbox's temporary directories.
    workfile="$(mktemp "$workspace_dir/.forced-order.XXXXXX.work")"
  else
    workfile="$work/go.work"
  fi
  cp "$workspace" "$workfile"
  [ ! -f "$workspace.sum" ] || cp "$workspace.sum" "$workfile.sum"
  if [ -z "$output" ]; then
    for use in "${uses[@]}"; do
      go work edit -dropuse="$use" -use="$(cd "$workspace_dir" && cd "$use" && pwd)" "$workfile"
    done
  fi
  go_cmd=(env "GOWORK=$workfile" go)
  modflags=()
  build="a copy of $workspace"
else
  cp go.mod "$work/go.mod"
  [ ! -f go.sum ] || cp go.sum "$work/go.sum"
  go_cmd=(env GOWORK=off "GOFLAGS=${GOFLAGS:+$GOFLAGS }-mod=mod" go)
  modflags=(-modfile="$work/go.mod")
  build="a copy of $module/go.mod, with no workspace"
fi
flags=(${modflags[@]+"${modflags[@]}"} -tags odatrace -race)
# The version the build requires, and the module that replaces it, if any: for a replaced module
# go list's .Version is the requirement, and the replacement is what the build links. A replacement
# that is a directory is refused, since the hooks patch a released module. A replacement that is a
# module version is what the default (no -server) hooks; its server/const.go must declare the
# required version, which the check after the copy holds it to.
listed="$("${go_cmd[@]}" list ${modflags[@]+"${modflags[@]}"} -m \
  -f '{{.Version}}{{with .Replace}} {{.Path}}{{with .Version}}@{{.}}{{end}}{{end}}' "$nats_server")" ||
  die "go list could not read the nats-server version $build links"
linked="${listed%% *}"
replacement=""
if [ "$listed" != "$linked" ]; then
  replacement="${listed#* }"
  case "$replacement" in
    *@*) ;;
    *) die "$module's build replaces $nats_server with the directory $replacement: the hooks patch a released module, so a nats-server replaced by a directory is refused" ;;
  esac
fi
if [ -z "$server" ]; then
  server="${linked#v}"
  source_module="${replacement:-$nats_server@$linked}"
else
  source_module="$nats_server@v$server"
fi
patch_dir="$hooked/v$server"
[ -f "$patch_dir/server.patch" ] && [ -f "$patch_dir/zz_measure_write.go" ] ||
  die "no hooks for nats-server $server: $patch_dir holds no server.patch and zz_measure_write.go"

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

# The source's tree ($source_module: the replacement module, or nats-server at the version),
# read where the module cache extracted it: `go list -m -json` names that
# directory and fetches nothing. `go mod download` fetches the module's zip whenever the cache holds
# none (cmd/go/internal/modcmd/download.go calls DownloadZip), and the CI caches are saved without
# their zips (.github/ci-notes/ci-caches.md#why-the-fills-delete-the-module-zips), so it would fetch
# the zip on every run. It is the fallback, for a version no cache holds (-server 2.10.29, which
# no build links). Both run from the work directory with no workspace,
# so the module's own go.sum is not touched.
source_dir="$(cd "$work" && GOWORK=off go list -m -json "$source_module" 2>/dev/null | jq -r '.Dir // empty')" ||
  source_dir=""
if [ -z "$source_dir" ] || [ ! -d "$source_dir" ]; then
  (cd "$work" && GOWORK=off go mod download -json "$source_module") >"$work/download.json" ||
    die "go mod download could not fetch $source_module"
  source_dir="$(jq -r '.Dir // empty' "$work/download.json")" || die "jq could not read go mod download's answer"
fi
[ -n "$source_dir" ] && [ -d "$source_dir" ] || die "neither go list -m nor go mod download found a source for $source_module"
copy="$work/nats-server"
cp -R "$source_dir" "$copy"
chmod -R u+w "$copy"
grep -qF "VERSION = \"$server\"" "$copy/server/const.go" ||
  die "$source_dir ($source_module) is not nats-server $server: its server/const.go declares another VERSION"
patch --batch --forward --fuzz=0 --no-backup-if-mismatch --quiet -p1 -d "$copy" <"$patch_dir/server.patch" ||
  die "$patch_dir/server.patch does not apply to $source_module's own files"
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
  go work edit -replace="$nats_server=$copy" "$workfile"
else
  go mod edit -replace="$nats_server=$copy" "$work/go.mod"
fi
echo "forced-order.sh: nats-server v$server ($source_module), hooked by $patch_dir, in $module, built in $build" >&2
if [ -n "$preparing" ]; then
  echo "GOWORK=$workfile"
  exit 0
fi

if [ -n "$output" ]; then
  mkdir -p "$output"
  "${go_cmd[@]}" test "${flags[@]}" -c -trimpath -buildvcs=false -o "$output/" "$@"
  exit
fi

# Every package named must declare a forced-order test: go test -list prints each matching name,
# then the package's own `ok` line, or a `?` line for a package with no test files.
"${go_cmd[@]}" test "${flags[@]}" -list '^TestForcedOrder' "$@" >"$work/list" ||
  { cat "$work/list" >&2; die "go test -list failed"; }
empty="$(awk '
  /^TestForcedOrder/ { n++; next }
  /^ok[ \t]/ { if (n == 0) print $2; n = 0; seen++; next }
  /^\?[ \t]/ { print $2; n = 0; seen++; next }
  END { if (seen == 0) print "UNKNOWN: go test -list named no package" }
' "$work/list")"
[ -z "$empty" ] || die "no TestForcedOrder test in: $empty"

# Every package named must also run one. A package whose forced-order tests all skip would end
# in `ok`: the script prints a FAIL line instead and fails the run. Under a -run that names a
# subtest (a pattern with a /), a top-level test that runs none of its subtests passes, so only
# a subtest's own pass or fail counts as a run: a pattern that matches no subtest fails too.
ran_test='^TestForcedOrder[^/]*$'
not_ran='every TestForcedOrder test of the package skipped, so none ran'
if [ "$run" != '^TestForcedOrder' ]; then
  not_ran="-run $run selected no test of the package that ran"
  case "$run" in
    */*) ran_test='^TestForcedOrder[^/]*/' ;;
  esac
fi
events_dir="$work"
if [ -n "${RUNNER_TEMP:-}" ]; then
  events_dir="$RUNNER_TEMP/go-test-events"
  mkdir -p "$events_dir"
fi
events=$(mktemp --suffix=.jsonl "$events_dir/forced-order-XXXXXX")
run_forced_order_tests() {
  "${go_cmd[@]}" test -json "${flags[@]}" -count="$count" -v -timeout "${GO_TEST_TIMEOUT:-10m}" -run "$run" "$@"
}

# Follow each package's events independently: another package's output may interrupt a line.
# Merge stderr into the log outside the pipeline so it never enters the events file.
{
  run_forced_order_tests "$@" |
    tee --output-error=exit "$events" |
    jq --unbuffered -nRj --arg ran_test "$ran_test" --arg not_ran "$not_ran" '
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
                  and ($event.Test // "" | test($ran_test)) then
                  .ran[$package] = true | emit($output; $package)
                elif $event.Action == "output" and $event.Test == null
                  and ($output | test("^ok[[:blank:]]")) and (.ran[$package] | not) then
                  .refused += [$package]
                  | emit("FAIL\t\($package)\t(forced-order.sh: \($not_ran))\n"; null)
                else emit($output; $package) end
            end
        end;
        if $line != null then .text
        elif .refused != [] then
          (start_line + "forced-order.sh: no TestForcedOrder test ran in: \(.refused | join(" "))\n"),
          ("" | halt_error(1))
        else empty end
      )
    ' || {
    statuses=("${PIPESTATUS[@]}")
    # Keep the first failure, in pipeline order: Go, tee, then jq.
    for status in "${statuses[@]}"; do
      if [ "$status" -ne 0 ]; then
        exit "$status"
      fi
    done
  }
} 2>&1
