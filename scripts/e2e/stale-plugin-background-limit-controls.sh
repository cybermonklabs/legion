#!/usr/bin/env bash



set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
old_commit=''
arm_names=()
while [ $# -gt 0 ]; do
  case "$1" in
    --old-commit | --arm)
      [ $# -ge 2 ] && [ -n "$2" ] || {
        echo "FAIL setup: $1 takes a value" >&2
        exit 2
      }
      if [ "$1" = --old-commit ]; then old_commit=$2; else arm_names+=("$2"); fi
      shift 2
      ;;
    *)
      echo "FAIL setup: unknown argument '$1': this script takes --old-commit and --arm alone" >&2
      exit 2
      ;;
  esac
done

arms=(
  m-limit-silent:limit-told
  m-limit-kill:limit-child-alive
  m-limit-repeat:limit-told-once
)

select_arms() {
  local name row seen=' '
  run_arms=()
  for name in "$@"; do
    [[ "$seen" != *" $name "* ]] || {
      arm_refusal="--arm $name is named twice"
      return 2
    }
    seen+="$name "
    for row in "${arms[@]}"; do
      [ "${row%%:*}" != "$name" ] || continue 2
    done
    arm_refusal="--arm $name names no arm of this script, whose arms are ${arms[*]%%:*}"
    return 2
  done
  for row in "${arms[@]}"; do
    [ "$#" -eq 0 ] || [[ "$seen" == *" ${row%%:*} "* ]] || continue
    run_arms+=("$row")
  done
}
select_arms "${arm_names[@]}" || {
  echo "FAIL setup: $arm_refusal" >&2
  exit 2
}
proof=$root/scripts/e2e/stale-plugin-background.sh
driver_file=packages/daemon/internal/daemon/stale_plugin_background_live_test.go

# shellcheck source-path=SCRIPTDIR source=lib/live-daemon-proof.sh
. "$root/scripts/e2e/lib/live-daemon-proof.sh"
# shellcheck source-path=SCRIPTDIR source=lib/stale-plugin-control-patch.sh
. "$root/scripts/e2e/lib/stale-plugin-control-patch.sh"
# shellcheck source-path=SCRIPTDIR source=lib/stale-plugin-baseline.sh
. "$root/scripts/e2e/lib/stale-plugin-baseline.sh"

evidence_dir=${STALE_PLUGIN_BACKGROUND_LIMIT_CONTROLS_EVIDENCE_DIR:-$(mktemp -d "${TMPDIR:-/tmp}/legion-e2e-stale-plugin-background-limit-controls-evidence.XXXXXXXX")}
mkdir -p "$evidence_dir"
evidence_dir=$(realpath -e -- "$evidence_dir")
setup_dir=$(mktemp -d "${TMPDIR:-/tmp}/legion-e2e-stale-plugin-background-limit-controls.XXXXXXXX")
controls_started=$SECONDS
outcomes=()

finish() {
  local status=$? verdict_status=0
  rm -rf "$setup_dir"
  (run_verdict "$status" \
    "stale plugin background limit controls e2e: PASS (${outcomes[*]}) in $((SECONDS - controls_started))s (evidence: $evidence_dir)" \
    "stale plugin background limit controls e2e: FAIL at $check (${outcomes[*]:-no arm run}) after $((SECONDS - controls_started))s (evidence: $evidence_dir)") ||
    verdict_status=$?
  transcript_close
  exit "$verdict_status"
}
transcript_to "$evidence_dir/stale-plugin-background-limit-controls.log"
trap finish EXIT

begin inputs
[ -n "${LEGION_OMP_PATH:-}" ] || refuse "LEGION_OMP_PATH is required: stale-plugin-background.sh runs every pane on it"
[ -n "${LEGION_TEST_PG_DSN:+set}" ] || refuse "LEGION_TEST_PG_DSN is required: stale-plugin-background.sh runs each daemon on it"
for tool in go git tar awk jq; do
  command -v "$tool" >/dev/null || fail "$tool is not on PATH"
done
mapfile -t order < <(awk '
  /^func TestStalePluginBackgroundLive\(/ { body = 1; next }
  body && /^}/ { exit }
  body && match($0, /r\.step\("[a-z0-9-]+"/) { print substr($0, RSTART + 8, RLENGTH - 9) }
' "$root/$driver_file")
[ "${#order[@]}" -gt 0 ] || fail "$driver_file's TestStalePluginBackgroundLive names no check in an r.step(\"<name>\", …) call"
note "the driver's checks: ${order[*]}"
note "the arms this run makes: ${run_arms[*]%%:*}"
GIT_INDEX_FILE=$setup_dir/head.index git -C "$root" read-tree HEAD || fail "could not read HEAD's tree into $setup_dir/head.index"
for row in "${arms[@]}"; do
  arm=${row%%:*} want=${row#*:}
  [[ " ${order[*]} " == *" $want "* ]] || fail "the arm $arm must fail at $want, a check the driver does not run"
  patch=$root/scripts/e2e/lib/stale-plugin-control-$arm.patch
  [ -f "$patch" ] || fail "the arm $arm has no control patch $patch"
  paths=$(control_patch_paths "$patch") || refuse "the control patch $patch $paths"
  applied=$(GIT_INDEX_FILE=$setup_dir/head.index git -C "$root" apply --cached --check "$patch" 2>&1) ||
    refuse "the control patch $patch does not apply cleanly to the tree of HEAD: $applied"
  note "$arm: $(paste -sd ' ' <<<"$paths")"
done
pass

begin history
fetch_head_and_main || fail "fetching the history of HEAD and of main with no blobs failed; baseline selection and stamps read both"
if [ -n "$old_commit" ]; then
  stale_plugin_baseline "$root" "$old_commit" || refuse "the explicit old side was refused, or a contract stamp could not be read; see the baseline diagnostic above"
else
  stale_plugin_baseline "$root" || refuse "no suitable default old side or contract stamps; see the baseline diagnostic above"
fi
base_sha=$old_sha
note "old side $base_sha; HEAD $head_sha; old stamp $old_stamp; HEAD stamp $stamp"
pass

begin shared
mkdir -p "$setup_dir/old"
git -C "$root" archive "$base_sha" | tar -x -C "$setup_dir/old" || fail "could not take the tree of $base_sha into $setup_dir/old"
build_daemon_driver "$setup_dir/driver.test" "$stamp" || fail "the driver did not build"
note "the old side's tree of $base_sha in $setup_dir/old; the driver $setup_dir/driver.test, built with the stamp $stamp"
pass

valid_limit_witness() {
  local witness=$1
  [ -f "$witness" ] && jq -e -s '
    def positive_integer: type == "number" and . > 0 and floor == .;
    length == 1 and (.[0] |
      type == "object" and
      .check == "limit-child-alive" and .child == "L0" and
      (.pid | positive_integer) and (.startTicks | positive_integer) and
      (.fromGeneration | positive_integer) and
      (.toGeneration | type == "number" and floor == .) and
      .toGeneration > .fromGeneration and
      (.observedAt | type == "string" and length > 0) and
      .childEnded == true and .markerAbsent == true)
  ' "$witness" >/dev/null 2>&1
}

limit_tellings() {
  local file=$1 worker=$2
  if [ ! -e "$file" ]; then
    echo 0
    return
  fi
  jq -e -s --arg worker "$worker" '[.[] | select(type == "object" and .worker == $worker)] | length' "$file" 2>/dev/null
}

judge_arm() {
  local want=$1 status=$2 checks=$3 at=0 line name verdict detail witness told
  outcome=none arm_why=''
  if [ "$status" -eq 0 ]; then
    arm_why="the run passed every check"
    return
  fi
  if [ ! -s "$checks" ]; then
    outcome=$([ "$status" -eq 2 ] && echo refused || echo none)
    arm_why="the run ended with status $status before its first check"
    return
  fi
  while IFS= read -r line; do
    [[ "$line" =~ ^check\ ([a-z0-9-]+):\ (pass|fail|void)(\ (.*))?$ ]] || {
      arm_why="$checks holds a line that is no check's: $line"
      return
    }
    name=${BASH_REMATCH[1]} verdict=${BASH_REMATCH[2]} detail=${BASH_REMATCH[4]}
    if [ "$name" != "${order[$at]:-}" ]; then
      arm_why="its line $((at + 1)) names $name, where the driver's check $((at + 1)) is ${order[$at]:-none}"
      return
    fi
    at=$((at + 1))
    case "$verdict" in
      void)
        outcome=void arm_why=$line
        return
        ;;
      fail)
        if [ "$name" = "$want" ] && [ "$at" -eq "$(wc -l <"$checks")" ]; then
          case "$want" in
            limit-child-alive)
              witness=${checks%/*}/limit-interrupted-work.jsonl
              if ! valid_limit_witness "$witness"; then
                arm_why="$want failed without one valid witness of L0's interrupted work in $witness"
                return
              fi
              ;;
            limit-told | limit-told-once)
              if ! told=$(limit_tellings "${checks%/*}/tellings.jsonl" L); then
                arm_why="$want failed, and ${checks%/*}/tellings.jsonl cannot be read"
                return
              fi
              if [ "$want" = limit-told ] && [ "$told" -ne 0 ]; then
                arm_why="$want failed, but tellings.jsonl records $told telling(s) of L: the failure is not a missing telling"
                return
              fi
              if [ "$want" = limit-told-once ] && [ "$told" -lt 2 ]; then
                arm_why="$want failed, but tellings.jsonl records $told telling(s) of L: the failure is not a repeated telling"
                return
              fi
              ;;
          esac
          outcome=bites arm_why=$detail
        elif [ "$name" = "$want" ]; then
          arm_why="$want failed, and the run printed further checks after it"
        else
          arm_why="the run failed at $name, not at $want: $detail"
        fi
        return
        ;;
      pass)
        if [ "$name" = "$want" ]; then
          arm_why="$want passed: $detail"
          return
        fi
        ;;
    esac
  done <"$checks"
  arm_why="the run stopped with status $status after ${order[$((at - 1))]}, before $want"
}

run_arm() {
  local arm=$1 want=$2 dir=$evidence_dir/$1 patch status started=$SECONDS refusal
  patch=$root/scripts/e2e/lib/stale-plugin-control-$arm.patch
  rm -rf "$dir"
  mkdir -p "$dir"
  note "bash scripts/e2e/stale-plugin-background.sh --part main --old-commit $base_sha --old-tree $setup_dir/old --control-patch $patch; output in $dir/output.log"
  set +e
  STALE_PLUGIN_BACKGROUND_EVIDENCE_DIR=$dir STALE_PLUGIN_BACKGROUND_DRIVER=$setup_dir/driver.test \
    bash "$proof" --part main --old-commit "$base_sha" --old-tree "$setup_dir/old" --control-patch "$patch" >"$dir/output.log" 2>&1
  status=$?
  set -e
  judge_arm "$want" "$status" "$dir/main/checks.txt"
  case "$outcome" in
    bites)
      echo "arm $arm: bites at $want in $((SECONDS - started))s: $arm_why"
      outcomes+=("$arm bites")
      ;;
    void)
      echo "arm $arm: void in $((SECONDS - started))s: $arm_why"
      outcomes+=("$arm void")
      ;;
    refused)
      refusal=$(grep -m1 '^FAIL ' "$dir/output.log" || true)
      refuse "stale-plugin-background.sh refused the arm $arm's run (exit 2): ${refusal:-see $dir/output.log}"
      ;;
    *)
      echo "arm $arm: no control in $((SECONDS - started))s: $arm_why (see $dir/output.log)"
      outcomes+=("$arm no-control")
      ;;
  esac
}

for row in "${run_arms[@]}"; do
  begin "arm-${row%%:*}"
  note "must fail at ${row#*:}, every check before it passing"
  run_arm "${row%%:*}" "${row#*:}"
done

check=verdict
case " ${outcomes[*]} " in
  *" no-control "*) exit 1 ;;
  *" void "*) exit 2 ;;
esac
run_end
