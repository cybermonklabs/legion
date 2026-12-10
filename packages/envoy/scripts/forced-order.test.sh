#!/usr/bin/env bash
# packages/envoy/scripts/forced-order.test.sh: fifteen cases for refusals, -download, events and
# verdicts. Each refusal case requires a non-zero exit and its own message, with nothing printed
# past the refusal. A stand-in that fails earlier must fail each refusal case, and a -download
# that stops after the read of nats-server's tree must fail download-build. The summary and
# interleaved cases use a temporary Go module. Needs internal/testnats/hooktest/skiponly/.
set -u
here="$(cd "$(dirname "$0")" && pwd)"
envoy="$(dirname "$here")"
out="$(mktemp -d)"
trap 'rm -rf -- "$out"' EXIT
failed=0

# The stand-in: a line forced-order.sh prints when go mod download fails, and its exit status.
early="$out/early-failure.sh"
cat >"$early" <<'EOF'
#!/usr/bin/env bash
echo "forced-order.sh: go mod download could not fetch github.com/nats-io/nats-server/v2@v2.15.1" >&2
exit 1
EOF
chmod +x "$early"

# judge <script> <log> <message> <absent> <args...>: whether <script> <args...>, run in packages/envoy,
# exits non-zero, prints <message> (fixed text) and prints no line matching <absent> (grep -E). It
# prints why.
judge() {
  local script=$1 log=$2 message=$3 absent=$4 code=0
  shift 4
  (cd "$envoy" && RUNNER_TEMP="$out/runner" "$script" "$@") >"$log" 2>&1 || code=$?
  if [ "$code" -eq 0 ]; then
    echo "exit 0, want a refusal"
    return 1
  fi
  if ! grep -qF -- "$message" "$log"; then
    echo "exit $code without the refusal's message \"$message\"; its last line: $(tail -n 1 "$log")"
    return 1
  fi
  if grep -qE -- "$absent" "$log"; then
    echo "exit $code, but the output holds /$absent/: $(grep -E -- "$absent" "$log" | head -n 1)"
    return 1
  fi
  echo "exit $code: $(grep -F -- "$message" "$log" | head -n 1)"
}

# refused <name> <message> <absent> <args...>
refused() {
  local name=$1 message=$2 absent=$3 why
  shift 3
  if why="$(judge "$early" "$out/$name.control" "$message" "$absent" "$@")"; then
    echo "FAIL $name: the case passes a run that fails early for another reason ($why)"
    failed=$((failed + 1))
    return
  fi
  echo "control $name: a run that fails early for another reason fails the case ($why)"
  if why="$(judge scripts/forced-order.sh "$out/$name" "$message" "$absent" "$@")"; then
    echo "PASS $name: $why"
  else
    echo "FAIL $name: $why: forced-order.sh $*"
    failed=$((failed + 1))
  fi
}

# A package whose forced-order tests all skip runs no forced-order test.
refused skip-only 'forced-order.sh: no TestForcedOrder test ran in: github.com/sjawhar/envoy/internal/testnats/hooktest/skiponly' \
  '^ok[[:space:]]' ./internal/testnats/hooktest/skiponly/
# -drop names a hold point; a name that is none is refused before any line of nats-server is cut
# and before the build, so a control never "fails" on a compile error.
refused drop-not-a-point 'forced-order.sh: -drop stream: no hook of nats-server ' \
  'dropped [0-9]+ hook line|^# github.com/nats-io/nats-server' -drop stream ./internal/testnats/hooktest/
# -server with an empty value is no version, not the default.
refused server-empty "forced-order.sh: -server '' names no version" \
  '^=== RUN' -server '' ./internal/testnats/hooktest/
# -timeout with an empty value is no duration, not go test's 10 minutes.
refused timeout-empty "forced-order.sh: -timeout '' names no duration" \
  '^=== RUN' -timeout '' ./internal/testnats/hooktest/
# -C with an empty value names no module, not the caller's directory.
refused c-empty "forced-order.sh: -C '' names no module directory" \
  '^=== RUN' -C '' ./internal/testnats/hooktest/
# A module whose go.mod replaces nats-server requires one version and links another, and the
# hooked copy would take the replacement's place: the script refuses it rather than hook the
# version the requirement names. The fixture replaces it with a local module, so no go command
# needs the network; its directory is not named for the case, whose log is $out/<case name>. It
# is a module with no workspace, so the case runs with GOWORK=off: a go.work in a directory above
# $TMPDIR would otherwise take it in, and the script would refuse that workspace instead.
mkdir -p "$out/replacing-module/fork"
printf 'module github.com/nats-io/nats-server/v2\n\ngo 1.21\n' >"$out/replacing-module/fork/go.mod"
printf 'module example.com/replaced\n\ngo 1.21\n\nrequire github.com/nats-io/nats-server/v2 v2.15.1\n\nreplace github.com/nats-io/nats-server/v2 => ./fork\n' \
  >"$out/replacing-module/go.mod"
GOWORK=off refused replaced 'replaces github.com/nats-io/nats-server/v2 with ./fork' \
  '^forced-order.sh: nats-server v[0-9]' -C "$out/replacing-module" .

# -download, which a CI step runs under retry_fetch before the step that tests: it reads
# nats-server's tree, hooks a copy of it, replaces nats-server with the copy, downloads every
# module of the build that replace makes, and stops there, and a failed read or download fails
# it. A stand-in go first on PATH writes the first three words of each go command it is asked for
# to a log and runs the real go, except in three cases: `go test`, which no -download run may
# reach, is refused; the tree's two reads, `go list -m -json` and `go mod download -json`, fail
# when the case asks (tree), as a proxy answering 504 makes them for a module no cache holds, or
# fail as go 1.27.3 does for a version no source has (json): `go mod download -json` then writes
# its error into the JSON on standard output and nothing on standard error; and
# so does the build's download, `go mod download` of `all`, when the case asks (build). Before the
# build's download it logs whether the build that download reads replaces nats-server with a
# hooked copy, a directory that holds the hooks' zz_measure.go: a download of the build without
# the replace fetches none of the releases a hooked version raises. So a run that falls through
# into the build, one that stops before the read, one that stops before the replace or the
# build's download, one whose download reads another build, and one that passes over a failed
# read or download each fail a case.
realgo="$(command -v go)"
mkdir -p "$out/go-stand-in"
cat >"$out/go-stand-in/go" <<EOF
#!/usr/bin/env bash
args=("\$@") chdir=()
if [ "\${args[0]:-}" = -C ]; then
  chdir=("\${args[@]:0:2}")
  args=("\${args[@]:2}")
fi
printf '%s\n' "\${args[*]:0:3}" >>"\$GO_STAND_IN_LOG"
if [ "\${args[0]:-}" = test ]; then
  echo "go stand-in: no -download run may reach go test" >&2
  exit 1
fi
kind=""
if [ "\${args[*]:0:3}" = 'list -m -json' ] || [ "\${args[*]:0:3}" = 'mod download -json' ]; then
  kind=tree
elif [ "\${args[*]:0:2}" = 'mod download' ] && [ "\${args[-1]}" = all ]; then
  kind=build
fi
if [ -n "\$kind" ] && [ "\${GO_STAND_IN_FAIL:-}" = "\$kind" ]; then
  echo "go: the module proxy answered 504 Gateway Timeout (the go stand-in)" >&2
  exit 1
fi
if [ "\$kind" = tree ] && [ "\${GO_STAND_IN_FAIL:-}" = json ]; then
  if [ "\${args[*]:0:3}" = 'mod download -json' ]; then
    module="\${args[-1]}"
    printf '{\n\t"Path": "%s",\n\t"Version": "%s",\n\t"Error": "%s: invalid version: unknown revision %s"\n}\n' \\
      "\${module%@*}" "\${module#*@}" "\$module" "\${module#*@}"
  fi
  exit 1
fi
if [ "\$kind" = build ]; then
  # The module flags between \`mod download\` and \`all\`, such as -modfile, name the build too.
  copy="\$("$realgo" "\${chdir[@]}" list -m -f '{{with .Replace}}{{.Path}}{{end}}' "\${args[@]:2:\${#args[@]}-3}" github.com/nats-io/nats-server/v2)"
  if [ -n "\$copy" ] && [ -f "\$copy/server/zz_measure.go" ]; then
    echo "download of the build: nats-server is a hooked copy" >>"\$GO_STAND_IN_LOG"
  else
    echo "download of the build: nats-server is no hooked copy (\${copy:-not replaced})" >>"\$GO_STAND_IN_LOG"
  fi
fi
exec "$realgo" "\$@"
EOF
chmod +x "$out/go-stand-in/go"

# download <name> <script> <fail: tree, build or empty>: runs <script> -download through the
# stand-in, and prints its exit status.
download() {
  local name=$1 script=$2 code=0
  : >"$out/$name.go"
  (cd "$envoy" && PATH="$out/go-stand-in:$PATH" GO_STAND_IN_LOG="$out/$name.go" GO_STAND_IN_FAIL=$3 \
    "$script" -download ./internal/testnats/hooktest/) >"$out/$name" 2>&1 || code=$?
  echo "$code"
}

# steps <name>: the steps of -download the stand-in's log shows, in order: read (the tree's read),
# replace (nats-server's, in the copy of go.work or go.mod), hooked-build or other-build (the
# build's download, and whether that build holds the hooked copy), and test.
steps() {
  awk '
    $0 == "list -m -json" || $0 == "mod download -json" { step = "read" }
    /^(work|mod) edit -replace=github\.com\/nats-io\/nats-server\/v2=/ { step = "replace" }
    $0 == "download of the build: nats-server is a hooked copy" { step = "hooked-build" }
    /^download of the build: nats-server is no hooked copy/ { step = "other-build" }
    /^test( |$)/ { step = "test" }
    step != "" && step != last { printf "%s%s", (n++ ? " " : ""), step; last = step }
    { step = "" }
  ' "$out/$1.go"
}

# download_only <name> <exit status>: why the run fails the download-only case, or nothing. The
# case: -download exits 0, asked go for the read of the tree (`go list -m -json`, then `go mod
# download` where no cache holds the tree) and for no go test, and says what is in the cache.
download_only() {
  local name=$1 code=$2
  if [ "$code" -ne 0 ]; then
    echo "exit $code, want 0; its last line: $(tail -n 1 "$out/$name")"
  elif ! grep -qx 'list -m -json' "$out/$name.go"; then
    echo "exit 0, but it asked go for no read of the tree (it asked: $(paste -sd , "$out/$name.go"))"
  elif grep -q '^test' "$out/$name.go"; then
    echo "exit 0, but it asked go for a test"
  elif ! grep -qF 'forced-order.sh: -download: nats-server v' "$out/$name"; then
    echo "exit 0 without the -download line; its last line: $(tail -n 1 "$out/$name")"
  fi
}

# download_build <name> <exit status>: why the run fails the download-build case, or nothing. The
# case: -download exits 0 after the read of the tree, then the replace, then the download of the
# build that replace makes, the one go test then builds, and nothing after it.
download_build() {
  local name=$1 code=$2 seen
  seen="$(steps "$name")"
  if [ "$code" -ne 0 ]; then
    echo "exit $code, want 0; its last line: $(tail -n 1 "$out/$name")"
  elif [ "$seen" != 'read replace hooked-build' ]; then
    echo "exit 0, but its steps were \"$seen\", want \"read replace hooked-build\" (it asked go: $(paste -sd , "$out/$name.go"))"
  fi
}

# The control: a -download that stops after the read of nats-server's tree, leaving every release
# a hooked version's go.mod raises to the test step. It passes download-only and must fail
# download-build.
tree_only="$out/tree-only.sh"
cat >"$tree_only" <<EOF
#!/usr/bin/env bash
dir="\$(cd "$out" && GOWORK=off go list -m -json github.com/nats-io/nats-server/v2@v2.15.1 | jq -r .Dir)" || exit 1
echo "forced-order.sh: -download: nats-server v2.15.1 is in the module cache at \$dir; nothing is built or tested" >&2
EOF
chmod +x "$tree_only"
code="$(download download-build.control "$tree_only" '')"
if why="$(download_only download-build.control "$code")" && [ -n "$why" ]; then
  echo "FAIL download-build: its control, a -download that stops after the read of the tree, fails download-only too ($why)"
  failed=$((failed + 1))
elif why="$(download_build download-build.control "$code")" && [ -z "$why" ]; then
  echo "FAIL download-build: the case passes a -download that stops after the read of the tree"
  failed=$((failed + 1))
else
  echo "control download-build: a -download that stops after the read of the tree fails the case ($why)"
fi

code="$(download download-only scripts/forced-order.sh '')"
why="$(download_only download-only "$code")"
if [ -z "$why" ]; then
  echo "PASS download-only: $(grep -F 'forced-order.sh: -download:' "$out/download-only")"
else
  echo "FAIL download-only: $why"
  failed=$((failed + 1))
fi
why="$(download_build download-only "$code")"
if [ -z "$why" ]; then
  echo "PASS download-build: its steps were \"$(steps download-only)\""
else
  echo "FAIL download-build: $why"
  failed=$((failed + 1))
fi

# A read that fails fails -download, with the script's own line naming it: retry_fetch reads the
# exit status, so a -download that passed over the failure would leave the test step to make the
# read again, with no retry.
code="$(download download-failed scripts/forced-order.sh tree)"
if [ "$code" -eq 0 ]; then
  why="exit 0, want a refusal; its last line: $(tail -n 1 "$out/download-failed")"
elif ! grep -q '^mod download' "$out/download-failed.go"; then
  why="exit $code before the download (it asked go: $(paste -sd , "$out/download-failed.go"))"
elif ! grep -qF 'forced-order.sh: go mod download could not fetch github.com/nats-io/nats-server/v2@v' "$out/download-failed"; then
  why="exit $code without the script's own line; its last line: $(tail -n 1 "$out/download-failed")"
elif grep -q '^test' "$out/download-failed.go"; then
  why="exit $code, but it asked go for a test"
else
  why=""
fi
if [ -z "$why" ]; then
  echo "PASS download-failed: exit $code: $(grep -F 'could not fetch' "$out/download-failed")"
else
  echo "FAIL download-failed: $why"
  failed=$((failed + 1))
fi

# A read go answers with an error copies that error to standard error in go's own form,
# `go: <module>@<version>: <error>`, before the script's own line, and exits 1 with nothing on
# standard output: `go mod download -json` writes the error into its JSON on standard output alone,
# and retry_fetch, which a CI step runs -download under, reads standard error for an answer no
# retry changes (go's `invalid version: unknown revision <version>`). A run that prints the
# script's own line alone, the early stand-in, must fail the case.
download_error() {
  local name=$1 script=$2 code=0 copied own
  : >"$out/$name.go"
  (cd "$envoy" && PATH="$out/go-stand-in:$PATH" GO_STAND_IN_LOG="$out/$name.go" GO_STAND_IN_FAIL=json \
    "$script" -download ./internal/testnats/hooktest/) >"$out/$name.stdout" 2>"$out/$name.stderr" || code=$?
  copied="$(grep -nE '^go: github\.com/nats-io/nats-server/v2@v[0-9.]+: invalid version: unknown revision v[0-9.]+$' "$out/$name.stderr" | head -n 1 | cut -d: -f1)"
  own="$(grep -nF 'forced-order.sh: go mod download could not fetch github.com/nats-io/nats-server/v2@v' "$out/$name.stderr" | head -n 1 | cut -d: -f1)"
  if [ "$code" -ne 1 ]; then
    echo "exit $code, want 1; its last line: $(tail -n 1 "$out/$name.stderr")"
  elif [ -z "$copied" ]; then
    echo "exit 1 without go's error on standard error, which reads: $(paste -sd '|' "$out/$name.stderr")"
  elif [ -z "$own" ] || [ "$own" -le "$copied" ]; then
    echo "exit 1 with go's error at line $copied of standard error, but not before the script's own line"
  elif [ -s "$out/$name.stdout" ]; then
    echo "exit 1, but standard output holds $(wc -c <"$out/$name.stdout") bytes"
  fi
}
if why="$(download_error download-error.control "$early")" && [ -z "$why" ]; then
  echo "FAIL download-error: the case passes a run that prints the script's own line alone"
  failed=$((failed + 1))
else
  echo "control download-error: a run that prints the script's own line alone fails the case ($why)"
fi
why="$(download_error download-error scripts/forced-order.sh)"
if [ -z "$why" ]; then
  echo "PASS download-error: exit 1: $(grep -E '^go: ' "$out/download-error.stderr")"
else
  echo "FAIL download-error: $why"
  failed=$((failed + 1))
fi

# So does a download of the build that fails, for the same reason: the test step would fetch the
# releases the hooked copy raises, with no retry.
code="$(download download-build-failed scripts/forced-order.sh build)"
seen="$(steps download-build-failed)"
if [ "$code" -eq 0 ]; then
  why="exit 0, want a refusal; its last line: $(tail -n 1 "$out/download-build-failed")"
elif [ "$seen" != 'read replace' ] || ! grep -qx 'mod download all' "$out/download-build-failed.go"; then
  why="exit $code, but its steps were \"$seen\" with no download of the build (it asked go: $(paste -sd , "$out/download-build-failed.go"))"
elif ! grep -qF 'forced-order.sh: go mod download could not fetch the modules the build with nats-server v' "$out/download-build-failed"; then
  why="exit $code without the script's own line; its last line: $(tail -n 1 "$out/download-build-failed")"
elif grep -qF 'forced-order.sh: -download:' "$out/download-build-failed"; then
  why="exit $code, but it printed the -download line"
else
  why=""
fi
if [ -z "$why" ]; then
  echo "PASS download-build-failed: exit $code: $(grep -F 'could not fetch' "$out/download-build-failed")"
else
  echo "FAIL download-build-failed: $why"
  failed=$((failed + 1))
fi


# A workspace whose go.work replaces a module with a directory: the script's copy of go.work is in
# another directory, where the relative path would name something else, so it refuses it. A
# replace with a module version, as the root go.work's gorilla/websocket hold is, is copied: every
# other case here runs under that go.work.
mkdir -p "$out/replacing-workspace/fork"
printf 'module example.com/fork\n\ngo 1.21\n' >"$out/replacing-workspace/fork/go.mod"
printf 'module example.com/inworkspace\n\ngo 1.21\n' >"$out/replacing-workspace/go.mod"
printf 'go 1.21\n\nuse .\n\nreplace example.com/fork => ./fork\n' >"$out/replacing-workspace/go.work"
GOWORK="$out/replacing-workspace/go.work" refused workspace-directory-replace \
  'replaces 1 module(s) with a directory, which the copy of it cannot carry' \
  '^forced-order.sh: nats-server v[0-9]' -C "$out/replacing-workspace" .

# The failing fixture prints a line shaped like a package's `ok` line.
# The log must show it once, alongside Go's verdict lines and without an appended summary.
fixture="$out/summary-module"
mkdir -p "$fixture/mixed" "$fixture/pass" "$out/summary-runner" "$out/local"
printf 'module example.com/summary\n\ngo 1.21\n\nrequire github.com/nats-io/nats-server/v2 v2.15.1\n' >"$fixture/go.mod"
cat >"$fixture/mixed/summary_test.go" <<'EOF'
package mixed

import (
	"fmt"
	"testing"
)

func TestForcedOrderPasses(t *testing.T) {}
func TestForcedOrderFails(t *testing.T) {
	fmt.Println("ok\tfixture-output")
	t.Fatal("a fixture failure")
}
func TestForcedOrderSkips(t *testing.T) { t.Skip("a fixture skip") }
EOF
printf 'package pass\n\nimport "testing"\n\nfunc TestForcedOrderPasses(t *testing.T) {}\n' >"$fixture/pass/summary_test.go"
status=0
RUNNER_TEMP="$out/summary-runner" GOWORK=off "$here/forced-order.sh" -C "$fixture" ./mixed \
  >"$out/summary.log" 2>&1 || status=$?
sed 's/\x1b\[[0-9;]*m//g' "$out/summary.log" >"$out/summary.no-color.log"
events=("$out/summary-runner/go-test-events"/forced-order-*.jsonl)
if [ "$status" -eq 1 ] && [ "${#events[@]}" -eq 1 ] && [ -s "${events[0]}" ] &&
  jq -es 'map(select(.Test and (.Action == "pass" or .Action == "fail" or .Action == "skip")) | .Action) == ["pass", "fail", "skip"]' "${events[0]}" >/dev/null &&
  [ "$(grep -cxF $'ok\tfixture-output' "$out/summary.log")" -eq 1 ] &&
  grep -q '^--- PASS: TestForcedOrderPasses ' "$out/summary.log" &&
  grep -q '^--- FAIL: TestForcedOrderFails ' "$out/summary.log" &&
  grep -q '^--- SKIP: TestForcedOrderSkips ' "$out/summary.log" &&
  ! grep -qE '^(DONE |=== (Skipped|Failed|(SKIP|FAIL):))' "$out/summary.no-color.log" &&
  grep -q '^FAIL[[:space:]]\+example.com/summary/mixed' "$out/summary.log" &&
  ! grep -qF 'no TestForcedOrder test ran in:' "$out/summary.log"; then
  echo "PASS summary: Go's verbose verdict and one events file, with no appended summary"
else
  echo "FAIL summary: exit $status"
  cat "$out/summary.log"
  failed=$((failed + 1))
fi

# Both packages' PASS lines can arrive before either package's ok line. A single count
# reset at the first ok would wrongly report the second package as having skipped all tests.
mkdir "$out/interleaved-bin"
cat >"$out/interleaved-bin/go" <<'EOF'
#!/usr/bin/env bash
# List the fixture's tests without compiling them.
if [ "$1" = test ]; then
  for arg in "${@:2}"; do
    [ "$arg" = -list ] || continue
    printf '%s\n' TestForcedOrderPasses
    printf 'ok  \texample.com/summary/pass\t0.001s\n'
    printf '%s\n' TestForcedOrderPasses TestForcedOrderFails TestForcedOrderSkips
    printf 'ok  \texample.com/summary/mixed\t0.001s\n'
    exit 0
  done
fi
if [ "$1 ${2:-}" != "test -json" ]; then
  exec "$REAL_GO" "$@"
fi
if [ "${FORCED_ORDER_INTERLEAVED_FAILURE:-}" = 1 ]; then
  cat <<'EVENTS'
{"Action":"output","Package":"example.com/summary/pass","Output":"long-line-first-chunk"}
{"Action":"output","Package":"example.com/summary/mixed","Test":"TestForcedOrderFails","Output":"--- FAIL: TestForcedOrderFails (0.00s)\n"}
{"Action":"fail","Package":"example.com/summary/mixed","Test":"TestForcedOrderFails","Elapsed":0}
{"Action":"output","Package":"example.com/summary/mixed","Output":"FAIL\texample.com/summary/mixed\t0.001s\n"}
{"Action":"fail","Package":"example.com/summary/mixed","Elapsed":0.001}
{"Action":"output","Package":"example.com/summary/pass","Output":"-rest-of-line\n"}
{"Action":"output","Package":"example.com/summary/pass","Test":"TestForcedOrderPasses","Output":"--- PASS: TestForcedOrderPasses (0.00s)\n"}
{"Action":"pass","Package":"example.com/summary/pass","Test":"TestForcedOrderPasses","Elapsed":0}
{"Action":"output","Package":"example.com/summary/pass","Output":"ok  \texample.com/summary/pass\t0.001s\n"}
{"Action":"pass","Package":"example.com/summary/pass","Elapsed":0.001}
EVENTS
  exit 1
fi
for pkg in example.com/summary/pass example.com/summary/mixed; do
  printf '{"Action":"start","Package":"%s"}\n' "$pkg"
  printf '{"Action":"run","Package":"%s","Test":"TestForcedOrderPasses"}\n' "$pkg"
  if [ "${FORCED_ORDER_PARTIAL_CHUNK:-}" = 1 ] && [ "$pkg" = example.com/summary/mixed ]; then
    printf '{"Action":"skip","Package":"%s","Test":"TestForcedOrderPasses"}\n' "$pkg"
    continue
  fi
  printf '{"Action":"output","Package":"%s","Test":"TestForcedOrderPasses","Output":"--- PASS: TestForcedOrderPasses (0.00s)\\n"}\n' "$pkg"
  printf '{"Action":"pass","Package":"%s","Test":"TestForcedOrderPasses","Elapsed":0}\n' "$pkg"
done
for pkg in example.com/summary/pass example.com/summary/mixed; do
  if [ "${FORCED_ORDER_PARTIAL_CHUNK:-}" = 1 ] && [ "$pkg" = example.com/summary/mixed ]; then
    printf '%s\n' '{"Action":"output","Package":"example.com/summary/pass","Output":"partial-chunk-no-newline"}'
  fi
  printf '{"Action":"output","Package":"%s","Output":"ok \\t%s\\t0.001s\\n"}\n' "$pkg" "$pkg"
  printf '{"Action":"pass","Package":"%s","Elapsed":0.001}\n' "$pkg"
done
EOF
chmod +x "$out/interleaved-bin/go"

status=0
env -u RUNNER_TEMP TMPDIR="$out/local" GOWORK=off REAL_GO="$(type -P go)" PATH="$out/interleaved-bin:$PATH" FORCED_ORDER_PARTIAL_CHUNK=0 \
  "$here/forced-order.sh" -C "$fixture" ./pass ./mixed \
  >"$out/local.log" 2>&1 || status=$?
if [ "$status" -eq 0 ] && grep -q '^--- PASS: TestForcedOrderPasses' "$out/local.log" &&
  grep -q '^ok[[:space:]]\+example.com/summary/pass' "$out/local.log" &&
  grep -q '^ok[[:space:]]\+example.com/summary/mixed' "$out/local.log" &&
  ! grep -q 'no TestForcedOrder test ran in:' "$out/local.log" &&
  [ -z "$(find "$out/local" -mindepth 1 -print)" ]; then
  echo "PASS local: interleaved passing packages keep their verdicts, and the run leaves no file behind"
else
  echo "FAIL local: exit $status"
  cat "$out/local.log"
  failed=$((failed + 1))
fi

# test2json can split long output lines across events. Another package's unterminated
# chunk must not hide the skip-only package's ok event or its replacement FAIL line.
status=0
env -u RUNNER_TEMP GOWORK=off REAL_GO="$(type -P go)" PATH="$out/interleaved-bin:$PATH" FORCED_ORDER_PARTIAL_CHUNK=1 \
  "$here/forced-order.sh" -C "$fixture" ./pass ./mixed \
  >"$out/partial-chunk.log" 2>&1 || status=$?
if [ "$status" -ne 0 ] &&
  grep -qxF $'FAIL\texample.com/summary/mixed\t(forced-order.sh: every TestForcedOrder test of the package skipped, so none ran)' "$out/partial-chunk.log" &&
  grep -qxF 'forced-order.sh: no TestForcedOrder test ran in: example.com/summary/mixed' "$out/partial-chunk.log" &&
  ! grep -qE '^ok[[:blank:]]+example\.com/summary/mixed[[:blank:]]' "$out/partial-chunk.log"; then
  echo "PASS partial-chunk: unterminated output does not hide the skip-only package"
else
  echo "FAIL partial-chunk: exit $status"
  cat "$out/partial-chunk.log"
  failed=$((failed + 1))
fi

# An open line from the passing package must not swallow the failing test's verdict.
status=0
env -u RUNNER_TEMP GOWORK=off REAL_GO="$(type -P go)" PATH="$out/interleaved-bin:$PATH" FORCED_ORDER_INTERLEAVED_FAILURE=1 \
  "$here/forced-order.sh" -C "$fixture" ./pass ./mixed \
  >"$out/interleaved-failure.log" 2>&1 || status=$?
if [ "$status" -eq 1 ] &&
  grep -qxF -- '--- FAIL: TestForcedOrderFails (0.00s)' "$out/interleaved-failure.log" &&
  grep -qxF $'FAIL\texample.com/summary/mixed\t0.001s' "$out/interleaved-failure.log" &&
  grep -qxF $'ok  \texample.com/summary/pass\t0.001s' "$out/interleaved-failure.log" &&
  grep -qxF 'long-line-first-chunk' "$out/interleaved-failure.log" &&
  ! grep -qF 'no TestForcedOrder test ran in:' "$out/interleaved-failure.log"; then
  echo "PASS interleaved-failure: an open line from another package does not hide Go's verdicts"
else
  echo "FAIL interleaved-failure: exit $status"
  cat "$out/interleaved-failure.log"
  failed=$((failed + 1))
fi

echo "forced-order.test.sh: $failed failed of 15"
[ "$failed" -eq 0 ]
