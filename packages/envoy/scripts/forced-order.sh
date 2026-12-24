#!/usr/bin/env bash
# packages/envoy/scripts/forced-order.sh [-C <module dir>] [-server 2.15.4|2.10.29] [-drop <hold point>]... [-timeout <duration>] [-tests <prefix>] [-norace] [-build-only <dir> | -binaries <dir>] <package>...
#
# Runs the forced-order tests of each package on the hooked nats-server: every test named
# TestForcedOrder… (or <prefix>… with -tests), built with -tags odatrace, -trimpath and -race (unless -norace), against a
# nats-server whose own code carries the hold points internal/testnats/hooks.go drives. The hooks
# are no fork: the script
# copies nats-server's module at that version out of the module cache, applies
# packages/envoy/internal/testnats/testdata/hooked/v<server>/server.patch to the copy, adds the
# shared testdata/hooked/zz_measure.go and that version's zz_measure_write.go to its server
# package, and builds the tests against the copy through
# a replace directive (go refuses an -overlay of a file in the module cache). A module of the
# workspace (go.work) builds in a copy of the workspace file, with absolute `use` paths and the
# replace added, so every other module version is the one CI's own build of it links, except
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
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
#                    (2.15.4 today, the clustered hub's), and 2.10.29 is the other hooked
#                    version. A version testdata/hooked
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
#                    (2.15.1 today, the VM hub's), and 2.15.3, the clustered hub's, and
#                    2.10.29 are the other hooked versions. A version testdata/hooked
=======
#                    (2.15.3 today, the clustered hub's), and 2.15.1, the VM hub's, and
#                    2.10.29 are the other hooked versions. A version testdata/hooked
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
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
#                    not take the default. Under a deadline (below) the timeout must be whole hours,
#                    minutes and seconds (12m, 1h30m, 0s), and any other is refused.
#   -tests <prefix>  the name the selected tests begin with, in place of TestForcedOrder: Test
#                    and letters, digits or underscores. It selects rows that the forced-order
#                    targets leave to targets of their own, such as internal/lastseqfault's
#                    (TestLastSeqFault). Any other value is refused.
#   -norace          builds without -race: for rows whose outcomes no timing decides, such as
#                    internal/lastseqfault's, where the race detector only slows the run.
#   -build-only <d>  builds each package's test binary into <d> and runs nothing: with a manifest
#                    (binary, import path and directory a line), nats-version (the version the
#                    tests see) and test2json, which -binaries reads. hooked_binaries.bzl's action
#                    runs it, so a Bazel target's test binaries are built once and cached.
#   -binaries <d>    runs the test binaries a -build-only run left in <d> (a path from the runfiles
#                    root under Bazel) in place of building: each in its package's directory, the
#                    packages side by side, each binary's events from test2json, with the same
#                    checks of the prefix's tests and of skips. -server, -drop and -norace belong
#                    to the build and are refused here.
#
# The tests run with ENVOY_FORCED_ORDER_NATS_VERSION set to the nats-server version the tests link
# (v<server>): a test binary built on the hooked copy names a directory as nats-server's
# replacement, so internal/lastseqfault's judge reads the linked version there.
#
# It fails, naming the package, when a package it is given declares no test of the prefix, or
# runs none (every one it declares skipped), so a step that names a package whose tests were
# renamed, moved or skipped goes red rather than green with nothing held; such a package's `ok`
# line is printed as a FAIL line. The -timeout flag takes precedence over GO_TEST_TIMEOUT.
# Without the flag, GO_TEST_TIMEOUT sets the timeout, defaulting to 10m if unset or empty.
# -trimpath keeps the hooked copy's temporary directory out of the build cache's keys, so a later
# build reuses what an earlier one compiled.
# The CI jobs count that timeout in their time budgets. Under the deadline of the Bazel target that
# runs the script (LEGION_DEADLINE_END, from bazel/sh/deadline.sh), each test binary's timeout is
# held to what the deadline leaves at that binary's own start, less 60 s for a goroutine dump: the
# deadline's TERM stops a hung test with nothing printed, and go test's own timeout prints every
# goroutine's stack. A timeout of 0, which go reads as none, takes what the deadline leaves too. A
# binary that starts with 60 s or less of the deadline left fails at once and says so. Each target
# that runs this script keeps its slowest run within half of its Bazel timeout (the deadline rule
# of .github/ci-notes/forced-order.md).
# The copies of go.mod and go.sum, or of go.work and go.work.sum, may gain the checksums the build
# needs; the repository's own files are never written. scripts/forced-order.test.sh holds it to
# these refusals.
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

# go_seconds <duration>: a duration of go's syntax made of whole hours, minutes and seconds (12m,
# 1h30m, 90s), in seconds; it fails on any other.
go_seconds() {
  local rest=$1 seconds=0
  [[ $rest =~ ^([0-9]+[hms])+$ ]] || return 1
  while [[ $rest =~ ^([0-9]+)([hms])(.*)$ ]]; do
    case ${BASH_REMATCH[2]} in
      h) seconds=$((seconds + 10#${BASH_REMATCH[1]} * 3600)) ;;
      m) seconds=$((seconds + 10#${BASH_REMATCH[1]} * 60)) ;;
      s) seconds=$((seconds + 10#${BASH_REMATCH[1]})) ;;
    esac
    rest=${BASH_REMATCH[3]}
  done
  echo "$seconds"
}

usage() {
  echo "usage: forced-order.sh [-C <module dir>] [-server 2.15.4|2.10.29] [-drop <hold point>]... [-timeout <duration>] [-tests <prefix>] [-norace] [-build-only <dir> | -binaries <dir>] <package>..." >&2
  exit 2
}

module="$envoy"
server=""
drops=()
tests=TestForcedOrder
race=-race
build_only=""
binaries=""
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
    -tests)
      [ $# -ge 2 ] || usage
      [[ "$2" =~ ^Test[A-Za-z0-9_]*$ ]] || die "-tests '$2' is no test-name prefix: give Test followed by letters, digits or underscores"
      tests="$2"
      shift 2
      ;;
    -norace)
      race=""
      shift
      ;;
    -build-only)
      [ $# -ge 2 ] || usage
      [ -n "$2" ] || die "-build-only '' names no directory"
      build_only="$(mkdir -p "$2" && cd "$2" && pwd)" || die "-build-only $2: no directory can be made there"
      shift 2
      ;;
    -binaries)
      [ $# -ge 2 ] || usage
      [ -n "$2" ] || die "-binaries '' names no directory"
      binaries="$2"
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
[ $# -ge 1 ] || usage
[ -z "$build_only" ] || [ -z "$binaries" ] ||
  die "-build-only and -binaries are two runs: build the test binaries with one and run them with the other"
if [ -n "$binaries" ]; then
  [ -z "$server" ] && [ ${#drops[@]} -eq 0 ] && [ -n "$race" ] ||
    die "-binaries runs test binaries built already: -server, -drop and -norace belong to the -build-only run that built them"
  # Under Bazel the script runs from the checkout (bazel/sh/checkout.sh), and a $(rootpath) names a
  # runfile of the main repository.
  if [[ $binaries != /* ]] && [ -n "${TEST_SRCDIR:-}" ]; then
    binaries="$TEST_SRCDIR/_main/$binaries"
  fi
  binaries="$(cd "$binaries" && pwd)" || die "-binaries $binaries names no directory"
  [ -f "$binaries/manifest" ] && [ -f "$binaries/nats-version" ] && [ -x "$binaries/test2json" ] ||
    die "-binaries $binaries holds no manifest, nats-version and test2json: build them with -build-only"
fi
timeout="${GO_TEST_TIMEOUT:-10m}"
# The seconds of a deadline kept past a test binary's timeout, for a hung test's goroutine dump and
# what the script does after the tests end.
deadline_margin=60
if [ -n "${LEGION_DEADLINE_END:-}" ]; then
  timeout_seconds="$(go_seconds "$timeout")" ||
    die "-timeout $timeout is not whole hours, minutes and seconds (12m, 1h30m), so it cannot be held within the deadline"
fi
[ -n "$binaries" ] || command -v patch >/dev/null || die "patch(1) is not installed, and the hooks are a patch"
command -v jq >/dev/null || die "jq is not installed, and the script reads go's JSON with it"

cd "$module"
[ -f go.mod ] || die "$module holds no go.mod"
work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT

# Under a deadline, go test starts each test binary through this launcher (go test -exec), which
# takes the binary's timeout at that binary's own start: go test counts -timeout from there, and a
# package that starts once another package's -p slot frees would otherwise get a budget the
# deadline no longer holds. The -list step's run of a binary starts no test, so it keeps its own.
exec_flags=()
if [ -n "${LEGION_DEADLINE_END:-}" ]; then
  cat >"$work/capped" <<EOF
#!/usr/bin/env bash
set -euo pipefail
binary=\$1
shift
case " \$* " in *" -test.list="*) exec "\$binary" "\$@" ;; esac
left=\$((LEGION_DEADLINE_END - \$(date +%s) - $deadline_margin))
if [ "\$left" -le 0 ]; then
  echo "forced-order.sh: \${binary##*/} starts with \$((left + $deadline_margin)) s of the deadline left, and $deadline_margin s of it go to a hung test's goroutine dump" >&2
  exit 1
fi
if [ $timeout_seconds -eq 0 ] || [ "\$left" -lt $timeout_seconds ]; then
  echo "forced-order.sh: \${binary##*/}'s timeout is \${left}s, what the deadline leaves at its start less $deadline_margin s" >&2
  exec "\$binary" "\$@" "-test.timeout=\${left}s"
fi
exec "\$binary" "\$@"
EOF
  chmod +x "$work/capped"
  exec_flags=(-exec "$work/capped")
fi

# follow <runner> <package>...: runs the tests through <runner>, which writes go test -json's
# events, and prints Go's verbose output from them.
follow() {
  local runner=$1
  shift
  # Every package named must also run one. A package whose forced-order tests all skip would end
  # in `ok`: the script prints a FAIL line instead and fails the run.
  events_dir="$work"
  if [ -n "${RUNNER_TEMP:-}" ]; then
    events_dir="$RUNNER_TEMP/go-test-events"
    mkdir -p "$events_dir"
  fi
  events=$(mktemp --suffix=.jsonl "$events_dir/forced-order-XXXXXX")

  # Follow each package's events independently: another package's output may interrupt a line.
  # Merge stderr into the log outside the pipeline so it never enters the events file.
  {
    "$runner" "$@" |
      tee --output-error=exit "$events" |
      jq --unbuffered -nRj --arg tests "$tests" '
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
                    and ($event.Test // "" | test("^" + $tests + "[^/]*$")) then
                    .ran[$package] = true | emit($output; $package)
                  elif $event.Action == "output" and $event.Test == null
                    and ($output | test("^ok[[:blank:]]")) and (.ran[$package] | not) then
                    .refused += [$package]
                    | emit("FAIL\t\($package)\t(forced-order.sh: every \($tests) test of the package skipped, so none ran)\n"; null)
                  else emit($output; $package) end
              end
          end;
          if $line != null then .text
          elif .refused != [] then
            (start_line + "forced-order.sh: no \($tests) test ran in: \(.refused | join(" "))\n"),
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
}

# -binaries: each package's binary from the manifest a -build-only run wrote, by its directory.
if [ -n "$binaries" ]; then
  given_binaries=()
  given_imports=()
  given_dirs=()
  for package in "$@"; do
    dir="${package#./}"
    dir="${dir%/}"
    line="$(awk -F '\t' -v dir="$dir" '$3 == dir' "$binaries/manifest")"
    [ -n "$line" ] || die "-binaries $binaries holds no test binary of $package: build it with -build-only"
    IFS=$'\t' read -r binary import_path _ <<<"$line"
    given_binaries+=("$binaries/$binary")
    given_imports+=("$import_path")
    given_dirs+=("$module/$dir")
  done
  ENVOY_FORCED_ORDER_NATS_VERSION="$(cat "$binaries/nats-version")"
  export ENVOY_FORCED_ORDER_NATS_VERSION
  echo "forced-order.sh: test binaries of nats-server $ENVOY_FORCED_ORDER_NATS_VERSION, hooked, from $binaries, in $module" >&2

  # Every package named must declare a test of the prefix, as go test -list says for a build.
  undeclared=()
  for i in "${!given_binaries[@]}"; do
    listed="$(cd "${given_dirs[$i]}" && "${given_binaries[$i]}" -test.list "^$tests")" ||
      die "${given_imports[$i]}'s test binary could not list its tests: $listed"
    grep -q "^$tests" <<<"$listed" || undeclared+=("${given_imports[$i]}")
  done
  [ ${#undeclared[@]} -eq 0 ] || die "no $tests test in: ${undeclared[*]}"

  # Each binary in its package's directory, as go test runs it, through the launcher under a
  # deadline. Each binary's events go on to follow as they come, so the log shows the run as it
  # goes and keeps what came before a kill. jq flushes each line as it prints it, and a pipe keeps a
  # write of up to PIPE_BUF bytes whole, so another binary's lines do not split a short event.
  launch=()
  [ -z "${LEGION_DEADLINE_END:-}" ] || launch=("$work/capped")

  # given_verdicts <import path>: one binary's events from test2json, then a line with test2json's
  # exit status. A binary prints no `ok` or `FAIL` line of its package, so the verdict line is
  # written before the package's pass or fail event, where go test writes it. A binary that panics,
  # on its timeout among others, ends with no event of its package: its FAIL line then comes from
  # the exit status, and the run fails.
  # shellcheck disable=SC2329 # run_given_binaries runs it, and follow runs that by its name
  given_verdicts() {
    jq --unbuffered -nRr --arg package "$1" '
      foreach inputs as $line ({verdict: false, failed: false, out: []};
        ($line | fromjson? // null) as $event
        | if ($event | type) != "object" then .out = [$line]
          elif $event.ForcedOrderExit != null then
            if .verdict then .out = []
            else
              .failed = true
              | .out = [({Action: "output", Package: $package,
                  Output: "FAIL\t\($package)\t(forced-order.sh: the test binary exited \($event.ForcedOrderExit) with no verdict of its package)\n"} | tojson),
                ({Action: "fail", Package: $package} | tojson)]
            end
          elif $event.Test == null and ($event.Action == "pass" or $event.Action == "fail") then
            .verdict = true
            | .out = [({Action: "output", Package: $event.Package,
                Output: "\(if $event.Action == "pass" then "ok  " else "FAIL" end)\t\($event.Package)\t\($event.Elapsed // 0)s\n"} | tojson),
              ($event | tojson)]
          else .out = [$event | tojson] end;
        .out[], (if .failed then "" | halt_error(1) else empty end))'
  }

  # shellcheck disable=SC2329 # follow runs it by its name
  run_given_binaries() {
    local i pids=() status=0
    for i in "${!given_binaries[@]}"; do
      (
        (
          code=0
          (cd "${given_dirs[$i]}" &&
            exec "$binaries/test2json" -t -p "${given_imports[$i]}" ${launch[@]+"${launch[@]}"} "${given_binaries[$i]}" \
              -test.v=test2json -test.paniconexit0 -test.count=1 -test.timeout="$timeout" -test.run "^$tests") ||
            code=$?
          printf '{"ForcedOrderExit":%d}\n' "$code"
          exit "$code"
        ) | given_verdicts "${given_imports[$i]}"
      ) &
      pids+=("$!")
    done
    for i in "${!pids[@]}"; do
      wait "${pids[$i]}" || status=1
    done
    return "$status"
  }
  follow run_given_binaries "$@"
  exit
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

# The copy every go command of this script reads and may write in place of the repository's own
# files: a copy of the workspace file with absolute use paths, or of the module's go.mod and
# go.sum. Even reading the linked version can record checksums (a go.mod moved to a version whose
# checksums go.work.sum lacks), so that read goes to the copy too.
if [ -n "$in_workspace" ]; then
  cp "$workspace" "$work/go.work"
  [ ! -f "$workspace.sum" ] || cp "$workspace.sum" "$work/go.work.sum"
  for use in "${uses[@]}"; do
    go work edit -dropuse="$use" -use="$(cd "$workspace_dir" && cd "$use" && pwd)" "$work/go.work"
  done
  go_cmd=(env "GOWORK=$work/go.work" go)
  modflags=()
  build="a copy of $workspace"
else
  cp go.mod "$work/go.mod"
  [ ! -f go.sum ] || cp go.sum "$work/go.sum"
  go_cmd=(env GOWORK=off "GOFLAGS=${GOFLAGS:+$GOFLAGS }-mod=mod" go)
  modflags=(-modfile="$work/go.mod")
  build="a copy of $module/go.mod, with no workspace"
fi
flags=(${modflags[@]+"${modflags[@]}"} -tags odatrace -trimpath ${race:+"$race"})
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
export ENVOY_FORCED_ORDER_NATS_VERSION="v$server"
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
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
# the zip on every run. It is the fallback, for a version no cache holds (-server 2.10.29, which
# no build links). Both run from the work directory, where no go.mod is,
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
# the zip on every run. It is the fallback, for a version no cache holds (-server 2.15.3 or
# -server 2.10.29, which no build links). Both run from the work directory, where no go.mod is,
=======
# the zip on every run. It is the fallback, for a version no cache holds (-server 2.15.1 or
# -server 2.10.29, which no build links). Both run from the work directory, where no go.mod is,
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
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
  go work edit -replace="$nats_server=$copy" "$work/go.work"
else
  go mod edit -replace="$nats_server=$copy" "$work/go.mod"
fi
echo "forced-order.sh: nats-server v$server, hooked by $patch_dir, in $module, built in $build" >&2

# -build-only: each package's test binary, named as go test -c names it, and what -binaries reads
# beside them.
if [ -n "$build_only" ]; then
  "${go_cmd[@]}" test "${flags[@]}" -c -o "$build_only/" "$@" || die "go test -c could not build the test binaries"
  : >"$build_only/manifest"
  for package in "$@"; do
    dir="${package#./}"
    dir="${dir%/}"
    import_path="$("${go_cmd[@]}" list "${flags[@]}" -f '{{.ImportPath}}' "$package")" || die "go list could not read $package"
    binary="${import_path##*/}.test"
    [ -x "$build_only/$binary" ] || die "go test -c wrote no $binary for $import_path"
    printf '%s\t%s\t%s\n' "$binary" "$import_path" "$dir" >>"$build_only/manifest"
  done
  printf '%s\n' "$ENVOY_FORCED_ORDER_NATS_VERSION" >"$build_only/nats-version"
  # Go builds test2json on demand (go tool test2json) rather than shipping it in GOTOOLDIR.
  "${go_cmd[@]}" build -trimpath -o "$build_only/test2json" cmd/test2json || die "go build could not build test2json"
  echo "forced-order.sh: the test binaries of $# package(s) are in $build_only" >&2
  exit 0
fi

# Every package named must declare a test of the prefix: go test -list prints each matching name,
# then the package's own `ok` line, or a `?` line for a package with no test files.
"${go_cmd[@]}" test "${flags[@]}" ${exec_flags[@]+"${exec_flags[@]}"} -list "^$tests" "$@" >"$work/list" ||
  { cat "$work/list" >&2; die "go test -list failed"; }
empty="$(awk -v prefix="^$tests" '
  $0 ~ prefix { n++; next }
  /^ok[ \t]/ { if (n == 0) print $2; n = 0; seen++; next }
  /^\?[ \t]/ { print $2; n = 0; seen++; next }
  END { if (seen == 0) print "UNKNOWN: go test -list named no package" }
' "$work/list")"
[ -z "$empty" ] || die "no $tests test in: $empty"

run_forced_order_tests() {
  "${go_cmd[@]}" test -json "${flags[@]}" ${exec_flags[@]+"${exec_flags[@]}"} -count=1 -v -timeout "$timeout" -run "^$tests" "$@"
}

follow run_forced_order_tests "$@"
