#!/usr/bin/env bash
# The daemon's host starter puts each answer in a 2 GiB systemd user
# scope with no swap, preserves its stdin and exit status, and survives a scoped OOM kill.
#
#   gh workflow run e2e.yaml --ref <branch> -f script=answer-scope-host.sh
#   bash scripts/e2e/answer-scope-host.sh
#   ANSWER_SCOPE_HOST_CONTROL=1 bash scripts/e2e/answer-scope-host.sh
#   ANSWER_SCOPE_HOST_CONTROL=2 bash scripts/e2e/answer-scope-host.sh
#
# Run on a disposable amd64 Linux host with Go, gh, jq, passwordless sudo, systemd-run, systemctl,
# loginctl and a unified cgroup v2 hierarchy with memory delegated to the user manager. Never run
# the proof inside an issue pod. The default run tests the checkout and then runs both controls:
# stop the user manager, then remove only MemoryMax from the scope via a Go overlay. Each control
# fails by design when run alone. The hosted job has 20 minutes for setup, builds and all legs.
# Evidence stays in ANSWER_SCOPE_EVIDENCE_DIR or a fresh directory under TMPDIR.
set -Eeuo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
evidence=${ANSWER_SCOPE_EVIDENCE_DIR:-$(mktemp -d "${TMPDIR:-/tmp}/legion-answer-scope-evidence.XXXXXXXX")}
mkdir -p "$evidence"
# shellcheck source-path=SCRIPTDIR source=lib/transcript.sh
. "$root/scripts/e2e/lib/transcript.sh"
transcript_to "$evidence/transcript.log"
# shellcheck source-path=SCRIPTDIR source=lib/run-verdict.sh
. "$root/scripts/e2e/lib/run-verdict.sh"

started=$SECONDS
check=setup
# The failure the verdict names. Its name is this script's own: lib/start-settings.test.ts reads every
# script's variables as one namespace, and fail's message holds whatever its callers pass.
scope_failure=
work=
linger_enabled=0
control=${ANSWER_SCOPE_HOST_CONTROL:-0}
scoped_line="answers: each answer's Oh My Pi runs in a 2 GiB systemd user scope"
shared_line="answers: each answer's Oh My Pi shares the daemon's memory: "
unlimited_reason='memory.max is "max", want 2147483648'
no_manager_failure='probe could not reach the stopped user manager'
unlimited_failure='probe read memory.max as max'
verdict='answer scope host e2e'

begin() { check=$1; check_started=$SECONDS; printf '== %s\n' "$check"; }
pass() { printf 'ok %s (%ss)\n' "$check" "$((SECONDS - check_started))"; }
fail() { scope_failure=$*; printf 'FAIL %s: %s\n' "$check" "$scope_failure" >&2; exit 1; }

cleanup() {
  local rc=$?
  trap - ERR
  if [ "$linger_enabled" = 1 ] && ! timeout 30 sudo -n loginctl disable-linger "$USER"; then
    printf 'FAIL teardown: could not disable linger for %s\n' "$USER" >&2
    rc=1; check=teardown; scope_failure='could not disable linger'
  fi
  if [ -n "$work" ] && ! rm -rf -- "$work"; then
    printf 'FAIL teardown: could not remove %s\n' "$work" >&2
    rc=1; check=teardown; scope_failure='could not remove work directory'
  fi
  printf 'evidence: %s\n' "$evidence"
  run_verdict "$rc" "$verdict: PASS in $((SECONDS - started))s" \
    "$verdict: FAIL at $check: ${scope_failure:-run stopped before the check finished}"
}
trap cleanup EXIT
trap 'fail "line $LINENO exited with status $?"' ERR

begin prerequisites
[[ $(uname -s) == Linux && $(uname -m) == x86_64 ]] || fail 'requires amd64 Linux'
[[ $control == [012] ]] || fail 'ANSWER_SCOPE_HOST_CONTROL must be 0, 1 or 2'
for tool in sudo systemd-run systemctl loginctl go gh jq timeout; do
  command -v "$tool" >/dev/null || fail "$tool is not on PATH"
done
[[ $(stat -fc %T /sys/fs/cgroup) == cgroup2fs ]] || fail '/sys/fs/cgroup is not unified cgroup v2'
sudo -n true || fail 'sudo -n true failed; passwordless sudo is required'
USER=$(id -un)
uid=$(id -u)
export USER
unset OMP_SESSION_SQL_DSN_FILE
pass

begin binaries
work=$(mktemp -d "${TMPDIR:-/tmp}/legion-answer-scope.XXXXXXXX")
args=()
if [ "$control" = 2 ]; then
  source_file=$root/packages/daemon/internal/daemon/answer_start.go
  replacement=$work/answer_start.go
  # Remove exactly the MemoryMax argument pair, leaving the swap property and the probe intact.
  awk -v needle='"-p", "MemoryMax=" + answerMemoryGiB + "G", ' '
    at = index($0, needle) {
      $0 = substr($0, 1, at - 1) substr($0, at + length(needle))
      changed++
      if (index($0, needle)) exit 1
    }
    { print }
    END { if (changed != 1) exit 1 }
  ' "$source_file" >"$replacement" || fail 'MemoryMax control must change exactly one line in answer_start.go'
  jq -n --arg source "$source_file" --arg replacement "$replacement" \
    '{Replace: {($source): $replacement}}' >"$work/overlay.json"
  args=(-overlay "$work/overlay.json")
  diff -u "$source_file" "$replacement" >"$evidence/memory-max-overlay.diff" ||
    [ "$?" = 1 ] || fail 'could not record the MemoryMax overlay diff'
fi
export CGO_ENABLED=0
go -C "$root/packages/daemon" build "${args[@]}" -o "$work/legion" ./cmd/legion
go -C "$root/packages/daemon" test -c -tags e2e "${args[@]}" -o "$work/answer-scope.test" ./internal/daemon/
pass

begin user-manager
export XDG_RUNTIME_DIR=/run/user/$uid
export DBUS_SESSION_BUS_ADDRESS=unix:path=$XDG_RUNTIME_DIR/bus
user_unit=user@$uid.service
if [ "$control" = 1 ]; then
  # A login session can keep the manager alive after disable-linger. Refuse to stop the unit
  # if it contains the proof itself, and stop only the manager, not the user's login sessions.
  if grep -Fq "/$user_unit/" /proc/self/cgroup; then
    fail "$user_unit contains the proof; run the control outside the user manager"
  fi
  timeout 30 sudo -n loginctl disable-linger "$USER" || fail "could not disable linger for $USER"
  if [ -e "$XDG_RUNTIME_DIR/bus" ]; then
    timeout 30 sudo -n systemctl stop "$user_unit" || fail "could not stop $user_unit"
  fi
  deadline=$((SECONDS + 30))
  while [ -e "$XDG_RUNTIME_DIR/bus" ]; do
    ((SECONDS < deadline)) || fail "timed out waiting for $XDG_RUNTIME_DIR/bus to disappear"
    sleep 1
  done
  printf 'user manager stopped: %s is absent\n' "$XDG_RUNTIME_DIR/bus"
else
  timeout 30 sudo -n loginctl enable-linger "$USER" || fail "could not enable linger for $USER"
  linger_enabled=1
  deadline=$((SECONDS + 30))
  state=
  while :; do
    if [ -S "$XDG_RUNTIME_DIR/bus" ]; then
      state=$(timeout 2 systemctl --user is-system-running 2>&1) || :
      case $state in running|degraded) break ;; esac
    fi
    ((SECONDS < deadline)) || fail "timed out waiting for $XDG_RUNTIME_DIR/bus and systemctl --user (last state: ${state:-no reply})"
    sleep 1
  done
  printf 'user manager: %s\n' "$state"
  controllers=/sys/fs/cgroup/user.slice/user-$uid.slice/$user_unit/cgroup.controllers
  tee "$evidence/user-controllers.txt" <"$controllers" || fail "could not read $controllers"
  grep -qw memory "$evidence/user-controllers.txt" || fail "memory controller is missing from $controllers"
fi
pass

begin config-check-scope-line
a27_late_scope_warning() {
  grep -Fq -- "$shared_line"'systemd-run probe failed:' "$1"
}

# Runtime tmux reads local session files, so this host check needs no conversation database or
# worker image. Config validation only resolves gh and the leak checker. It runs omp --version.
mkdir -p "$work/home" "$work/state/bin"
umask 077
printf '%s\n' 'operator-fixture' >"$work/operator-token"
cat >"$work/legion.yaml" <<EOF
project: DEMO
state_dir: "$work/state"
postgres_dsn: postgres://legion@127.0.0.1:1/legion
operator_token_file: ./operator-token
runtime: tmux
answers:
  routes_file: ./models.yml
  providers:
    openai: {base_url: https://gateway.internal.example/openai, api_key_command: "exit 1"}
  prices:
    openai/gpt-6.1: {input: 1, output: 1, cache_write: 1, cache_read: 1}
EOF
printf '%s\n' 'providers:' '  openai: {api: openai-responses}' >"$work/models.yml"
printf '%s\n' '#!/bin/sh' '[ "$1" = --version ] && printf "%s\n" 17.2.3-scope-fixture' >"$work/omp"
printf '%s\n' '#!/bin/sh' 'exit 1' >"$work/public-leak-check.sh"
chmod 700 "$work/omp" "$work/public-leak-check.sh"
# Start with a clean environment: in particular neither KUBERNETES_SERVICE_HOST nor a live
# session DB or operator credential can leak into config check. Tmux requires state/bin first.
env -i PATH="$work/state/bin:$PATH" HOME="$work/home" TMPDIR="$work" \
  XDG_RUNTIME_DIR="$XDG_RUNTIME_DIR" DBUS_SESSION_BUS_ADDRESS="$DBUS_SESSION_BUS_ADDRESS" \
  LEGION_OMP_PATH="$work/omp" PUBLIC_LEAK_CHECK="$work/public-leak-check.sh" \
  "$work/legion" config check --config "$work/legion.yaml" 2>&1 | tee "$evidence/config-check.log" ||
  fail 'legion config check did not complete; see config-check.log'

if grep -Fxq -- "$scoped_line" "$evidence/config-check.log"; then
  pass
elif [ "$control" = 1 ] && a27_late_scope_warning "$evidence/config-check.log"; then
  # This config has no Dispatch URL. Keep the successful check output but suppress only its
  # no-scope warning, and require the same reader to reject that result.
  warning_removed="$evidence/config-check-no-shared-memory-warning.log"
  grep -Fv -- "$shared_line" "$evidence/config-check.log" >"$warning_removed" ||
    fail 'warning removal must leave the rest of the stock config output intact'
  if a27_late_scope_warning "$warning_removed"; then
    fail 'the no-scope reader accepted config output with the warning suppressed'
  fi
  printf '%s\n' 'A27 suppressed shared-memory warning was rejected'
  fail "$no_manager_failure"
elif [ "$control" = 2 ] && grep -Fxq -- "$shared_line$unlimited_reason" "$evidence/config-check.log"; then
  # Keep going so the same mutation must fail the driver's probe independently.
  printf 'FAIL %s: %s\n' "$check" "$unlimited_failure" >&2
else
  fail 'missing the exact 2 GiB scope line; see config-check.log'
fi

begin scope-leg2
leg2_status=(0 0)
"$work/answer-scope.test" scope-leg2 2>&1 | tee "$evidence/scope-leg2.log" || leg2_status=("${PIPESTATUS[@]}")
[ "${leg2_status[1]}" = 0 ] || fail 'could not record scope-leg2.log'
if [ "${leg2_status[0]}" = 0 ]; then
  pass
elif [ "$control" = 2 ] && [ "${leg2_status[0]}" = 1 ] &&
  grep -Fxq -- "scope-leg2: probe: $unlimited_reason" "$evidence/scope-leg2.log"; then
  fail "$unlimited_failure"
else
  fail 'driver did not verify the cgroup limits, stdin and exit status; see scope-leg2.log'
fi

begin scope-leg3
"$work/answer-scope.test" scope-leg3 2>&1 | tee "$evidence/scope-leg3.log" ||
  fail 'driver did not verify the scoped SIGKILL and recovery; see scope-leg3.log'
pass

run_control() {
  local arm=$1 dir=$evidence/$2 want=$3
  local -a status=(0 0)
  mkdir -p "$dir"
  ANSWER_SCOPE_HOST_CONTROL="$arm" ANSWER_SCOPE_EVIDENCE_DIR="$dir" \
    bash "$root/scripts/e2e/answer-scope-host.sh" 2>&1 | tee "$dir/arm-output.log" || status=("${PIPESTATUS[@]}")
  [ "${status[*]}" = '1 0' ] || fail "expected control exit 1 and tee exit 0, got ${status[*]}"
  [ "$(tail -n 1 "$dir/arm-output.log")" = "$verdict: FAIL at $want" ] ||
    fail "control did not fail at $want; see $dir/arm-output.log"
}

if [ "$control" = 0 ]; then
  begin negative-control-no-user-manager
  run_control 1 "$check" "config-check-scope-line: $no_manager_failure"
  grep -Fxq -- 'A27 suppressed shared-memory warning was rejected' "$evidence/$check/arm-output.log" ||
    fail 'the no-user-manager arm did not run the suppressed-warning control'
  pass

  begin negative-control-no-memory-max
  run_control 2 "$check" "scope-leg2: $unlimited_failure"
  grep -Fxq -- "FAIL config-check-scope-line: $unlimited_failure" "$evidence/$check/arm-output.log" ||
    fail 'control did not also fail leg 1 at the exact shared-memory line'
  pass
fi
run_end
