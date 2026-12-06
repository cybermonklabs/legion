# shellcheck shell=bash
# What controller-priority-action.sh and controller-scratch.sh do alike before and inside the rig's
# run (lib/live-rig.sh). Sourced, never run. The entry script defines `say MESSAGE` before it calls
# controller_rig_omp_binary.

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
