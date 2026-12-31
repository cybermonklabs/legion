#!/usr/bin/env bash
# shellcheck disable=SC2016 # the sed patterns hold the scripts' own variables
set -euo pipefail
here=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
root=$(cd -- "$here/.." && pwd)
# shellcheck source=bazel/sh/test-lib.sh
. "$root/bazel/sh/test-lib.sh"
# shellcheck source=bazel/sh/sign-in-watch.sh
. "$root/bazel/sh/sign-in-watch.sh"
test_dir=$(mktemp -d "${TEST_TMPDIR:-${TMPDIR:-/tmp}}/sign-in-files.XXXXXXXX")
trap 'rm -rf -- "$test_dir"' EXIT

lines() { lines_of "$here/e2e/$1" "/$2/,/$3/" || exit 1; }

lines_run() {
  local script=$1 cleaners=$2 from=$3 name
  shift 3
  {
    printf 'set -Eeo pipefail\nroot=%q watch=%q\n' "$root" "$watch"
    cat <<'PREAMBLE'
command_not_found_handle() { :; }
gh() { :; }
tmux() { :; }
docker() { :; }
kill() { :; }
psql() { :; }
timeout() { shift; "$@"; }
note() { :; }
fail() { echo "FAIL: $*" >&2; exit 1; }
refuse() { fail "$@"; }
run_verdict() { exit "$1"; }
ran=0 passed=0
key_file=$watch/given/token model_key_file=$watch/given/token codex_key_file=$watch/given/token
agent_key_file=$watch/given/agent-token codex_key=$(<"$key_file") codex_private_dir='' cleanup_running=false
model_base_url=http://model.example.test codex_base_url=http://model.example.test codex_model=model
model_id=anthropic/model claude_model=model private_logs=$watch/kept/work/logs
model_route=key-file hosts=real needs_model=1 gateway_audience=model gateway_keep_seconds=60
work=$watch/kept/work evidence=$watch/kept/work scratch=$watch/kept/work version_news_evidence=$watch/kept/work
. "$root/scripts/e2e/lib/model-endpoint.sh"
jwt_exp() { echo 4102444800; }
refresh_gateway_token() { :; }
daemon_writes() {
  mkdir -p "$state/secrets/claim-gh"
  cp "$key_file" "$state/secrets/claim-gh/hosts.yml"
}
pass() { [ "$(model_get "$model_base_url" "$key_file" /dev/null)" = 200 ] || fail "the gateway refuses the token"; }
PREAMBLE
    [ "$script" = none ] || lines_of "$here/e2e/$script" '/^secrets=.*mktemp/' || exit 1
    for name in $cleaners; do lines "$from" "^$name() {\$" '^}$'; done
    lines_of "$here/e2e/$from" '/^trap .* \(EXIT\|TERM\)$\|^arm_signal_traps$/' || exit 1
    while (($#)); do
      if [ "$1" = call ]; then
        printf '%s\n' "$2"
        shift 2
      else
        lines "$1" "$2" "$3"
        shift 3
      fi
    done
    printf '%s\n' "${last_line:-}"
    [ -z "$term" ] || end_by_term
  } >"$watch/lines.sh"
  bash "$watch/lines.sh"
}

claude_backend_tmux() {
  state=$watch/kept/work/state lines_run claude-backend-tmux.sh cleanup claude-backend-tmux.sh \
    lib/tmux-deployment.sh '^make_state_dir() {$' '^}$' \
    claude-backend-tmux.sh '^make_state_dir$' '^chmod 0700 ' call daemon_writes \
    claude-backend-tmux.sh '^(umask 077 .*claude-model-key' '^note "the Claude Code implementer' \
    claude-backend-tmux.sh '^if \[ -n "$model_base_url" \] && \[ "$agent_key_file" != "$key_file" \]; then$' '^fi$'
}
tmux_proof() {
  state=$watch/kept/work/state lines_run "$1" cleanup lib/tmux-proof.sh \
    lib/tmux-deployment.sh '^make_state_dir() {$' '^}$' \
    lib/tmux-proof.sh '^  make_state_dir$' '^  chmod 0700 ' call daemon_writes \
    lib/tmux-proof.sh '^  if \[ "$model_route" = key-file \]; then$' '^  fi$'
}
workflow_production() { tmux_proof workflow-production.sh; }
multi_task_release() { tmux_proof multi-task-release.sh; }
single_node_acceptance() {
  lines_run single-node-acceptance.sh 'teardown cleanup' single-node-acceptance.sh \
    single-node-acceptance.sh '^if \[ "$model_route" = key-file \]; then$' '^fi$'
}
clean_session_stop_tmux() {
  lines_run none 'cleanup' clean-session-stop-tmux.sh \
    clean-session-stop-tmux.sh '^host_bin=' '^  "LEGION_E2E_MODEL_KEY_FILE'
}
envoy_session_states() {
  lines_run none cleanup envoy-session-states.sh \
    envoy-session-states.sh '^if \[ -n "$needs_model" \]; then$' '^fi$'
}
nats_callout_sessions() {
  lines_run none 'teardown cleanup' nats-callout-sessions.sh \
    nats-callout-sessions.sh '^  mkdir -p "$work\/bin" "$work\/real"' '^    "LEGION_E2E_CODEX_KEY_FILE.*"$codex_model"$'
}
envoy_session_delivery() {
  lines_run none cleanup envoy-session-delivery.sh \
    envoy-session-delivery.sh '^  codex_private_dir=' '^    fail ' \
    envoy-session-delivery.sh '^  (umask 077 .*"$codex_key"' '^  responses_turn_preflight '
}
approved_version_news() {
  lines_run none finish approved-version-news.sh \
    approved-version-news.sh '^mint_gateway_token() {$' '^}$' \
    approved-version-news.sh '^if \[ -n "$gateway_audience" \]; then$' '^fi$'
}
multi_repo_state() {
  MULTIREPO_EVIDENCE_DIR=$watch/kept/work LEGION_E2E_DAEMON_URL=http://daemon.example.test \
    dispatch_token=$(<"$watch/given/token") daemon_token=$(<"$watch/given/token") last_line='state_raw first >/dev/null' lines_run none 'arm_signal_traps cleanup' multi-repo-acceptance.sh \
    multi-repo-acceptance.sh '^curl_configs=.*mktemp' '^)$\|^printf .*"$daemon_token"' \
    multi-repo-acceptance.sh '^raw_fetch() {$' '^}$' \
    multi-repo-acceptance.sh '^state_raw() {$' '^}$'
}
multi_repo_acceptance() {
  LEGION_E2E_REPO_T=one/tools LEGION_E2E_REPO_C=one/consumer LEGION_E2E_REPO_X=one/control \
    LEGION_E2E_REPO_O=two/other LEGION_E2E_PIN_FILE=pin LEGION_E2E_DAEMON_URL=http://daemon.example.test \
    LEGION_E2E_DAEMON_TOKEN_FILE=$watch/given/token DISPATCH_URL=http://dispatch.example.test \
    DISPATCH_TOKEN_FILE=$watch/given/token MULTIREPO_EVIDENCE_DIR=$watch/kept/work \
    bash "$here/e2e/multi-repo-acceptance.sh" done CORE-1
}
operator_dispatch() {
  bash -euc '. "$1"; fail() { echo "FAIL: $*" >&2; exit 1; }; operator_dispatch; [ -n "$operator_dispatch_token" ]' - \
    "$here/e2e/lib/operator-dispatch.sh"
}
forward_count() {
  bash "$here/e2e/forward-count.sh" --from 2026-01-01 --out "$watch/kept/work"
}

stand_in_bun() {
  stand_in bun <<'STANDIN'
code=$(<"$watch/given/status")
case $1 in
  */operator-dispatch.ts)
    cat "$watch/given/token" >"$2"
    echo signed >>"$watch/calls"
    grep -rlF -- "$sign_in" "$watch/kept" | sed 's/^/kept /' >>"$watch/calls"
    stat -c 'private %a %n' "$(dirname -- "$2")" >>"$watch/calls"
    [[ $code == 200 || -e $watch/given/collect ]] || { echo '{"error": "no profile"}'; exit 1; }
    echo '{"file": "envoy.json", "url": "http://dispatch.example.test"}'
    ;;
  *)
    [[ $code == 200 && $(<"$(sed 's/.* --token-file \([^ ]*\) .*/\1/' <<<"$*")") == "$sign_in" ]] || exit 1
    : >"$watch/kept/work/returns.jsonl"
    ;;
esac
STANDIN
}

prepare() {
  local program
  cp "$watch/given/token" "$watch/given/agent-token"
  cat >"$watch/given/answer" <<'ANSWER'
{"status": "completed", "data": [{"id": "model"}], "error": null, "output": [
  {"type": "message", "role": "assistant", "content": [{"type": "output_text", "text": "ready"}]}]}
ANSWER
  stand_in_curl
  stand_in_bun
  for program in gh tq; do stand_in "$program" <<<''; done
  export LEGION_E2E_ANTHROPIC_KEY_FILE=$watch/given/token
  case $1 in
    approved_version_news)
      sign_in=$sign_in.$sign_in.$sign_in
      printf '%s' "$sign_in" | tee "$watch/given/token" >"$watch/given/answer"
      ;;
    forward_count) : >"$watch/given/collect" ;;
    multi_repo_*)
      echo '{"status": "ok"}' >"$watch/given/answer"
      return
      ;;
  esac
  : >"$watch/given/refuse-unsigned"
}

for run in claude_backend_tmux workflow_production multi_task_release single_node_acceptance clean_session_stop_tmux \
  envoy_session_states nats_callout_sessions envoy_session_delivery approved_version_news operator_dispatch forward_count; do
  for code in 200 401; do count watched_run "$run" "$code" folder "$run"; done
done
for run in claude_backend_tmux workflow_production multi_task_release single_node_acceptance clean_session_stop_tmux \
  envoy_session_states nats_callout_sessions envoy_session_delivery multi_repo_state; do
  count watched_run "$run" TERM folder "$run"
done
count watched_run multi_repo_state 200 folder multi_repo_state
count watched_run multi_repo_acceptance unusable folder multi_repo_acceptance
summary "no end-to-end run keeps a sign-in in a saved folder"
