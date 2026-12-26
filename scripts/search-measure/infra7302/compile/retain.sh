#!/usr/bin/env bash
set -uo pipefail
export LC_ALL=C
[[ $# == 0 ]] || { printf 'usage: retain.sh\n' >&2; exit 64; }
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
harness=$(cd "$here/.." && pwd)
tree=${RT_SECOND_ROOT:?the runner names the disposable destination checkout}
export INFRA7302_OUT=${INFRA7302_OUT:-/work/out}
out=$INFRA7302_OUT/compile
mkdir -p "$out/patch-checks" || exit 2
initial=$(git -C "$tree" status --porcelain) || exit 2
[[ -z $initial ]] || { printf 'destination must be a clean disposable checkout\n' >&2; exit 2; }
printf '%s' "$initial" >"$out/initial-status.txt"
: >"$out/steps.tsv"
printf 'patch\texit\n' >"$out/patch-checks.tsv"
printf '%q ' bash "$here/retain.sh" >"$out/command.txt"
printf '\n' >>"$out/command.txt"
checkpoint_identity=$out/checkpoint-identity.json
phase_pid= phase_read= phase_write= active_pid= gate_read= gate_write=
python3 "$here/checkpoint.py" identity "$tree" bb35e8a1b43db43a382793eb486e8e6938fd0277 "$out" || exit 2

phase_send() {
  local rc previous
  previous=$(trap -p PIPE)
  trap '' PIPE
  printf '%s\n' "$*" >&"$phase_write"
  rc=$?
  if [[ -n $previous ]]; then eval "$previous"; else trap - PIPE; fi
  return "$rc"
}
phase_release() {
  local rc previous
  previous=$(trap -p PIPE)
  trap '' PIPE
  printf 'RELEASE\n' >&"$gate_write"
  rc=$?
  exec {gate_write}>&-
  gate_write=
  if [[ -n $previous ]]; then eval "$previous"; else trap - PIPE; fi
  return "$rc"
}
phase_cleanup() {
  local status=$?
  trap - EXIT HUP INT TERM
  if [[ -n $gate_write ]]; then exec {gate_write}>&-; gate_write=; fi
  if [[ -n $gate_read ]]; then exec {gate_read}<&-; gate_read=; fi
  if [[ -n $active_pid ]]; then
    if python3 "$here/checkpoint.py" stop "$active_pid" "$$"; then
      wait "$active_pid" || :
    else
      printf 'retain.sh: owned command cleanup incomplete for %s\n' "$active_pid" >&2
    fi
    active_pid=
  fi
  if [[ -n $phase_pid ]]; then
    if [[ -n $phase_write ]]; then
      phase_send interrupted || :
      exec {phase_write}>&-
    fi
    wait "$phase_pid" || :
    [[ -z $phase_read ]] || exec {phase_read}<&-
  fi
  exit "$status"
}
trap phase_cleanup EXIT
trap 'exit 129' HUP
trap 'exit 130' INT
trap 'exit 143' TERM

streamed() {
  local phase=$1
  local -a statuses
  shift
  {
    "$@" 2>&1 >&3 3>&- | tee -p "$out/$phase.stderr" >&2
    statuses=("${PIPESTATUS[@]}")
    printf 'command exit %s\nstderr collector exit %s\n' "${statuses[0]}" "${statuses[1]}" >>"$out/$phase.log"
    exit "${statuses[0]}"
  } 3>&1 | tee -p "$out/$phase.stdout"
  statuses=("${PIPESTATUS[@]}")
  printf 'stdout collector exit %s\n' "${statuses[1]}" >>"$out/$phase.log"
  return "${statuses[0]}"
}
step() {
  local step_name=$1 rc reply watcher_rc gate_dir job_control=no
  shift
  printf '%s\tstart\t%s\n' "$step_name" "$(date -u +%FT%TZ)" >>"$out/steps.tsv"
  printf '%q ' "$@" >"$out/$step_name.log"
  printf '\n' >>"$out/$step_name.log"
  coproc PHASE { exec python3 "$here/checkpoint.py" watch "$checkpoint_identity" "$out" "$step_name"; }
  phase_pid=$PHASE_PID
  exec {phase_read}<&"${PHASE[0]}"
  exec {phase_write}>&"${PHASE[1]}"
  if ! IFS= read -r reply <&"$phase_read" || [[ $reply != READY ]]; then
    wait "$phase_pid" || :
    exec {phase_read}<&-
    exec {phase_write}>&-
    phase_pid=
    printf 'retain.sh: phase %s watcher setup failed; command not run\n' "$step_name" >&2
    exit 2
  fi
  gate_dir=$(mktemp -d) || exit 2
  if ! mkfifo "$gate_dir/release" || ! exec {gate_write}<>"$gate_dir/release" ||
      ! exec {gate_read}<"$gate_dir/release"; then
    rm -f -- "$gate_dir/release"
    rmdir -- "$gate_dir"
    printf 'retain.sh: phase %s release gate unavailable; command not run\n' "$step_name" >&2
    exit 2
  fi
  rm -- "$gate_dir/release"
  rmdir -- "$gate_dir"
  [[ $- != *m* ]] || job_control=yes
  set -m
  (
    trap - EXIT HUP INT TERM
    set +m
    exec {phase_read}<&-
    exec {phase_write}>&-
    exec {gate_write}>&-
    IFS= read -r reply <&"$gate_read" && [[ $reply == RELEASE ]] || exit 2
    exec {gate_read}<&-
    streamed "$step_name" "$@"
  ) &
  active_pid=$!
  [[ $job_control == yes ]] || set +m
  exec {gate_read}<&-
  gate_read=
  if ! phase_send "running $active_pid" || ! IFS= read -r reply <&"$phase_read" ||
      [[ $reply != "OWNED $active_pid" ]]; then
    printf 'retain.sh: phase %s ownership acknowledgement failed; command not run\n' "$step_name" >&2
    exit 2
  fi
  if ! phase_release; then
    printf 'retain.sh: phase %s release gate failed; command not run\n' "$step_name" >&2
    exit 2
  fi
  wait "$active_pid"
  rc=$?
  active_pid=
  printf '%s\n' "$rc" >"$out/$step_name.exit"
  printf '%s\texit %d\t%s\n' "$step_name" "$rc" "$(date -u +%FT%TZ)" >>"$out/steps.tsv"
  phase_send "complete $rc" || :
  exec {phase_write}>&-
  phase_write=
  reply=
  IFS= read -r reply <&"$phase_read" || :
  wait "$phase_pid"
  watcher_rc=$?
  exec {phase_read}<&-
  phase_pid=
  if ((watcher_rc != 0)) || [[ $reply != DONE ]]; then
    [[ -e $out/durability.exit ]] || printf '1\n' >"$out/durability.exit"
    printf 'retain.sh: phase %s checkpoint incomplete; raw command exit %s unchanged\n' "$step_name" "$rc" >&2
  fi
  printf '== %s: exit %d\n' "$step_name" "$rc"
  return "$rc"
}

patch_checks() {
  local patch name raw
  for patch in cb-hidden-rows/e-{issue,ask,message,document,comment}.patch cb-hidden-rows/plans/controls/e-inline-{issue,ask,message,other-project}.patch; do
    name=${patch//\//_}
    git -C "$tree" apply --check "$harness/$patch" >"$out/patch-checks/$name.stdout" 2>"$out/patch-checks/$name.stderr"
    raw=$?
    printf '%s\t%s\n' "$patch" "$raw" >>"$out/patch-checks.tsv"
    cat "$out/patch-checks/$name.stdout"
    cat "$out/patch-checks/$name.stderr" >&2
    ((raw == 0)) || return "$raw"
  done
}
code_facts_build() {
  (cd "$harness/cb-keyword-upkeep/code-facts" && GOWORK=off GOFLAGS= go build -o "$out/code-facts" ./main.go)
}
final_status() {
  sha256sum "$out/code-facts" >"$out/code-facts.sha256" || return 2
  wc -c <"$out/code-facts" >"$out/code-facts.bytes" || return 2
  git -C "$tree" status --porcelain >"$out/final-status.txt" || return 2
  [[ $(cat "$out/final-status.txt") == "$initial" ]] ||
    { printf 'destination changed during preflight\n' >&2; return 2; }
}

step patch-checks patch_checks || exit "$?"
step vet env VET_SETS='cb-degraded/s2 cb-degraded/request-line cb-hidden-rows/plans control-l control-m control-e control-w code-facts' bash "$here/vet.sh" || exit "$?"
step code-facts-build code_facts_build || exit "$?"
step final-status final_status || exit "$?"
