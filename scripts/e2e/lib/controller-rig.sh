# shellcheck shell=bash disable=SC2154 # root is the caller's

controller_rig_omp_binary() {
  if [ -n "${LEGION_OMP_PATH:-}" ] && [ -x "$(dirname "$LEGION_OMP_PATH")/omp.real" ] && [ "$(head -c 2 "$LEGION_OMP_PATH")" = '#!' ]; then
    LEGION_OMP_PATH="$(dirname "$LEGION_OMP_PATH")/omp.real"
    export LEGION_OMP_PATH
    say "LEGION_OMP_PATH is the agent-session wrapper; the run takes the binary beside it, $LEGION_OMP_PATH"
  fi
}

controller_rig_unset_session() {
  unset LEGION_BOOT_TOKEN_FILE LEGION_DAEMON_URL LEGION_GENERATION LEGION_ISSUE LEGION_PROJECT LEGION_ROLE \
    LEGION_STATE_DIR LEGION_TREE LEGION_WORKSPACE LEGION_WORKSPACE_RECREATED
}

controller_rig_prebuilt() {
  [ -n "$1" ] || return 0
  export LIVE_RIG_PREBUILT=$1 LEGION_E2E_LEGION_BINARY=$1/legion LEGION_E2E_PREBUILT_ENVOY=$1
  export LEGION_E2E_CHECKOUT_ROOT=$2 LEGION_E2E_NATS_BIN=${LEGION_E2E_NATS_BIN:-$(command -v nats-server)}
}

controller_rig_scratch_copy() {
  local dir=$1
  shift
  mkdir -p "$dir" &&
    tar -C "$root" --exclude=./.git --exclude=./.jj --exclude=node_modules -cf - "${@:-.}" | tar -C "$dir" -xf -
}
