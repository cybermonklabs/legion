#!/usr/bin/env bash
set -euo pipefail

here="$(cd "$(dirname "$0")" && pwd)"
envoy="$(dirname "$here")"
hooked="$envoy/internal/testnats/testdata/hooked"
nats_server='github.com/nats-io/nats-server/v2'
build_files=(build patch-sha256 module-sum reverted)
build_vars=(ENVOY_FORCED_ORDER_BUILD ENVOY_FORCED_ORDER_PATCH_SHA256 ENVOY_FORCED_ORDER_MODULE_SUM ENVOY_FORCED_ORDER_REVERTED)

die() {
  echo "forced-order.sh: $*" >&2
  exit 1
}

plan=""
plan_value() { sed -n "s/^$1: //p" <<<"$plan"; }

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
  echo "usage: forced-order.sh [-C <module dir>] [-server 2.15.4|2.10.29 | -build linked|without-fix] [-drop <hold point>]... [-timeout <duration>] [-run <pattern> | -tests <prefix> | -tests <test>/<subtest path>] [-count <n>] [-norace] [-compile <dir> | -build-only <dir> | -binaries <dir>] <package>..." >&2
  echo "       forced-order.sh [-C <module dir>] [-server 2.15.4|2.10.29] [-drop <hold point>]... -prepare <empty dir>" >&2
  exit 2
}

module="$envoy"
server=""
output=""
drops=()
run=""
count=1
preparing=""
prepare=""
tests=""
race=-race
build_only=""
binaries=""
which_build=""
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
    -build)
      [ $# -ge 2 ] || usage
      case "$2" in
        linked | without-fix) ;;
        *) die "-build '$2' names neither build of the two-build window: give linked or without-fix" ;;
      esac
      which_build="$2"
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
      [[ "$2" =~ ^\^TestForcedOrder[A-Za-z0-9_]*\$?(/.*)?$ ]] ||
        die "-run $2 does not start with ^TestForcedOrder and the rest of one test name (letters, digits or underscores, an optional \$, then any /<subtest pattern>), so it could select a test that holds nothing"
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
    -tests)
      [ $# -ge 2 ] || usage
      [[ "$2" =~ ^Test[A-Za-z0-9_]*(/[A-Za-z0-9_-]+)*$ ]] ||
        die "-tests '$2' is no test-name prefix and no test with a subtest path: give Test followed by letters, digits or underscores, then any /<subtest> of letters, digits, underscores or hyphens"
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
if [ -n "$run" ] && [ -n "$tests" ]; then
  die "-run and -tests both select tests: give one of them"
fi
tests="${tests:-TestForcedOrder}"
ran_test="^$tests"'[^/]*$'
not_ran="no $tests test of the package ran: each skipped, or none matched"
if [ -n "$run" ] && [ "$run" != "^$tests" ]; then
  not_ran="-run $run selected no test of the package that ran"
  case "$run" in
    */*) ran_test="^$tests"'[^/]*/' ;;
  esac
fi
if [ -n "$preparing" ]; then
  [ $# -eq 0 ] || usage
  [ -z "$output" ] && [ -z "$build_only" ] && [ -z "$binaries" ] || usage
  [ -d "$prepare" ] || die "-prepare '$prepare' names no directory"
  IFS= read -r -d '' resolved < <(realpath -ez -- "$prepare") ||
    die "-prepare '$prepare': cannot resolve directory"
  prepare="$resolved"
  # Refuse existing destinations before any write can follow a link.
  first_entry="$(find "$prepare" -mindepth 1 -maxdepth 1 -print -quit)" ||
    die "-prepare '$prepare': cannot read directory"
  [ -z "$first_entry" ] || die "-prepare '$prepare' must be empty"
else
  [ $# -ge 1 ] || usage
fi
[ -z "$output" ] || { [ -z "$build_only" ] && [ -z "$binaries" ]; } ||
  die "-compile, -build-only and -binaries are three runs: give one of them"
[ -z "$build_only" ] || [ -z "$binaries" ] ||
  die "-build-only and -binaries are two runs: build the test binaries with one and run them with the other"
[ -z "$which_build" ] || [ -z "$server" ] ||
  die "-server $server runs a stock release, outside the two-build window, so it takes no -build"
[ -z "$which_build" ] || { [ -z "$output" ] && [ -z "$preparing" ]; } ||
  die "-build hands its build to the run, or to the -build-only directory -binaries runs, so -compile and -prepare take none"
unset "${build_vars[@]}"
if [ -n "$binaries" ]; then
  [ -z "$server" ] && [ -z "$which_build" ] && [ ${#drops[@]} -eq 0 ] && [ -n "$race" ] ||
    die "-binaries runs test binaries built already: -server, -build, -drop and -norace belong to the -build-only run that built them"
  if [ -n "${TEST_SRCDIR:-}" ]; then
    if [[ $binaries != /* ]]; then
      binaries="$TEST_SRCDIR/_main/$binaries"
    fi
    export TMPDIR="${TEST_TMPDIR:?Bazel sets TEST_TMPDIR}"
    GO_TEST_TIMEOUT="${GO_TEST_TIMEOUT:-${TEST_TIMEOUT:?Bazel sets TEST_TIMEOUT}s}"
    unset RUNNER_TEMP
  fi
  binaries="$(cd "$binaries" && pwd)" || die "-binaries $binaries names no directory"
  if [ -f "$binaries/plan" ]; then plan="$(cat "$binaries/plan")"; fi
  [ -f "$binaries/manifest" ] || [ "$(plan_value window)" != closed ] ||
    die "-binaries $binaries holds no build: the head is outside the two-build window ($(plan_value why)), so no build without the fix runs"
  [ -f "$binaries/manifest" ] && [ -f "$binaries/nats-version" ] && [ -x "$binaries/test2json" ] ||
    die "-binaries $binaries holds no manifest, nats-version and test2json: build them with -build-only"
  [ -n "$plan" ] || [ ! -f "$binaries/build" ] ||
    die "-binaries $binaries holds a build value and no plan, which says what identity its build records: build it again with -build-only"
  recorded=()
  if [ "$(plan_value window)" = open ]; then
    recorded=(build)
    if grep -qx without-fix "$binaries/build" 2>/dev/null; then
      case "$(plan_value without-fix)" in
        reverse-member) recorded+=(patch-sha256) ;;
        last-release) recorded+=(module-sum) ;;
        reverted-release) recorded+=(module-sum reverted) ;;
        *) die "-binaries $binaries holds a build without the fix made by $(plan_value without-fix), which forced-order.sh does not make" ;;
      esac
    fi
  fi
  for file in ${recorded[@]+"${recorded[@]}"}; do
    [ -s "$binaries/$file" ] ||
      die "-binaries $binaries holds no $file, which the build its plan decides records: build it again with -build-only"
  done
fi
top_pattern="^$tests"
run_pattern="^$tests"
if [[ $tests == */* ]]; then
  top_pattern="^${tests%%/*}\$"
  run_pattern="$top_pattern"
  IFS=/ read -r -a subtests <<<"${tests#*/}"
  for subtest in "${subtests[@]}"; do
    run_pattern+="/^$subtest\$"
  done
fi
if [[ $tests == */* ]]; then
  ran_test="^$tests(/.*)?\$"
fi
run="${run:-$run_pattern}"
timeout="${GO_TEST_TIMEOUT:-10m}"
deadline_margin=60
if [ -n "${LEGION_DEADLINE_END:-}" ]; then
  timeout_seconds="$(go_seconds "$timeout")" ||
    die "-timeout $timeout is not whole hours, minutes and seconds (12m, 1h30m), so it cannot be held within the deadline"
fi
[ -n "$binaries" ] || command -v patch >/dev/null || die "patch(1) is not installed, and the hooks are a patch"
command -v jq >/dev/null || die "jq is not installed, and the script reads go's JSON with it"

cd "$module"
cleanup() {
  rm -rf -- "$work"
}
if [ -n "$preparing" ]; then
  work="$prepare"
else
  work="$(mktemp -d)"
  trap cleanup EXIT
fi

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

follow() {
  local runner=$1
  shift
  events_dir="$work"
  if [ -n "${RUNNER_TEMP:-}" ]; then
    events_dir="$RUNNER_TEMP/go-test-events"
    mkdir -p "$events_dir" || return
  fi
  events=$(mktemp --suffix=.jsonl "$events_dir/forced-order-XXXXXX") || return

  {
    "$runner" "$@" |
      tee --output-error=exit "$events" |
      jq --unbuffered -nRj --arg tests "$tests" --arg ran_test "$ran_test" --arg not_ran "$not_ran" '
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
            (start_line + "forced-order.sh: no \($tests) test ran in: \(.refused | join(" "))\n"),
            ("" | halt_error(1))
          else empty end
        )
      ' || {
      statuses=("${PIPESTATUS[@]}")
      for status in "${statuses[@]}"; do
        if [ "$status" -ne 0 ]; then
          return "$status"
        fi
      done
    }
  } 2>&1
}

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
  for i in "${!build_files[@]}"; do
    if [ -f "$binaries/${build_files[$i]}" ]; then
      export "${build_vars[$i]}=$(cat "$binaries/${build_files[$i]}")"
    fi
  done
  echo "forced-order.sh: test binaries of nats-server $ENVOY_FORCED_ORDER_NATS_VERSION, hooked${ENVOY_FORCED_ORDER_BUILD:+, build $ENVOY_FORCED_ORDER_BUILD}, from $binaries, in $module" >&2

  undeclared=()
  for i in "${!given_binaries[@]}"; do
    listed="$(cd "${given_dirs[$i]}" && "${given_binaries[$i]}" -test.list "$top_pattern")" ||
      die "${given_imports[$i]}'s test binary could not list its tests: $listed"
    grep -q -- "$top_pattern" <<<"$listed" || undeclared+=("${given_imports[$i]}")
  done
  [ ${#undeclared[@]} -eq 0 ] || die "no $tests test in: ${undeclared[*]}"

  launch=()
  [ -z "${LEGION_DEADLINE_END:-}" ] || launch=("$work/capped")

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
              -test.v=test2json -test.paniconexit0 -test.count="$count" -test.timeout="$timeout" -test.run "$run") ||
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
  status=0
  follow run_given_binaries "$@" || status=$?
  "$here/go-test-report.sh" "$status" "${events:-/dev/null}" || status=$((status == 0 ? 1 : status))
  exit "$status"
fi

module_file="$(GOWORK=off go env GOMOD)" ||
  die "go env GOMOD could not find the module that owns $module"
[ -f "$module_file" ] || die "$module has no owning go.mod"
module_root="$(dirname "$module_file")"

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
    [ "$(cd "$workspace_dir" && cd "$use" && pwd)" != "$module_root" ] || in_workspace=1
  done <"$work/uses"
  [ -n "$in_workspace" ] || die "$workspace names no use path that is $module_root"
  path_replaces="$(jq '[(.Replace // [])[] | select(.New.Version == null)] | length' "$work/workspace.json")" ||
    die "jq could not read the replaces of $workspace"
  [ "$path_replaces" = 0 ] ||
    die "$workspace replaces $path_replaces module(s) with a directory, which the copy of it cannot carry"
fi
[ -z "$preparing" ] || [ -n "$in_workspace" ] ||
  die "-prepare prints a workspace file, and $module builds with no workspace"

if [ -n "$in_workspace" ]; then
  workfile="$work/go.work"
  # A build action's source tree is read-only, and go work edit exits 0 when it cannot write its file.
  install -m 644 "$workspace" "$workfile"
  [ ! -f "$workspace.sum" ] || install -m 644 "$workspace.sum" "$workfile.sum"
  for use in "${uses[@]}"; do
    go work edit -dropuse="$use" -use="$(cd "$workspace_dir" && cd "$use" && pwd)" "$workfile"
  done
  go_cmd=(env "GOWORK=$workfile" go)
  modflags=()
  build="a copy of $workspace"
else
  cp "$module_file" "$work/go.mod"
  [ ! -f "$module_root/go.sum" ] || cp "$module_root/go.sum" "$work/go.sum"
  go_cmd=(env GOWORK=off "GOFLAGS=${GOFLAGS:+$GOFLAGS }-mod=mod" go)
  modflags=(-modfile="$work/go.mod")
  build="a copy of $module_file, with no workspace"
fi
tags=odatrace
if [ "$module" = "$envoy" ]; then
  tags=odatrace,testhooks
fi
flags=(${modflags[@]+"${modflags[@]}"} -tags "$tags" -trimpath ${race:+"$race"})
listed="$("${go_cmd[@]}" list ${modflags[@]+"${modflags[@]}"} -m \
  -f '{{.Version}}{{with .Replace}} {{or .Version "-"}} {{.Path}}{{end}}' "$nats_server")" ||
  die "go list could not read the nats-server version $build links"
read -r linked replaced_version replaced_path <<<"$listed"
[ "$replaced_version" != - ] ||
  die "$module's build replaces $nats_server with the directory $replaced_path: the hooks patch a released module, so a nats-server replaced by a directory is refused"

fetch() {
  local listing gomod
  fetched_dir=""
  fetched_sum=""
  listing="$(cd "$work" && GOWORK=off go list -m -json "$1" 2>/dev/null)" || listing=""
  if [ -n "$listing" ]; then
    fetched_dir="$(jq -r '.Dir // empty' <<<"$listing")"
    gomod="$(jq -r '.GoMod // empty' <<<"$listing")"
    if [ -n "$gomod" ] && [ -f "${gomod%.mod}.ziphash" ]; then
      fetched_sum="$(cat "${gomod%.mod}.ziphash")"
    fi
  fi
  if [ -z "$fetched_dir" ] || [ ! -d "$fetched_dir" ]; then
    (cd "$work" && GOWORK=off go mod download -json "$1") >"$work/download.json" ||
      die "go mod download could not fetch $1"
    fetched_dir="$(jq -r '.Dir // empty' "$work/download.json")" || die "jq could not read go mod download's answer"
    fetched_sum="$(jq -r '.Sum // empty' "$work/download.json")"
  fi
  [ -n "$fetched_dir" ] && [ -d "$fetched_dir" ] || die "neither go list -m nor go mod download found a source for $1"
}

release_of() {
  local release
  release="$(sed -n '/^\(const[[:space:]]\{1,\}\)\{0,1\}[[:space:]]*VERSION[[:space:]]*=/{s/^[^"]*"\([^"]*\)".*$/\1/p;q;}' "$1/server/const.go")"
  [ -n "$release" ] && echo "$release"
}

run_plan() {
  local root
  root="$(cd "$envoy/../.." && pwd)"
  if [ -n "${FORCED_ORDER_PLAN:-}" ]; then
    "$FORCED_ORDER_PLAN" -root "$root" "$@" 2>"$work/plan.err"
  else
    (cd "$envoy" && go run ./internal/lastseqfault/window/cmd/plan -root "$root" "$@") 2>"$work/plan.err"
  fi
}

applies() {
  patch --dry-run --batch --forward --fuzz=0 --no-backup-if-mismatch --quiet -p1 -d "$copy" <"$1" >/dev/null 2>&1
}

reverse() {
  patch "${@:2}" --batch --forward --reverse --fuzz=0 --no-backup-if-mismatch --quiet -p1 -d "$copy" <"$1" >/dev/null 2>&1
}

select_set() {
  local set sets=() fits=() misfits=()
  [ -d "$hooks_dir" ] || die "no hooks for nats-server $base: $hooks_dir does not exist"
  for set in "$hooks_dir" "$hooks_dir"/*/; do
    set="${set%/}"
    if [ -f "$set/server.patch" ]; then sets+=("$set"); fi
  done
  [ ${#sets[@]} -gt 0 ] || die "no hooks for nats-server $base: $hooks_dir holds no server.patch, at its top or in a subdirectory"
  for set in "${sets[@]}"; do
    if [ ! -f "$set/zz_measure_write.go" ]; then
      misfits+=("$set holds no zz_measure_write.go")
      continue
    fi
    if grep -q lastSeqLocked "$set/server.patch"; then
      if ! grep -qxF '/*lastSeqLocked' "$set/zz_measure_write.go"; then
        misfits+=("$set hooks lastSeqLocked, and its zz_measure_write.go holds no copy of it")
        continue
      fi
      sed -n '/^\/\*lastSeqLocked$/,/^lastSeqLocked\*\/$/{/^\/\*lastSeqLocked$/d;/^lastSeqLocked\*\/$/d;p;}' \
        "$set/zz_measure_write.go" >"$work/lastSeqLocked.copy"
      awk '/^func \([^)]*\) lastSeqLocked\(/ { found = 1 } found { print } found && /^}$/ { exit }' \
        "$copy/server/filestore.go" >"$work/lastSeqLocked"
      if [ "$(sha256sum <"$work/lastSeqLocked.copy")" != "$(sha256sum <"$work/lastSeqLocked")" ]; then
        misfits+=("$set: its lastSeqLocked copy differs from the lastSeqLocked of $copy_module")
        continue
      fi
    fi
    if ! applies "$set/server.patch"; then
      misfits+=("$set: its server.patch does not apply to $copy_module with --fuzz=0")
      continue
    fi
    fits+=("$set")
  done
  case ${#fits[@]} in
    1) patch_dir="${fits[0]}" ;;
    0) die "no hook set of nats-server $base fits $copy_module, and a module with no hooks that apply is never run unhooked: $(printf '%s; ' "${misfits[@]}")" ;;
    *) die "more than one hook set of nats-server $base fits $copy_module: ${fits[*]}" ;;
  esac
}

if [ -n "$server" ]; then
  source_module="$nats_server@v$server"
else
  source_module="$nats_server@$linked"
  [ -z "$replaced_version" ] || source_module="$replaced_path@$replaced_version"
fi
fetch "$source_module"
source_dir="$fetched_dir"
copy_module="$source_module"
copy_dir="$fetched_dir"
copy_sum="$fetched_sum"

plan_window=""
without_fix=""
if [ -n "$which_build" ]; then
  plan="$(run_plan -source "$source_dir")" || die "the head's files decide no plan of its two builds: $(cat "$work/plan.err")"
  plan_window="$(plan_value window)"
  [ "$plan_window" = open ] || [ "$plan_window" = closed ] || die "the planner printed no window: $plan"
  [ "$(plan_value linked)" = "$source_module" ] ||
    die "the plan reads $(plan_value linked) as the module build (1) copies, and $module's build links $source_module"
  release="$(release_of "$source_dir")" || die "$source_module's server/const.go declares no VERSION"
  [ "$(plan_value release)" = "$release" ] ||
    die "the plan reads $(plan_value release) as the release Envoy links, and $source_module's server/const.go declares $release"
  if [ "$which_build" = without-fix ]; then
    if [ "$plan_window" = closed ]; then
      echo "forced-order.sh: the head is outside the two-build window ($(plan_value why)), so no build without the fix runs" >&2
      if [ -n "$build_only" ]; then
        rm -f -- "$build_only/manifest" "$build_only/nats-version" "$build_only/source-digest" "${build_files[@]/#/$build_only/}"
        printf '%s\n' "$plan" >"$build_only/plan"
      fi
      exit 0
    fi
    without_fix="$(plan_value without-fix)"
    copy_module="$(plan_value without-fix-module)"
    run_plan -source "$source_dir" -without-fix "$copy_module" >/dev/null ||
      die "the plan refuses $copy_module as its build without the fix: $(cat "$work/plan.err")"
    if [ "$copy_module" != "$source_module" ]; then
      fetch "$copy_module"
      copy_dir="$fetched_dir"
      copy_sum="$fetched_sum"
    fi
  fi
fi

copy="$work/nats-server"
cp -R "$copy_dir" "$copy"
chmod -R u+w "$copy"
base="$(release_of "$copy")" || die "$copy_dir ($copy_module) declares no VERSION in its server/const.go"
[ -z "$server" ] || [ "$base" = "$server" ] ||
  die "$copy_dir ($copy_module) is not nats-server $server: its server/const.go declares VERSION $base"
hooks_dir="$hooked/v$base"
member_patch="$hooks_dir/loadlastseq-fix.patch"

case "$without_fix" in
  "") ;;
  reverse-member)
    [ -s "$member_patch" ] ||
      die "build (2) of the cut $(plan_value cut) is the cut with the fix's member reversed, and $member_patch, the member's own diff, is missing or empty"
    reverse "$member_patch" ||
      die "the reverse of $member_patch does not apply with --fuzz=0 to $copy_module, so the cut is refused until its pull request updates the patch"
    ENVOY_FORCED_ORDER_PATCH_SHA256="$(sha256sum <"$member_patch")"
    export ENVOY_FORCED_ORDER_PATCH_SHA256="${ENVOY_FORCED_ORDER_PATCH_SHA256%% *}"
    ;;
  last-release | reverted-release)
    [ -n "$copy_sum" ] || die "neither the module cache nor go mod download gives the module sum of $copy_module, which build (2) records"
    export ENVOY_FORCED_ORDER_MODULE_SUM="$copy_sum"
    if [ "$without_fix" = reverted-release ]; then
      [ -s "$hooks_dir/revert.patch" ] && [ -s "$hooks_dir/revert.commits" ] ||
        die "build (2) of nats-server $base reverts the commits its tag brings the fix in, and $hooks_dir holds no revert.patch and revert.commits, or an empty one"
      ! grep -qvxE '[0-9a-f]{40}' "$hooks_dir/revert.commits" ||
        die "$hooks_dir/revert.commits holds a line that is no commit's 40 hex digits"
      reverse "$hooks_dir/revert.patch" ||
        die "the reverse of $hooks_dir/revert.patch does not apply with --fuzz=0 to $copy_module"
      ENVOY_FORCED_ORDER_REVERTED="$(paste -sd , "$hooks_dir/revert.commits")"
      export ENVOY_FORCED_ORDER_REVERTED
    fi
    ;;
  *) die "the plan makes its build without the fix by $without_fix, which forced-order.sh does not make" ;;
esac

if [ "$which_build" = linked ] && [ "$(plan_value source-read)" = yes ]; then
  [ -s "$member_patch" ] ||
    die "the record of the cut $(plan_value cut) is read against the source of $copy_module, and $member_patch, the fix member's own diff that reads it, is missing or empty"
  reversed=0
  reverse "$member_patch" --dry-run || reversed=$?
  case "$(plan_value member):$reversed" in
    yes:0) ;;
    no:1)
      applies "$member_patch" ||
        die "the record of the cut $(plan_value cut) says that it does not carry the fix's member, and nothing shows that $copy_module lacks it: neither $member_patch nor its reverse applies with --fuzz=0, so the cut is refused until its pull request updates the patch"
      ;;
    no:0) die "the record of the cut $(plan_value cut) says that it does not carry the fix's member, and $copy_module carries it: the reverse of $member_patch applies with --fuzz=0" ;;
    yes:1) die "the record of the cut $(plan_value cut) says that it carries the fix's member, and $copy_module does not: the reverse of $member_patch, the member's own diff, does not apply with --fuzz=0" ;;
    *) die "patch could not read $member_patch (exit $reversed), so nothing holds the record of the cut $(plan_value cut) to the source of $copy_module" ;;
  esac
fi

select_set
patch --batch --forward --fuzz=0 --no-backup-if-mismatch --quiet -p1 -d "$copy" <"$patch_dir/server.patch" ||
  die "$patch_dir/server.patch does not apply to $copy_module's own files"
cp "$hooked/zz_measure.go" "$copy/server/zz_measure.go"
cp "$patch_dir/zz_measure_write.go" "$copy/server/zz_measure_write.go"

points="$({
  sed -n 's/^+\([^+].*\)$/\1/p' "$patch_dir/server.patch"
  cat "$patch_dir/zz_measure_write.go"
} | grep -E 'measure[A-Za-z]*\(' | grep -oE '"[a-z]+\.[A-Za-z]+"' | tr -d '"' | sort -u)" ||
  die "$patch_dir names no hook point"
for point in ${drops[@]+"${drops[@]}"}; do
  grep -qxF -- "$point" <<<"$points" ||
    die "-drop $point: no hook of nats-server $base reports \"$point\"; its points are $(paste -sd ' ' <<<"$points")"
done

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

digest="$(cd "$copy" && find . -type f -print0 | LC_ALL=C sort -z | xargs -0 sha256sum | sha256sum)" ||
  die "the hooked source tree of $copy_module could not be read for its digest"
digest="${digest%% *}"
printf '// Code generated by forced-order.sh. DO NOT EDIT.\n\npackage server\n\nconst measureSourceDigest = "%s"\n' \
  "$digest" >"$copy/server/zz_measure_digest.go"

export ENVOY_FORCED_ORDER_NATS_VERSION="${copy_module##*@}"
if [ "$plan_window" = open ]; then
  export ENVOY_FORCED_ORDER_BUILD="$which_build"
fi

if [ -n "$in_workspace" ]; then
  go work edit -replace="$nats_server=./nats-server" "$workfile"
else
  go mod edit -replace="$nats_server=$copy" "$work/go.mod"
fi
echo "forced-order.sh: nats-server v$base ($copy_module), hooked by $patch_dir, source digest $digest${ENVOY_FORCED_ORDER_BUILD:+, build $ENVOY_FORCED_ORDER_BUILD}, in $module, built in $build" >&2
if [ -n "$preparing" ]; then
  echo "GOWORK=$workfile"
  exit 0
fi

if [ -n "$output" ]; then
  mkdir -p "$output"
  "${go_cmd[@]}" test "${flags[@]}" -c -buildvcs=false -o "$output/" "$@"
  exit
fi

if [ -n "$build_only" ]; then
  rm -f -- "$build_only/plan" "$build_only/source-digest" "${build_files[@]/#/$build_only/}"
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
  printf '%s\n' "$digest" >"$build_only/source-digest"
  [ -z "$plan" ] || printf '%s\n' "$plan" >"$build_only/plan"
  for i in "${!build_files[@]}"; do
    value="${!build_vars[$i]:-}"
    [ -z "$value" ] || printf '%s\n' "$value" >"$build_only/${build_files[$i]}"
  done
  "${go_cmd[@]}" build -trimpath -o "$build_only/test2json" cmd/test2json || die "go build could not build test2json"
  echo "forced-order.sh: the test binaries of $# package(s) are in $build_only" >&2
  exit 0
fi

"${go_cmd[@]}" test "${flags[@]}" ${exec_flags[@]+"${exec_flags[@]}"} -list "$top_pattern" "$@" >"$work/list" ||
  { cat "$work/list" >&2; die "go test -list failed"; }
empty="$(awk -v prefix="$top_pattern" '
  $0 ~ prefix { n++; next }
  /^ok[ \t]/ { if (n == 0) print $2; n = 0; seen++; next }
  /^\?[ \t]/ { print $2; n = 0; seen++; next }
  END { if (seen == 0) print "UNKNOWN: go test -list named no package" }
' "$work/list")"
[ -z "$empty" ] || die "no $tests test in: $empty"

run_forced_order_tests() {
  "${go_cmd[@]}" test -json "${flags[@]}" ${exec_flags[@]+"${exec_flags[@]}"} -count="$count" -v -timeout "$timeout" -run "$run" "$@"
}

follow run_forced_order_tests "$@"
