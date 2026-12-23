# shellcheck shell=bash disable=SC2154,SC2034 # root, work and evidence are the caller's (lib/rig.sh); the arrays are the caller's to read
# The secrets broker of a proof that runs a Legion daemon on its own Dispatch. A daemon that
# configures dispatch_url refuses to boot without dispatch_token_broker (bootreads.go,
# sharedBearerRefusal), so the daemon trades its machine identity at a broker for a token of the
# session legion-daemon:<PROJECT>, and Dispatch reads that token back at the same broker. The broker
# is this checkout's packages/dispatch/e2e/fake-broker.ts, which mints the daemon's token (projects
# [PROJECT], scope legion-status) and answers Dispatch's introspection of it. It checks no subject
# token and no caller, so the identity file the daemon presents is a placeholder.
#
# Sourced, never run, after lib/rig.sh (start_process, await_start, report_port). It records the
# caller's own AGENT_SECRETS_URL, AGENT_SECRETS_MACHINE_IDENTITY and AGENT_SECRETS_MACHINE_TOKEN_FILE
# when it is sourced. dispatch_broker_start needs bun and this checkout's node_modules (bun install),
# starts the broker as the service dispatch_broker on a port the kernel chose, and sets:
#   dispatch_broker_url            the broker's URL
#   dispatch_broker_dispatch_env   DISPATCH_AGENT_SECRETS_URL and _ACCOUNT_TOKEN_FILE, for Dispatch
#   dispatch_broker_daemon_env     AGENT_SECRETS_URL, AGENT_SECRETS_MACHINE_IDENTITY=kubernetes and
#                                  AGENT_SECRETS_MACHINE_TOKEN_FILE, for the daemon's own process
#                                  alone: pass them with env right before `legion start`, inside any
#                                  agent-secrets run that wraps the daemon
#   dispatch_broker_client_preamble shell text that gives the three names back the caller's own
#                                  values, for every command the daemon runs that calls the real
#                                  broker (lib/github-apps.sh's github_apps_client_preamble)
# The legion.yaml of the daemon sets dispatch_token_broker: true. Under tmux it keeps
# dispatch_token_file, which is then the bearer of Claude Code panes alone: the daemon registers
# each Oh My Pi pane's session and key at this broker before the pane opens, and the pane trades
# here for a token of its own session (packages/dispatch/e2e/fake-broker-pane.ts).

dispatch_broker_url=
dispatch_broker_dispatch_env=()
dispatch_broker_daemon_env=()
dispatch_broker_pid=
dispatch_broker_client_preamble=
for _dispatch_broker_name in AGENT_SECRETS_URL AGENT_SECRETS_MACHINE_IDENTITY AGENT_SECRETS_MACHINE_TOKEN_FILE; do
  if [ -n "${!_dispatch_broker_name+set}" ]; then
    dispatch_broker_client_preamble+="export $_dispatch_broker_name=$(printf '%q' "${!_dispatch_broker_name}"); "
  else
    dispatch_broker_client_preamble+="unset $_dispatch_broker_name; "
  fi
done
unset _dispatch_broker_name

dispatch_broker_start() {
  local log="$evidence/logs/dispatch_broker.log" port identity="$work/dispatch-broker-identity"
  local pane_project=${1:-}
  : >"$log"
  # An empty FAKE_BROKER_PORT is the unset one to harness-ports.ts: the kernel chooses the port.
  FAKE_BROKER_PORT='' FAKE_BROKER_PANE_PROJECT="$pane_project" \
    start_process dispatch_broker bun "$root/packages/dispatch/e2e/fake-broker.ts"
  await_start dispatch_broker "$dispatch_broker_pid" 120 "the fake secrets broker to report its port" \
    report_port "$log" 'fake broker listener on 127\.0\.0\.1:'
  port=$(report_port "$log" 'fake broker listener on 127\.0\.0\.1:') || fail "the fake secrets broker reported no port in $log"
  (umask 077 && printf 'dispatch-broker-subject-%s\n' "$$" >"$identity")
  dispatch_broker_url="http://127.0.0.1:$port"
  dispatch_broker_dispatch_env=(
    DISPATCH_AGENT_SECRETS_URL="$dispatch_broker_url"
    DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE="$root/packages/dispatch/e2e/fake-broker-account-token"
  )
  dispatch_broker_daemon_env=(
    AGENT_SECRETS_URL="$dispatch_broker_url"
    AGENT_SECRETS_MACHINE_IDENTITY=kubernetes
    AGENT_SECRETS_MACHINE_TOKEN_FILE="$identity"
  )
  note "the daemon's secrets broker: packages/dispatch/e2e/fake-broker.ts at $dispatch_broker_url (dispatch_token_broker)"
}
