#!/usr/bin/env bash
# packages/envoy/scripts/forced-order.sh [-C <module dir>] [-server <version>] [-drop <point>]... [-timeout <duration>] [-split-bus | -compile <dir>] <package>...
# packages/envoy/scripts/forced-order.sh [-C <module dir>] [-server <version>] [-drop <point>]... -prepare <dir>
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
# the copied workspace. A module whose go.mod replaces nats-server is refused because the hooked
# copy would take the replacement's place.
# A module with no workspace builds on a copy of its go.mod with the replace added (go test
# -modfile, which go refuses in a workspace).
# The script reads go's JSON (go work edit -json, go list -m -json, go mod download -json) with jq. Nothing else of
# nats-server changes, and no
# build without this script sees a hook.
#
#   -C <module dir>  the Go module to test, as `go -C` takes it (relative to the caller's
#                    directory); packages/envoy by default. The packages are relative to it.
#   -server <v>      the nats-server the tests link; by default the version the build links
#                    (2.15.4 today, the clustered hub's), and 2.10.29 is the other hooked
#                    version. A version testdata/hooked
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
#   -split-bus       runs ./internal/bus/, which must be named once, as three processes of one
#                    race-instrumented test binary (go test -c), each with every third test name
#                    the binary lists: its tests each install the server's process-wide hook, so
#                    one process runs them one at a time. The other packages run in one go test
#                    beside them. Each bus test's start and result are printed as they happen, and
#                    each process's events are kept in $TEST_UNDECLARED_OUTPUTS_DIR when Bazel sets
#                    it. It fails when a process fails, and unless the tests that ended, passed or
#                    skipped, are the listed names, each once, and one of them passed; its message
#                    names each test that never ended, ended more than once or is not listed.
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
# never written. scripts/forced-order.test.sh checks the refusals and -prepare's workspace output.
# The log shows Go's verbose output. The script keeps the test events, go test -json's stdout and,
# under -split-bus, the bus processes' test2json events and its own lines about them, in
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
  echo "usage: forced-order.sh [-C <module dir>] [-server 2.15.4|2.10.29] [-drop <hold point>]... [-timeout <duration>] [-split-bus | -compile <dir>] <package>..." >&2
  echo "       forced-order.sh [-C <module dir>] [-server 2.15.4|2.10.29] [-drop <hold point>]... -prepare <dir>" >&2
  exit 2
}

module="$envoy"
server=""
output=""
drops=()
split_bus=false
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
    -split-bus)
      split_bus=true
      shift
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
  ! $split_bus || usage
  [ -d "$prepare" ] || die "-prepare '$prepare' names no directory"
  prepare="$(cd "$prepare" && pwd)"
else
  [ $# -ge 1 ] || usage
  [ -z "$output" ] || ! $split_bus || usage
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

# nats-server's tree, read where the module cache extracted it: `go list -m -json` names that
# directory and fetches nothing. `go mod download` fetches the module's zip whenever the cache holds
# none (cmd/go/internal/modcmd/download.go calls DownloadZip), and the CI caches are saved without
# their zips (.github/ci-notes/ci-caches.md#why-the-fills-delete-the-module-zips), so it would fetch
# the zip on every run. It is the fallback, for a version no cache holds (-server 2.10.29, which
# no build links). Both run from the work directory, where no go.mod is,
# so the module's own go.sum is not touched.
source_dir="$(cd "$work" && GOWORK=off go list -m -json "$nats_server@v$server" 2>/dev/null | jq -r '.Dir // empty')" ||
  source_dir=""
if [ -z "$source_dir" ] || [ ! -d "$source_dir" ]; then
  (cd "$work" && GOWORK=off go mod download -json "$nats_server@v$server") >"$work/download.json" ||
    die "go mod download could not fetch $nats_server@v$server"
  source_dir="$(jq -r '.Dir // empty' "$work/download.json")" || die "jq could not read go mod download's answer"
fi
[ -n "$source_dir" ] && [ -d "$source_dir" ] || die "neither go list -m nor go mod download found a source for $nats_server@v$server"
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
  go work edit -replace="$nats_server=$copy" "$workfile"
else
  go mod edit -replace="$nats_server=$copy" "$work/go.mod"
fi
echo "forced-order.sh: nats-server v$server, hooked by $patch_dir, in $module, built in $build" >&2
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
# in `ok`: the script prints a FAIL line instead and fails the run.
events_dir="$work"
if [ -n "${RUNNER_TEMP:-}" ]; then
  events_dir="$RUNNER_TEMP/go-test-events"
  mkdir -p "$events_dir"
fi
events=$(mktemp --suffix=.jsonl "$events_dir/forced-order-XXXXXX")
run_forced_order_tests() {
  if ! $split_bus; then
    "${go_cmd[@]}" test -json "${flags[@]}" -count=1 -v -timeout "${GO_TEST_TIMEOUT:-10m}" -run '^TestForcedOrder' "$@"
    return
  fi

  local bus=./internal/bus/ bus_pkg=github.com/sjawhar/envoy/internal/bus
  local -a other=() tests=() patterns=("" "" "") pids=() logs=()
  local pkg name slot=0 found=false failed=0 log
  for pkg in "$@"; do
    if [[ $pkg == "$bus" ]]; then
      if $found; then die "-split-bus: $bus was named twice"; fi
      found=true
    else
      other+=("$pkg")
    fi
  done
  $found || die "-split-bus requires $bus in the package list"
  "${go_cmd[@]}" test -c "${flags[@]}" -o "$work/bus.test" "$bus" || return
  (cd "$module/internal/bus" && "$work/bus.test" -test.list '^TestForcedOrder') >"$work/bus-list" || return
  mapfile -t tests <"$work/bus-list"
  if (( ${#tests[@]} < ${#patterns[@]} )); then
    die "-split-bus: expected at least ${#patterns[@]} bus tests, found ${#tests[@]}"
  fi
  for name in "${tests[@]}"; do
    [[ $name =~ ^TestForcedOrder[[:alnum:]_]+$ ]] || die "-split-bus: invalid test name $name"
    patterns[slot]+="${patterns[slot]:+|}$name"
    slot=$(((slot+1)%${#patterns[@]}))
  done

  # The server hook is process-wide. Run separate copies of one race-instrumented binary,
  # rather than parallel tests in one process; each process still has one hook at a time.
  # Their events reach the log once every process has ended; each test's start and result also
  # go to stderr as it happens, so a run the target's deadline stops still names its tests, and
  # each process's events stay in the test's outputs where Bazel sets TEST_UNDECLARED_OUTPUTS_DIR.
  local logs_dir="${TEST_UNDECLARED_OUTPUTS_DIR:-$work}"
  mkdir -p "$logs_dir" || return
  for slot in "${!patterns[@]}"; do
    log="$logs_dir/forced-order-bus-$((slot + 1)).jsonl"
    logs+=("$log")
    (cd "$module/internal/bus" && go tool test2json -t -p "$bus_pkg" "$work/bus.test" \
      -test.v=test2json -test.count=1 -test.timeout="${GO_TEST_TIMEOUT:-10m}" \
      "-test.run=^(${patterns[slot]})$") |
      tee "$log" |
      jq --unbuffered -j --arg process "$((slot + 1))/${#patterns[@]}" '
        select(.Test != null and (.Action == "run" or .Action == "pass" or .Action == "fail" or .Action == "skip"))
        | "forced-order.sh: bus process \($process): \(.Action) \(.Test)\n"' >&2 &
    pids+=("$!")
  done
  # The other packages stream through the pipeline as they run, as without -split-bus.
  if (( ${#other[@]} )); then
    "${go_cmd[@]}" test -json "${flags[@]}" -count=1 -v -timeout "${GO_TEST_TIMEOUT:-10m}" \
      -run '^TestForcedOrder' "${other[@]}" || failed=1
  fi
  local -a lines=()
  for slot in "${!pids[@]}"; do
    wait "${pids[slot]}" || { lines+=("bus process $((slot + 1))/${#pids[@]} failed (exit $?)"); failed=1; }
  done
  cat "${logs[@]}" || return
  # With every bus process passed, each one's summary, then the census of the tests that ended.
  # The lines are output events of the package after every process's events, so the log prints
  # them in order and the events file keeps them.
  if (( ${#lines[@]} == 0 )); then
    local summary mismatch
    for slot in "${!logs[@]}"; do
      if summary=$(jq -rs --arg pkg "$bus_pkg" --arg process "$((slot + 1))/${#logs[@]}" '
        [ .[] | select(.Package == $pkg and (.Test // "" | test("^TestForcedOrder[^/]*$"))
          and (.Action == "pass" or .Action == "skip")) ]
        | "bus process \($process): \(length) ended, \(map(select(.Action == "pass")) | length) passed, \(map(select(.Action == "skip")) | length) skipped: \(map(.Test) | join(" "))"
      ' "${logs[slot]}"); then
        lines+=("$summary")
      else
        lines+=("-split-bus: jq could not read ${logs[slot]}")
        failed=1
      fi
    done
    # Compare terminal events (including intentional skips) with what the same binary listed.
    # Duplicate, missing, or entirely skipped test execution must not read as a pass.
    if ! mismatch=$(jq -rs --arg pkg "$bus_pkg" --rawfile names "$work/bus-list" '
      ($names | split("\n")[:-1]) as $listed
      | [ .[] | select(.Package == $pkg and (.Test // "" | test("^TestForcedOrder[^/]*$"))
          and (.Action == "pass" or .Action == "skip")) ] as $rows
      | ($rows | map(.Test)) as $ended
      | [ ($listed - $ended | map("\(.) never ended")),
          ($ended | group_by(.) | map(select(length > 1) | "\(.[0]) ended \(length) times")),
          ($ended - $listed | map("\(.) is not listed")),
          (if any($rows[]; .Action == "pass") then empty else "none passed" end) ]
      | flatten | join("; ")
    ' "${logs[@]}"); then
      mismatch="jq could not read the bus test events"
    fi
    if [ -n "$mismatch" ]; then
      lines+=("-split-bus: of the ${#tests[@]} listed bus tests: $mismatch")
      failed=1
    fi
  fi
  printf 'forced-order.sh: %s\n' "${lines[@]}" |
    jq -cR --arg pkg "$bus_pkg" '{Action: "output", Package: $pkg, Output: (. + "\n")}' || return
  (( failed == 0 ))
}

# Follow each package's events independently: another package's output may interrupt a line.
# Merge stderr into the log outside the pipeline so it never enters the events file.
{
  run_forced_order_tests "$@" |
    tee --output-error=exit "$events" |
    jq --unbuffered -nRj '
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
                  and ($event.Test // "" | test("^TestForcedOrder[^/]*$")) then
                  .ran[$package] = true | emit($output; $package)
                elif $event.Action == "output" and $event.Test == null
                  and ($output | test("^ok[[:blank:]]")) and (.ran[$package] | not) then
                  .refused += [$package]
                  | emit("FAIL\t\($package)\t(forced-order.sh: every TestForcedOrder test of the package skipped, so none ran)\n"; null)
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
