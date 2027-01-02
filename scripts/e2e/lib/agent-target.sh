# shellcheck shell=bash
# shellcheck disable=SC2034
# What a script that judges agents does in one way on staging and in another on a copy of the system, which
# STAGING_RUN_TARGET=scratch names. The other STAGING_RUN_* settings are those of staging-run.ts.
on_copy() { [ "${STAGING_RUN_TARGET:-staging}" = scratch ]; }

# cluster_of CONTEXT sets the options of kubectl in the array reach. Without a context only the cluster that the script
# runs in is reached on staging, and on a copy the one that the copy's own kubectl knows.
cluster_of() {
  reach=()
  on_copy || reach=(--kubeconfig /dev/null)
  [ -z "$1" ] || reach=(--context "$1")
}

# github PATH prints what GitHub's API answers.
github() {
  if on_copy; then curl -fsS --max-time 60 "${STAGING_RUN_GITHUB_URL%/}/$1"; else gh api --hostname github.com "$1"; fi
}

# dispatch_as_run WORD... runs the command dispatch as the account of the run.
dispatch_as_run() (
  unset DISPATCH_TOKEN AGENT_SECRETS_URL
  export DISPATCH_URL=$STAGING_RUN_DISPATCH_URL
  if on_copy; then
    export DISPATCH_TOKEN=$STAGING_RUN_SCRATCH_TOKEN DISPATCH_SESSION_ID=staging-run-probe DISPATCH_HOST=omp
  else
    export AGENT_SECRETS_URL=$STAGING_RUN_BROKER_URL
  fi
  exec "$STAGING_RUN_DISPATCH_BIN" "$@" </dev/null
)

# can_stop and can_move_back say whether stop_as_person and back_as_person have what they need.
can_stop() { on_copy || [[ ${STAGING_RUN_STOP_COMMAND:-} == /* && -x $STAGING_RUN_STOP_COMMAND ]]; }
can_move_back() { on_copy || [[ ${STAGING_RUN_BACK_COMMAND:-} == /* && -x $STAGING_RUN_BACK_COMMAND ]]; }

# stop_as_person ISSUE moves the issue to Backlog as the person, as it stands now, and back_as_person ISSUE to Todo.
stop_as_person() { move_as_person "$1" backlog "${STAGING_RUN_STOP_COMMAND:-}"; }
back_as_person() { move_as_person "$1" todo "${STAGING_RUN_BACK_COMMAND:-}"; }
move_as_person() {
  local path=/api/v2/issues/$1 sequence
  sequence=$(dispatch_as_run api --path "$path" | jq -er .last_seq) || return 1
  if on_copy; then
    curl -fsS --max-time 60 --request PATCH --header 'X-Dispatch-User: staging-run-probe' --json \
      "{\"status\": \"$2\", \"expected_sequence\": $sequence}" "${STAGING_RUN_DISPATCH_URL%/}$path" >/dev/null
  else
    env "$3" --issue "$1" --expected-sequence "$sequence"
  fi
}
