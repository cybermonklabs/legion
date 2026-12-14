# shellcheck shell=bash disable=SC2154 # root is the caller's
# What the scripts on the rig (lib/live-rig.sh) and the scripts that build a negative control's
# driver from a scratch copy of the checkout do alike. Sourced, never run. The entry script sets
# `root`, the checkout, and defines `say MESSAGE` before it calls controller_rig_omp_binary.

# controller_rig_omp_binary: an issue pod's /opt/omp/bin/omp is the agent-session wrapper script,
# with Oh My Pi's binary beside it as omp.real; the rig reads the binary's embedded natives
# (testbin.OMPHome), which a script has none of, and a pane runs no recorded-id session, so the run
# takes the binary. Where LEGION_OMP_PATH is such a wrapper, it exports LEGION_OMP_PATH as the
# omp.real beside it and says so; otherwise it changes nothing.
controller_rig_omp_binary() {
  if [ -n "${LEGION_OMP_PATH:-}" ] && [ -x "$(dirname "$LEGION_OMP_PATH")/omp.real" ] && [ "$(head -c 2 "$LEGION_OMP_PATH")" = '#!' ]; then
    LEGION_OMP_PATH="$(dirname "$LEGION_OMP_PATH")/omp.real"
    export LEGION_OMP_PATH
    say "LEGION_OMP_PATH is the agent-session wrapper; the run takes the binary beside it, $LEGION_OMP_PATH"
  fi
}

# controller_rig_unset_session: the session's own Legion variables name this pod's daemon and
# issue, which the driver must not reach, so the rig's subshell unsets them before its run.
controller_rig_unset_session() {
  unset LEGION_BOOT_TOKEN_FILE LEGION_DAEMON_URL LEGION_GENERATION LEGION_ISSUE LEGION_PROJECT LEGION_ROLE \
    LEGION_STATE_DIR LEGION_TREE LEGION_WORKSPACE LEGION_WORKSPACE_RECREATED
}

# controller_rig_prebuilt PREBUILT CHECKOUT: in the rig's subshell, where PREBUILT names a build
# Job's directory, the run takes the driver, legion and Dispatch from it (LIVE_RIG_PREBUILT,
# LEGION_E2E_LEGION_BINARY, LEGION_E2E_PREBUILT_ENVOY), and the driver is told its checkout,
# CHECKOUT, and its nats-server (LEGION_E2E_NATS_BIN, the one on PATH where unset). Where PREBUILT
# is empty it changes nothing.
controller_rig_prebuilt() {
  [ -n "$1" ] || return 0
  export LIVE_RIG_PREBUILT=$1 LEGION_E2E_LEGION_BINARY=$1/legion LEGION_E2E_PREBUILT_ENVOY=$1
  export LEGION_E2E_CHECKOUT_ROOT=$2 LEGION_E2E_NATS_BIN=${LEGION_E2E_NATS_BIN:-$(command -v nats-server)}
}

# controller_rig_scratch_copy DIR [PATH...]: a scratch copy of the checkout in DIR, its working tree
# as it stands, or only the PATHs of it, with no .git, no .jj (a second working copy of a jj
# workspace) and no node_modules. The caller installs the copy's packages where it needs them and
# lays its mutation over it.
controller_rig_scratch_copy() {
  local dir=$1
  shift
  mkdir -p "$dir" &&
    tar -C "$root" --exclude=./.git --exclude=./.jj --exclude=node_modules -cf - "${@:-.}" | tar -C "$dir" -xf -
}

# controller_rig_control_driver CONTROL COPY DRIVER EVIDENCE LOG: builds DRIVER, the daemon
# package's `-tags e2e` test binary, from COPY, a scratch copy of the checkout's Go workspace
# (go.work, go.work.sum and every module go.work uses, at the paths they have here, so the build
# takes this checkout's dependency versions) with CONTROL's mutation laid over it
# (scripts/e2e/scratch-world/mutate.mjs). It writes the mutation's diff of packages/daemon/internal
# to EVIDENCE/mutation.diff and appends the mutation's and the build's output to LOG. A step that
# fails, a mutation that changed nothing among them, returns 1 once `say` has said which.
controller_rig_control_driver() {
  local control=$1 copy=$2 driver=$3 evidence=$4 log=$5 workspace status=0
  local -a paths
  workspace=$(go -C "$root" work edit -json "$root/go.work") || { say "could not read the Go workspace"; return 1; }
  mapfile -d '' -t paths < <(jq -j '.Use[].DiskPath + "\u0000"' <<<"$workspace")
  [ "${#paths[@]}" -gt 0 ] || { say "the Go workspace names no module"; return 1; }
  controller_rig_scratch_copy "$copy" go.work go.work.sum "${paths[@]}" || { say "could not make the scratch copy"; return 1; }
  bun "$root/scripts/e2e/scratch-world/mutate.mjs" "$copy" "$control" >>"$log" 2>&1 ||
    { say "the $control mutation did not apply; see $log"; return 1; }
  diff -ru "$root/packages/daemon/internal" "$copy/packages/daemon/internal" >"$evidence/mutation.diff" || status=$?
  [ "$status" -eq 1 ] || { say "the scratch copy differs from the checkout in no line of packages/daemon/internal (diff exited $status)"; return 1; }
  say "the scratch copy carries the $control mutation ($(grep -c '^[-+][^-+]' "$evidence/mutation.diff") changed lines; $evidence/mutation.diff)"
  go -C "$copy/packages/daemon" test -c -tags e2e -vet=off -o "$driver" ./internal/daemon >>"$log" 2>&1 ||
    { say "the $control control's driver did not build from the scratch copy; see $log"; return 1; }
}
