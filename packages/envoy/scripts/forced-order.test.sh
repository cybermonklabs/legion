#!/usr/bin/env bash
# packages/envoy/scripts/forced-order.test.sh: eight cases. Four are of how forced-order.sh judges a
# run: the refusal of a package whose forced-order tests all skip, alone and behind another
# package's unterminated output, its passing twin, and a failing test's verdict behind another
# package's open line. Two are of -prepare: its refusal of a missing directory, and the one
# GOWORK line it prints, in which nats-server resolves to the hooked copy. One is of a module whose
# go.mod replaces nats-server with a module version, as packages/envoy's does with the fork: the
# script copies that replacement. One is of forced-order-prepare.sh run alone. Each refusal case
# requires a non-zero exit and its own message, with nothing printed past the refusal, and a
# stand-in that fails earlier must fail it. The local, partial-chunk and interleaved-failure cases
# use a temporary Go module. Needs
# internal/testnats/hooktest/skiponly/.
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
echo "forced-order.sh: go mod download could not fetch github.com/nats-io/nats-server/v2@v2.15.4" >&2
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

refused prepare-missing-dir "forced-order.sh: -prepare '$out/no-prepare-dir' names no directory" \
  '^GOWORK=' -prepare "$out/no-prepare-dir"

# A module whose go.mod replaces nats-server with a module version, as packages/envoy's does with
# the nats-server fork's release: with no -server, the script copies that replacement, not
# nats-server at the required version, and holds it to the required VERSION. The replacement here
# declares VERSION 2.15.4 but carries none of the files the hooks patch, so the run stops where
# the patch does not apply, naming the replacement. Its module comes from a module cache of the
# case's own, laid out as go extracts a module, with every fetch and the checksum database off.
cache="$out/version-cache"
fork_at="$cache/example.com/fork@v1.0.0"
mkdir -p "$fork_at/server" "$cache/cache/download/example.com/fork/@v" "$out/version-module"
printf 'module github.com/nats-io/nats-server/v2\n\ngo 1.21\n' >"$fork_at/go.mod"
printf 'package server\n\nconst VERSION = "2.15.4"\n' >"$fork_at/server/const.go"
cp "$fork_at/go.mod" "$cache/cache/download/example.com/fork/@v/v1.0.0.mod"
printf '{"Version":"v1.0.0","Time":"2026-12-20T00:00:00Z"}\n' >"$cache/cache/download/example.com/fork/@v/v1.0.0.info"
printf 'h1:fixture\n' >"$cache/cache/download/example.com/fork/@v/v1.0.0.ziphash"
printf 'module example.com/versionreplaced\n\ngo 1.21\n\nrequire github.com/nats-io/nats-server/v2 v2.15.4\n\nreplace github.com/nats-io/nats-server/v2 => example.com/fork v1.0.0\n' \
  >"$out/version-module/go.mod"
GOWORK=off GOMODCACHE="$cache" GOPROXY=off GOSUMDB=off GONOSUMDB='*' GOFLAGS=-mod=mod \
  refused version-replaced "server.patch does not apply to example.com/fork@v1.0.0's own files" \
  '^forced-order.sh: nats-server v[0-9]' -C "$out/version-module" .
chmod -R u+w "$cache"

mkdir "$out/prepared"
status=0
(cd "$envoy" && scripts/forced-order.sh -prepare "$out/prepared") >"$out/prepare.out" 2>"$out/prepare.err" || status=$?
gowork="$(sed -n 's/^GOWORK=//p' "$out/prepare.out")"
resolved=""
[ -z "$gowork" ] ||
  resolved="$(cd "$envoy" && GOWORK="$gowork" go list -m -f '{{with .Replace}}{{.Dir}}{{end}}' github.com/nats-io/nats-server/v2 2>"$out/prepare-list.err")"
if [ "$status" -eq 0 ] && [ "$(wc -l <"$out/prepare.out")" -eq 1 ] && [ "$gowork" = "$out/prepared/go.work" ] &&
  [ "$resolved" = "$out/prepared/nats-server" ] && [ -f "$resolved/server/zz_measure.go" ] &&
  ! grep -q '^=== RUN' "$out/prepare.err"; then
  echo "PASS prepare: GOWORK=$gowork, in which nats-server resolves to the hooked copy $resolved"
else
  echo "FAIL prepare: exit $status, GOWORK '$gowork', nats-server resolves to '$resolved'"
  cat "$out/prepare.out" "$out/prepare.err" "$out/prepare-list.err" 2>/dev/null
  failed=$((failed + 1))
fi

# forced-order-prepare.sh run alone, as a caller other than forced-order.sh runs it. On
# packages/envoy it writes go.env and go.flags, and a go command given them resolves nats-server
# to the hooked copy under -out. On a module whose go.mod replaces nats-server with a directory it
# refuses: one line and exit 2, which a run that fails for another reason does not give, and no
# go.env.
mkdir -p "$out/replacing-module"
printf 'module example.com/replaced\n\ngo 1.21\n\nrequire github.com/nats-io/nats-server/v2 v2.15.4\n\nreplace github.com/nats-io/nats-server/v2 => ./fork\n' \
  >"$out/replacing-module/go.mod"
prepared="$out/prepared-alone"
status=0
"$here/forced-order-prepare.sh" -out "$prepared" >"$out/prepare-alone.log" 2>&1 || status=$?
replacement=""
if [ "$status" -eq 0 ] && [ -f "$prepared/go.env" ] && [ -f "$prepared/go.flags" ]; then
  mapfile -t prepared_env <"$prepared/go.env"
  mapfile -t prepared_flags <"$prepared/go.flags"
  replacement="$(env "${prepared_env[@]}" go -C "$envoy" list ${prepared_flags[@]+"${prepared_flags[@]}"} -m \
    -f '{{with .Replace}}{{.Path}}{{end}}' github.com/nats-io/nats-server/v2 2>>"$out/prepare-alone.log")" ||
    replacement=""
fi
refusal=0
GOWORK=off "$here/forced-order-prepare.sh" -C "$out/replacing-module" -out "$out/prepare-refused" \
  >"$out/prepare-refused.log" 2>&1 || refusal=$?
if [ "$status" -eq 0 ] && [ -n "$replacement" ] && [[ $replacement == "$(cd "$prepared" && pwd)"/* ]] &&
  [ -f "$replacement/server/zz_measure.go" ] && ! grep -qE '^-(tags|race)([=[:space:]]|$)' "$prepared/go.flags" &&
  [ "$refusal" -eq 2 ] && [ "$(wc -l <"$out/prepare-refused.log")" -eq 1 ] &&
  grep -q '^forced-order-prepare\.sh: .* replaces github\.com/nats-io/nats-server/v2 with the directory \./fork: ' "$out/prepare-refused.log" &&
  [ ! -e "$out/prepare-refused/go.env" ]; then
  echo "PASS prepare-alone: go.env and go.flags lead go to the hooked copy, and a refusal exits 2 with one line"
else
  echo "FAIL prepare-alone: exit $status, nats-server replaced by \"$replacement\"; the refusal's exit $refusal"
  cat "$out/prepare-alone.log" "$out/prepare-refused.log"
  failed=$((failed + 1))
fi

# The fixture module: package mixed passes, fails and skips one forced-order test, and package pass
# passes one.
fixture="$out/summary-module"
mkdir -p "$fixture/mixed" "$fixture/pass" "$out/local"
printf 'module example.com/summary\n\ngo 1.21\n\nrequire github.com/nats-io/nats-server/v2 v2.15.4\n' >"$fixture/go.mod"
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

echo "forced-order.test.sh: $failed failed of 8"
[ "$failed" -eq 0 ]
