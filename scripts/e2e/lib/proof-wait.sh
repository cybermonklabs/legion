# shellcheck shell=bash disable=SC2154 # the variables below are the caller's (see the header)
proof_margin_seconds=30
proof_guard_seconds=''
proof_deadline_ms=''
proof_unguarded=''
wait_impossible=''
wait_gave_up=''
wait_ended_by=''
wait_depth=0

proof_now_ms() {
  local now=${EPOCHREALTIME/[.,]/}
  printf '%s\n' "$((10#$now / 1000))"
}

proof_guard_from_env() {
  local deadline=${LEGION_PROOF_DEADLINE_MS:-}
  [ -n "${EPOCHREALTIME:-}" ] || fail "proof_guard_from_env: bash 5 or later is required (EPOCHREALTIME)"
  [ -z "$proof_deadline_ms" ] && [ -z "$proof_unguarded" ] || fail "proof_guard_from_env: this proof set its guard already"
  if [ -z "$deadline" ]; then
    proof_unguarded=1
    return 0
  fi
  [[ "$deadline" =~ ^[1-9][0-9]*$ ]] || fail "proof_guard_from_env: LEGION_PROOF_DEADLINE_MS is '$deadline', not a moment in epoch milliseconds"
  proof_deadline_ms=$((deadline + proof_margin_seconds * 1000))
  proof_guard_seconds=$(((proof_deadline_ms - $(proof_now_ms)) / 1000))
  export LEGION_PROOF_DEADLINE_MS=$deadline
}

wait_held() {
  local what=$1 output polls=0 started=$SECONDS beat=$SECONDS impossible
  shift
  [ -n "$proof_deadline_ms" ] || [ -n "$proof_unguarded" ] ||
    fail "wait_held: this script set no guard (proof_guard_from_env), so the wait for $what has no rule to end by"
  if [ -z "${work:-}" ] || [ ! -d "$work" ]; then
    fail "wait_held: the run has no work directory to keep the output of its wait for $what in"
  fi
  wait_depth=$((wait_depth + 1))
  output=$work/wait-for.out
  ((wait_depth == 1)) || output=$work/wait-for.$wait_depth.out
  while :; do
    polls=$((polls + 1))
    wait_impossible=''
    if "$@" >"$output" 2>&1; then
      wait_depth=$((wait_depth - 1))
      wait_impossible=''
      wait_gave_up=''
      wait_ended_by=''
      return 0
    fi
    impossible=$wait_impossible
    wait_impossible=''
    if [ -n "$impossible" ]; then
      wait_ended_by=impossible
      wait_gave_up="$what: $impossible"
      break
    fi
    if [ -n "$proof_deadline_ms" ] && (($(proof_now_ms) >= LEGION_PROOF_DEADLINE_MS)); then
      wait_ended_by=deadline
      wait_gave_up="gave up waiting for $what after $polls polls, ${proof_margin_seconds}s before this proof's guard of ${proof_guard_seconds}s; its last output: $(tail -n 5 "$output" 2>/dev/null | tr '\n' ' ' || true)"
      break
    fi
    if ((SECONDS - beat >= 60)); then
      beat=$SECONDS
      note "still waiting for $what: poll $polls, $((SECONDS - started))s"
    fi
    sleep 0.5
  done
  wait_depth=$((wait_depth - 1))
  return 1
}

wait_for() {
  wait_held "$@" && return 0
  if [ "$wait_ended_by" = deadline ] && [ -n "${timeout_hook:-}" ]; then "$timeout_hook" || true; fi
  fail "$wait_gave_up"
}
