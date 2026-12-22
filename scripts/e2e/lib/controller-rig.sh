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
# Job's directory, the run takes the driver, legion with the legiond beside it, and Dispatch from it
# (LIVE_RIG_PREBUILT, LEGION_E2E_LEGION_BINARY, LEGION_E2E_PREBUILT_ENVOY), and the driver is told
# its checkout, CHECKOUT. The nats-server is require_nats_server's: LEGION_E2E_NATS_BIN where the
# caller set it, else the one packages/envoy links, built for the run. Where PREBUILT is empty it
# changes nothing.
controller_rig_prebuilt() {
  [ -n "$1" ] || return 0
  export LIVE_RIG_PREBUILT=$1 LEGION_E2E_LEGION_BINARY=$1/legion LEGION_E2E_PREBUILT_ENVOY=$1
  export LEGION_E2E_CHECKOUT_ROOT=$2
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
