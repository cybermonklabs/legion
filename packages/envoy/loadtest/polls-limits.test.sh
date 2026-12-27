#!/usr/bin/env bash
# shellcheck disable=SC2329
set -euo pipefail

here=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT

fail() { printf 'FAIL: %s\n' "$*" >&2; exit 1; }

rig() {
  root=$work/$1 scripts=$work/$1/scripts tools=$work/$1/tools
  out=$root/out
  mkdir -p -- "$scripts" "$tools" "$root/bin" "$root/plan" "$root/before" "$out"
  cp -- "$here/polls-limits.sh" "$here/common.sh" "$scripts/"
  printf '{"ports":{"dispatch":10003,"postgres":10001}}\n' >"$root/stack.json"
  printf '{}\n' >"$root/scenario.json"
  : >"$root/attempts"

  cat >"$tools/git" <<'BASH'
#!/usr/bin/env bash
case "${*: -1}" in
  'base^{commit}') echo base-commit ;;
  'head^{commit}') echo head-commit ;;
  HEAD) echo harness-commit ;;
  *) exit 2 ;;
esac
BASH
  cat >"$tools/psql" <<'BASH'
#!/usr/bin/env bash
if [ "${1:-}" = --version ]; then echo 'psql (PostgreSQL) 18.6'; exit 0; fi
printf 'question_%s_revisions\t1\t0\t\t0\n' document owner project version
BASH
  cat >"$tools/curl" <<'BASH'
#!/usr/bin/env bash
set -euo pipefail
[ "${*: -1}" = http://127.0.0.1:10003/metrics ] || exit 2
attempt=$(grep -cxF head-polls "$LOADTEST_ROOT/attempts")
printf 'envoy_dispatch_question_blocks_cache_entries %s\n' "$((attempt * 11))"
printf 'envoy_dispatch_question_blocks_cache_bytes %s\n' "$((attempt * 1100))"
: >"$LOADTEST_ROOT/sampled-$attempt"
BASH
  cat >"$scripts/stack.sh" <<'BASH'
#!/usr/bin/env bash
set -euo pipefail
case "$1" in
  setup)
    dirty=false
    [ -z "${LOADTEST_DISPATCH_SRC:-}" ] || dirty=true
    jq -n --arg commit "${LOADTEST_DISPATCH_COMMIT:-head-commit}" --argjson dirty "$dirty" \
      '{dispatch_commit: $commit, build_dirty: $dirty}' >"$LOADTEST_ROOT/bin/envoy-dispatch.json"
    exit 0
    ;;
  start | seed) exit 0 ;;
  loadgen) ;;
  *) exit 2 ;;
esac
command=$2
shift 2
if [ "${1:-}" = -h ]; then echo '  -scenario string' >&2; exit 1; fi
log="" from="" step="" control=false aside=()
while (($#)); do
  case $1 in
    --control) control=true; shift; continue ;;
    --log) log=$2 ;;
    --step) step=$2 ;;
    --scheduled | --scenario) aside+=("$2") ;;
    --from) from=$2 ;;
    --routes) ;;
    *) exit 2 ;;
  esac
  shift 2
done
ruled() {
  local plan=$LOADTEST_ROOT/plan/${1##*/}.$command
  if [ ! -f "$plan" ]; then
    printf '%s\n' "$2"
    return
  fi
  sed -n 2p "$plan"
  sed -n 3p "$plan" >&2
  exit "$(sed -n 1p "$plan")"
}
case $command in
  server-latency)
    start=$(jq -er .window_start "${log%/*}/meta.json")
    if [ "$from" != "$start" ]; then
      echo "loadgen server-latency: --from $from is not the window_start $start of ${log%/*}/meta.json" >&2
      exit 1
    fi
    cat -- "$log"
    why=""
    ((${#aside[@]} == 0)) || why=$(jq -rs '[.[].set_aside.why // empty] | first // empty' "${aside[@]}")
    if [ -n "$why" ]; then
      if $control; then
        printf 'verdict: no control pass: the step is set aside, so it is no control: %s\n' "$why"
      else
        printf 'verdict: none: the step is set aside: %s\n' "$why"
      fi
      exit 1
    fi
    if $control; then
      ruled "${log%/*}" 'verdict: control passes: the question map fails p95'
    else
      ruled "${log%/*}" 'verdict: pass'
    fi
    ;;
  signin-check)
    jq -r '.[].login' "$step/signins.json"
    ruled "$step" 'verdict: pass: every person signed in'
    ;;
  *) exit 2 ;;
esac
BASH
  cat >"$scripts/run-step.sh" <<'BASH'
#!/usr/bin/env bash
set -euo pipefail
name=$1 dir=$3
[ "$2" = --out ] && [ ! -e "$dir" ] || { echo "run-step.sh: $dir already holds a step" >&2; exit 1; }
printf '%s\n' "$name" >>"$LOADTEST_ROOT/attempts"
attempt=$(grep -cxF -- "$name" "$LOADTEST_ROOT/attempts")
cp -R -- "${dir%/*}" "$LOADTEST_ROOT/before/$name-$attempt"
mkdir -- "$dir"
outcome=valid
if [ -f "$LOADTEST_ROOT/plan/$name" ]; then outcome=$(sed -n "${attempt}p" "$LOADTEST_ROOT/plan/$name"); fi
aside() {
  jq -n --argjson aside "$([ "$outcome" = "$1" ] && echo true || echo false)" --arg why "$1 fell behind in attempt $attempt" \
    '{set_aside: (if $aside then {why: $why} else null end)}'
}
aside generator >"$dir/summary.json"
printf 'request elapsed_ms=%s\n' "$((attempt * 101))" >"$dir/dispatch.log"
case " $* " in
  *' --page-scenario '*)
    [ "$LOADTEST_SIGNIN" = cookie ]
    aside scenario >"$dir/scenario-summary.json"
    printf '[{"login":"attempt-%s@loadtest.test"}]\n' "$attempt" >"$dir/signins.json"
    ;;
esac
jq -n --arg commit "${LOADTEST_DISPATCH_COMMIT:-head-commit}" --arg start "$(date -u +%FT%T.%NZ)" --arg end "$(date -u -d '+1 hour' +%FT%TZ)" \
  '{dispatch_commit: $commit, window_start: $start, window_end: $end}' >"$dir/meta.json"
if [ "$name" = head-polls ]; then
  for ((i = 0; i < 200; i++)); do
    [ ! -e "$LOADTEST_ROOT/sampled-$attempt" ] || exit 0
    sleep 0.05
  done
  echo "run-step.sh: nothing read the cache of attempt $attempt" >&2
  exit 1
fi
BASH
  chmod +x -- "$tools"/* "$scripts/stack.sh" "$scripts/run-step.sh"
}

control_rig() {
  rig "$1"
  printf '{"polls":true,"dispatch_commit":"base-commit","created_at":"2026-12-27T00:00:00Z"}\n' >"$root/seed.meta.json"
  printf '{}\n' >"$root/polls-seed.json"
  mkdir -p -- "$root/control/packages/envoy/cmd/dispatch"
}

plan() {
  local name=$1
  shift
  printf '%s\n' "$@" >"$root/plan/$name"
}

judged() {
  local judge=$1 name=$2
  shift 2
  printf '%s\n' "$@" >"$root/plan/$name.$judge"
}

polls_limits() {
  env -u LOADTEST_SERVER_CPUS -u LOADTEST_GENERATOR_CPUS -u LOADTEST_GOMAXPROCS -u LOADTEST_REUSE_SEED \
    -u LOADTEST_LOCK_TOKEN -u LOADTEST_DIE_FILE PATH="$tools:$PATH" LOADTEST_ROOT="$root" LOADTEST_SRC="$root" \
    LOADTEST_PG_BINDIR="$tools" bash "$scripts/polls-limits.sh" base head "$out" "$@"
}

refused() {
  local status=0
  polls_limits "$@" || status=$?
  ((status == 1)) || fail "polls-limits.sh exited $status, want 1"
}

ran() { [[ $(<"$root/attempts") == "$1" ]] || fail "steps ran as '$(<"$root/attempts")', want '$1'"; }

has() {
  local file=$1 want
  shift
  for want; do grep -qF -- "$want" "$file" || fail "$file lacks '$want': $(cat -- "$file")"; done
}

lacks() { ! grep -qE -- "$2" "$1" || fail "$1 holds a line that matches '$2': $(cat -- "$1")"; }

aside_kept() {
  local name=$1 attempt=$2 why=$3 dir=$4 where=$5 report
  shift 5
  has "$where/verdicts.txt" "$name attempt $attempt: set aside, no verdict: $why"
  has "$where/$dir-latency.txt" "$name attempt $attempt: $why" "elapsed_ms=$((attempt * 101))" 'the step is set aside'
  for report; do
    has "$where/verdicts.txt" "$out/$report"
    has "$where/$report" "$name attempt $attempt: $why"
  done
}

first_kept() {
  local name=$1 report
  shift
  has "$out/$name.set-aside/dispatch.log" elapsed_ms=101
  for report; do
    cmp -- "$root/before/$name-2/$report" "$out/$report" || fail "the retry changed $report"
  done
}

base_polls_fail() {
  rig "$1"
  judged server-latency base-polls "${@:2}"
  refused --step base
  ran $'base-polls\nbase-writes'
}

control_polls_fail() {
  control_rig "$1"
  judged server-latency control-polls "${@:2}"
  refused --step control --control-src "$root/control"
  ran control-polls
}

case_polls_valid() (
  rig polls-valid
  plan head-polls generator valid
  polls_limits --step head
  ran $'head-polls\nhead-polls\nhead-writes'
  aside_kept head-polls 1 'generator fell behind in attempt 1' head-polls.set-aside "$root/before/head-polls-2" \
    head-polls.set-aside-latency.txt head-cache-stats.set-aside.txt
  lacks "$root/before/head-polls-2/verdicts.txt" '^head-(polls|cache-stats): '
  first_kept head-polls head-polls.set-aside-latency.txt head-cache-stats.set-aside.txt
  has "$out/head-cache-stats.set-aside.txt" 'cache_entries 11' 'cache_bytes 1100'
  has "$out/head-cache-stats.txt" 'cache_entries 22' 'cache_bytes 2200'
  has "$out/head-polls-latency.txt" elapsed_ms=202
  has "$out/head-writes-latency.txt" elapsed_ms=101
  has "$out/verdicts.txt" 'head-polls: pass' 'head-cache-stats: envoy_dispatch_question_blocks_cache_entries 22'
)

case_polls_aside() (
  rig polls-aside
  plan head-polls generator generator valid
  refused --step head
  ran $'head-polls\nhead-polls'
  first_kept head-polls head-polls.set-aside-latency.txt head-cache-stats.set-aside.txt
  aside_kept head-polls 2 'generator fell behind in attempt 2' head-polls "$out" head-polls-latency.txt head-cache-stats.txt
  has "$out/head-polls/dispatch.log" elapsed_ms=202
  has "$out/head-cache-stats.set-aside.txt" 'cache_entries 11'
  has "$out/head-cache-stats.txt" 'cache_entries 22'
  lacks "$out/verdicts.txt" '^head-(polls|cache-stats): |: pass'
)

case_scenario_valid() (
  rig scenario-valid
  plan base-scenario scenario valid
  polls_limits --step base --page-scenario "$root/scenario.json"
  ran $'base-polls\nbase-writes\nbase-scenario\nbase-scenario'
  aside_kept base-scenario 1 'scenario fell behind in attempt 1' base-scenario.set-aside "$root/before/base-scenario-2" \
    base-scenario.set-aside-latency.txt base-scenario.set-aside-identity.txt
  lacks "$root/before/base-scenario-2/verdicts.txt" '^base-scenario(-identity)?: '
  first_kept base-scenario base-scenario.set-aside-latency.txt base-scenario.set-aside-identity.txt
  has "$out/base-scenario.set-aside-identity.txt" attempt-1@loadtest.test
  has "$out/base-scenario-identity.txt" attempt-2@loadtest.test
  has "$out/base-scenario-latency.txt" elapsed_ms=202
  has "$out/verdicts.txt" 'base-scenario: pass' 'base-scenario-identity: pass'
)

case_scenario_aside() (
  rig scenario-aside
  plan base-scenario generator scenario valid
  refused --step base --page-scenario "$root/scenario.json"
  ran $'base-polls\nbase-writes\nbase-scenario\nbase-scenario'
  aside_kept base-scenario 1 'generator fell behind in attempt 1' base-scenario.set-aside "$root/before/base-scenario-2" \
    base-scenario.set-aside-latency.txt base-scenario.set-aside-identity.txt
  first_kept base-scenario base-scenario.set-aside-latency.txt base-scenario.set-aside-identity.txt
  aside_kept base-scenario 2 'scenario fell behind in attempt 2' base-scenario "$out" \
    base-scenario-latency.txt base-scenario-identity.txt
  has "$out/base-scenario/dispatch.log" elapsed_ms=202
  has "$out/base-scenario.set-aside-identity.txt" attempt-1@loadtest.test
  has "$out/base-scenario-identity.txt" attempt-2@loadtest.test
  lacks "$out/verdicts.txt" '^base-scenario(-identity)?: '
)

case_control_valid() (
  control_rig control-valid
  plan control-polls generator valid
  polls_limits --step control --control-src "$root/control" --page-scenario "$root/scenario.json"
  ran $'control-polls\ncontrol-polls\ncontrol-scenario'
  aside_kept control-polls 1 'generator fell behind in attempt 1' control-polls.set-aside "$root/before/control-polls-2" \
    control-polls.set-aside-latency.txt
  has "$root/before/control-polls-2/control-polls.set-aside-latency.txt" 'verdict: no control pass'
  lacks "$root/before/control-polls-2/verdicts.txt" '^control-polls: '
  first_kept control-polls control-polls.set-aside-latency.txt
  has "$out/control-polls-latency.txt" elapsed_ms=202
  has "$out/verdicts.txt" 'control-polls: control passes' 'control-scenario: control passes' 'control-scenario-identity: pass'
)

case_earlier_aside() (
  rig earlier-aside
  mkdir -- "$out/head-polls.set-aside"
  echo earlier >"$out/head-polls.set-aside/dispatch.log"
  refused --step head
  ran ''
  has "$out/head-polls.set-aside/dispatch.log" earlier
)

case_empty_scenario() (
  rig empty-scenario
  refused --step base --page-scenario ''
  ran ''
  polls_limits --step base
  ran $'base-polls\nbase-writes'
)

case_latency_fails() (
  base_polls_fail latency-fails 1 'verdict: FAIL: GET /api/v1/references/questions: p95 412 ms > 300 ms'
  has "$out/verdicts.txt" 'base-polls: FAIL: GET /api/v1/references/questions: p95 412 ms > 300 ms'
)

case_identity_fails() (
  rig identity-fails
  judged signin-check base-scenario 1 'FAIL: 401 answers: request lines in the window answered 401: 1; the first, line 7' \
    'loadgen signin-check: FAIL: 401 answers: request lines in the window answered 401: 1; the first, line 7'
  refused --step base --page-scenario "$root/scenario.json"
  ran $'base-polls\nbase-writes\nbase-scenario'
  has "$out/verdicts.txt" 'base-scenario: pass' 'base-scenario-identity: loadgen signin-check: FAIL: 401 answers'
)

case_pass_exits_nonzero() (
  base_polls_fail pass-exits-nonzero 1 'verdict: pass'
  has "$out/verdicts.txt" 'base-polls: FAIL: '
)

case_fail_exits_zero() (
  base_polls_fail fail-exits-zero 0 'verdict: FAIL: GET /api/v1/references/questions: p95 412 ms > 300 ms'
  has "$out/verdicts.txt" 'base-polls: FAIL: '
)

case_no_verdict() (
  base_polls_fail no-verdict 0
  has "$out/verdicts.txt" 'base-polls: server-latency exited 0 and wrote no verdict line'
)

case_control_fails() (
  control_polls_fail control-fails 1 'verdict: no control pass: GET /api/v1/references/questions does not fail p95 (its verdict: pass)'
  has "$out/verdicts.txt" 'control-polls: no control pass: GET /api/v1/references/questions does not fail p95'
)

case_control_pass_exits_nonzero() (
  control_polls_fail control-pass-exits-nonzero 1 'verdict: control passes: the question map fails p95'
  has "$out/verdicts.txt" 'control-polls: FAIL: '
)

case_control_no_verdict() (
  control_polls_fail control-no-verdict 0
  has "$out/verdicts.txt" 'control-polls: server-latency exited 0 and wrote no verdict line'
)

failed=0
cases=(
  polls-valid polls-aside scenario-valid scenario-aside control-valid earlier-aside
  empty-scenario latency-fails identity-fails pass-exits-nonzero fail-exits-zero no-verdict
  control-fails control-pass-exits-nonzero control-no-verdict
)
case " all ${cases[*]} " in
  *" ${1:-all} "*) ;;
  *) fail "unknown case: $1" ;;
esac
for name in "${cases[@]}"; do
  [[ ${1:-all} == all || $1 == "$name" ]] || continue
  set +e
  (set -e; "case_${name//-/_}") >"$work/output" 2>&1
  status=$?
  set -e
  if ((status == 0)); then
    printf 'PASS: %s\n' "$name"
  else
    printf 'FAIL: %s (exit %s)\n' "$name" "$status" >&2
    cat -- "$work/output" >&2
    failed=1
  fi
done
exit "$failed"
