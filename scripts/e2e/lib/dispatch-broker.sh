# shellcheck shell=bash disable=SC2154,SC2034 # root, work and evidence are the caller's (lib/rig.sh), and bun_bin with dispatch_broker_program; the arrays are the caller's to read
# dispatch_broker_program, where the caller sets it, names a fake broker for dispatch_broker_start to run on bun_bin in place of building cipher-fake: the Bazel verification-results proof sets it to its bundle's fake-broker.js.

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
  local log="$evidence/logs/dispatch_broker.log" port identity="$work/dispatch-broker-identity" broker="$work/bin/cipher-fake"
  local program=${dispatch_broker_program:-packages/envoy/cmd/cipher-fake}
  : >"$log"
  if [ -n "${dispatch_broker_program:-}" ]; then
    FAKE_BROKER_PORT='' start_process dispatch_broker "$bun_bin" "$dispatch_broker_program"
  else
    mkdir -p "$work/bin"
    go -C "$root/packages/envoy" build -o "$broker" ./cmd/cipher-fake || fail "./cmd/cipher-fake did not build"
    FAKE_BROKER_PORT='' start_process dispatch_broker "$broker"
  fi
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
  note "the daemon's secrets broker: $program at $dispatch_broker_url (dispatch_token_broker)"
}
