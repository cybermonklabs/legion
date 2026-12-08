#!/usr/bin/env bash
# packages/envoy/scripts/forced-order.test.sh: twenty-one cases for refusals, events, verdicts and
# the -run mode. Each refusal case requires a non-zero exit and its own message, with nothing
# printed past the refusal. A stand-in that fails earlier must fail each refusal case. The summary,
# interleaved and subtest cases use the committed module testdata/forced-order-summary/, a line of
# internal/testnats/testdata/hooked/selections.txt. Needs internal/testnats/hooktest/skiponly/ and
# internal/testnats's callout test, and, for the missing-archive case, nats-server v2.15.1's .info
# and .mod from the module tree FORCED_ORDER_MODULE_TREE names (the Bazel target's
# @go_proxy_tree) or else from the module cache.
set -u
here="$(cd "$(dirname "$0")" && pwd)"
envoy="$(dirname "$here")"
out="$(mktemp -d)"
trap 'rm -rf -- "$out"' EXIT
failed=0
# A module cache a case makes under $out is written read-write, so the trap can remove it.
export GOFLAGS="${GOFLAGS:+$GOFLAGS }-modcacherw"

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
fixture="$here/testdata/forced-order-summary"
mkdir -p "$out/summary-runner" "$out/local"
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
if [ -n "${FORCED_ORDER_SUBTEST:-}" ]; then
  # One package whose parent test passes: with no subtest matched (unmatched), with its one
  # matched subtest skipped (skipped), or with that subtest passed (ran).
  pkg=example.com/summary/pass
  printf '{"Action":"start","Package":"%s"}\n' "$pkg"
  printf '{"Action":"run","Package":"%s","Test":"TestForcedOrderPasses"}\n' "$pkg"
  case $FORCED_ORDER_SUBTEST in
    skipped) verdict=skip ;;
    ran) verdict=pass ;;
    *) verdict= ;;
  esac
  if [ -n "$verdict" ]; then
    printf '{"Action":"run","Package":"%s","Test":"TestForcedOrderPasses/selected"}\n' "$pkg"
    printf '{"Action":"output","Package":"%s","Test":"TestForcedOrderPasses/selected","Output":"    --- %s: TestForcedOrderPasses/selected (0.00s)\\n"}\n' "$pkg" "${verdict^^}"
    printf '{"Action":"%s","Package":"%s","Test":"TestForcedOrderPasses/selected","Elapsed":0}\n' "$verdict" "$pkg"
  fi
  printf '{"Action":"output","Package":"%s","Test":"TestForcedOrderPasses","Output":"--- PASS: TestForcedOrderPasses (0.00s)\\n"}\n' "$pkg"
  printf '{"Action":"pass","Package":"%s","Test":"TestForcedOrderPasses","Elapsed":0}\n' "$pkg"
  printf '{"Action":"output","Package":"%s","Output":"ok  \\t%s\\t0.001s\\n"}\n' "$pkg" "$pkg"
  printf '{"Action":"pass","Package":"%s","Elapsed":0.001}\n' "$pkg"
  exit 0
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

# A -run selection of subtests counts a package as run only once a subtest it selects passed or
# failed. The parent's own pass, with no subtest matched or with the one it matched skipped, runs
# none: the package's `ok` line is printed as a FAIL line and the run fails, naming it. The
# selected subtest's pass is the control that the selection itself passes.
subtest_selection='^TestForcedOrderPasses$/^selected$'
for subtest in unmatched skipped ran; do
  status=0
  env -u RUNNER_TEMP GOWORK=off REAL_GO="$(type -P go)" PATH="$out/interleaved-bin:$PATH" FORCED_ORDER_SUBTEST="$subtest" \
    "$here/forced-order.sh" -C "$fixture" -run "$subtest_selection" ./pass \
    >"$out/subtest-$subtest.log" 2>&1 || status=$?
  if [ "$subtest" = ran ]; then
    if [ "$status" -eq 0 ] &&
      grep -qxF $'ok  \texample.com/summary/pass\t0.001s' "$out/subtest-$subtest.log" &&
      ! grep -qF 'ran in:' "$out/subtest-$subtest.log"; then
      echo "PASS subtest-$subtest: a selected subtest that passed runs the package"
      continue
    fi
  elif [ "$status" -ne 0 ] &&
    grep -qxF $'FAIL\texample.com/summary/pass\t(forced-order.sh: every test matching -run '"$subtest_selection"$' of the package skipped, so none ran)' "$out/subtest-$subtest.log" &&
    grep -qxF "forced-order.sh: no test matching -run $subtest_selection ran in: example.com/summary/pass" "$out/subtest-$subtest.log" &&
    ! grep -qE '^ok[[:blank:]]+example\.com/summary/pass[[:blank:]]' "$out/subtest-$subtest.log"; then
    echo "PASS subtest-$subtest: a parent that passes with its selected subtest $subtest runs none"
    continue
  fi
  echo "FAIL subtest-$subtest: exit $status"
  cat "$out/subtest-$subtest.log"
  failed=$((failed + 1))
done

# Run the real small pass fixture, not synthesized events. Alternatives keep their own depths:
# its top-level TestForcedOrderPasses is selected directly in the first two rows, but is only an
# ancestor of the unmatched selected child in the last two. Cover both alternative orders, so
# neither the deepest nor the shallowest alternative, nor the first alone, can decide the result.
# The first filter also keeps Go's (?U) regexp flag: the guard must use Go's regexp dialect.
alternative=0
while IFS='|' read -r want selection_a selection_b; do
  alternative=$((alternative + 1))
  filter="$selection_a|$selection_b"
  log="$out/alternative-$alternative.log"
  status=0
  env -u RUNNER_TEMP GOWORK=off "$here/forced-order.sh" -C "$fixture" -run "$filter" ./pass \
    >"$log" 2>&1 || status=$?
  if grep -q '^--- PASS: TestForcedOrderPasses ' "$log"; then
    if [ "$want" = ran ] && [ "$status" -eq 0 ] &&
      grep -q '^ok[[:blank:]]\+example.com/summary/pass[[:blank:]]' "$log" &&
      ! grep -qF 'ran in:' "$log"; then
      echo "PASS alternative-$alternative: the directly selected top-level test ran"
      continue
    elif [ "$want" = none ] && [ "$status" -ne 0 ] &&
      grep -qxF "forced-order.sh: no test matching -run $filter ran in: example.com/summary/pass" "$log" &&
      ! grep -q '^ok[[:blank:]]\+example.com/summary/pass[[:blank:]]' "$log"; then
      echo "PASS alternative-$alternative: a partial-match ancestor did not run the selected child"
      continue
    fi
  fi
  echo "FAIL alternative-$alternative: exit $status for $filter"
  cat "$log"
  failed=$((failed + 1))
done <<'FILTERS'
ran|(?U)^TestForcedOrderPasses$|^TestNever$/^selected$
ran|^TestNever$/^selected$|^TestForcedOrderPasses$
none|^TestNever$|^TestForcedOrderPasses$/^selected$
none|^TestForcedOrderPasses$/^selected$|^TestNever$
FILTERS

# The -run mode runs the tests its selection names, here one of internal/testnats on the linked
# server, in place of every TestForcedOrder…, and each test binary prints the version its NATS
# server reports, which the log must show.
status=0
(cd "$envoy" && env -u RUNNER_TEMP "$here/forced-order.sh" -run '^TestTheCalloutFixtureSendsUnknownClientsToTheService$' \
  ./internal/testnats/) >"$out/run.log" 2>&1 || status=$?
if [ "$status" -eq 0 ] &&
  grep -q '^--- PASS: TestTheCalloutFixtureSendsUnknownClientsToTheService ' "$out/run.log" &&
  ! grep -q '^=== RUN   TestForcedOrder' "$out/run.log"; then
  echo "PASS run: the -run mode ran the test its selection names and no TestForcedOrder test"
else
  echo "FAIL run: exit $status"
  cat "$out/run.log"
  failed=$((failed + 1))
fi
if grep -qE '^testnats: the NATS server reports version 2\.15\.1$' "$out/run.log"; then
  echo "PASS printed-version: $(grep -E '^testnats: the NATS server reports version' "$out/run.log" | head -n 1)"
else
  echo "FAIL printed-version: the log names no version the server reported"
  grep -E 'testnats: the NATS server reports' "$out/run.log" || true
  failed=$((failed + 1))
fi

# A -run selection that names no test of a package fails, naming the package, before any run.
refused run-names-no-test 'forced-order.sh: no test matching -run ^TestNoSuchTest$ in: github.com/sjawhar/envoy/internal/testnats/hooktest/skiponly' \
  '^=== RUN' -run '^TestNoSuchTest$' ./internal/testnats/hooktest/skiponly/

# A module archive the tree lacks fails the run, naming the module, and no go command reaches the
# network: the tree holds nats-server v2.15.1's .info and .mod and not its zip, the module cache is
# empty, GOPROXY ends in off and the checksum database is a closed port of 127.0.0.1, which the
# log must not name. The tree's not-found sends go on to off, so go's error for the module is
# off's: no source past the tree was asked.
partial="$out/partial-tree/github.com/nats-io/nats-server/v2/@v"
mkdir -p "$partial" "$out/empty-cache"
source="${FORCED_ORDER_MODULE_TREE:-}"
if [ -n "$source" ]; then
  case "$source" in /*) ;; *) [ -z "${TEST_SRCDIR:-}" ] || source="$TEST_SRCDIR/$source" ;; esac
  [ ! -f "$source" ] || source="$(dirname "$source")"
else
  source="$(go env GOMODCACHE)/cache/download"
fi
copied=0
for file in v2.15.1.info v2.15.1.mod; do
  cp "$source/github.com/nats-io/nats-server/v2/@v/$file" "$partial/$file" 2>/dev/null && copied=$((copied + 1))
done
status=0
env -u RUNNER_TEMP GOWORK=off GOMODCACHE="$out/empty-cache" GOSUMDB='sum.golang.org http://127.0.0.1:9' \
  FORCED_ORDER_MODULE_TREE="$out/partial-tree" "$here/forced-order.sh" -C "$fixture" ./mixed \
  >"$out/missing-archive.log" 2>&1 || status=$?
if [ "$copied" -ne 2 ]; then
  echo "FAIL missing-archive: UNKNOWN, $source holds no nats-server v2.15.1 .info and .mod to make the tree from"
  failed=$((failed + 1))
elif [ "$status" -ne 0 ] &&
  grep -qF 'forced-order.sh: go mod download could not fetch github.com/nats-io/nats-server/v2@v2.15.1' "$out/missing-archive.log" &&
  grep -qF '"Error": "module lookup disabled by GOPROXY=off"' "$out/missing-archive.log" &&
  ! grep -qF '127.0.0.1:9' "$out/missing-archive.log" &&
  ! grep -q '^=== RUN' "$out/missing-archive.log"; then
  echo "PASS missing-archive: $(grep -F 'go mod download could not fetch' "$out/missing-archive.log" | head -n 1)"
else
  echo "FAIL missing-archive: exit $status"
  cat "$out/missing-archive.log"
  failed=$((failed + 1))
fi

echo "forced-order.test.sh: $failed failed of 21"
[ "$failed" -eq 0 ]
