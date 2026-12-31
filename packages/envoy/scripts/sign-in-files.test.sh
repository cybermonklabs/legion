#!/usr/bin/env bash
set -euo pipefail
here=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
root=$(cd -- "$here/../../.." && pwd)
# shellcheck source=bazel/sh/test-lib.sh
. "$root/bazel/sh/test-lib.sh"
# shellcheck source=bazel/sh/sign-in-watch.sh
. "$root/bazel/sh/sign-in-watch.sh"
# shellcheck source=bazel/sh/load-function.sh
. "$root/bazel/sh/load-function.sh"
test_dir=$(mktemp -d "${TEST_TMPDIR:-${TMPDIR:-/tmp}}/sign-in-files.XXXXXXXX")
trap 'rm -rf -- "$test_dir"' EXIT

export_read() (
  # shellcheck source=packages/envoy/scripts/lib/dispatch-export.sh
  . "$here/lib/dispatch-export.sh"
  dispatch_export_open sign-in-files
  get /issues
)

listener_probe() {
  bash "$here/listener-deploy-probe.sh" --url http://listener.example.test:9020 --targets 127.0.0.1 --duration 1 \
    --token-file "$DISPATCH_TOKEN_FILE" --dispatch-url "$DISPATCH_URL" --dispatch-token-file "$DISPATCH_TOKEN_FILE" \
    --dispatch-issue CORE-1 --dispatch-session session-1 --dispatch-every 1
}

azure_login() {
  local steps login command=(az account show)
  steps=$(load_function "$here/airlock-check.sh" k6_azure_login_steps && k6_azure_login_steps)
  login=$(jq -Rc '{federated_token: ., tenant_id: "tenant", client_id: "client"}' "$DISPATCH_TOKEN_FILE")
  [ -z "$term" ] || command=(eval "$(end_by_term)")
  AIRLOCK_AZURE_LOGIN=$login bash -c "$steps" steps "${command[@]}"
}

google_steps() (
  load_function "$here/airlock/k7-consumers.sh" k7_consumer_google_steps
  k7_consumer_file_url() { printf 'file://%s' "$1"; }
  k7_consumer_say() { :; }
  timeout() { shift && "$@"; }
  if [ -n "$term" ]; then
    eval "gcloud() {
      command gcloud \"\$@\"
      $(end_by_term)
    }"
    export -f gcloud
  fi
  mkdir -p "$watch/kept/work/pulumi"
  GOOGLE_LOGIN=$(<"$DISPATCH_TOKEN_FILE")
  export GOOGLE_LOGIN K7_CONSUMER_WORK_DIR=$watch/kept/work K7_CONSUMER_GCLOUD_SECRET=GOOGLE_LOGIN \
    K7_CONSUMER_GWS_READ_SECRET=GOOGLE_LOGIN K7_CONSUMER_GWS_ADMIN_SECRET=GOOGLE_LOGIN K7_CONSUMER_TIER_KEY=key K7_DOTFILES=$watch/given
  k7_consumer_google_steps
)

tool() {
  local name=$1 folders=$2 answer status term what
  for answer in "${@:3}"; do
    term='' what="$name, answered $answer"
    [ "$answer" != TERM ] || term=1 what="$name, ended by SIGTERM"
    watch_sign_in "$test_dir/$name-$answer"
    stand_in_curl
    stand_in az <<<'grep -rqF -- "$sign_in" "$(dirname -- "$AZURE_CONFIG_DIR")" && echo signed >>"$watch/calls"; [[ $(<"$watch/given/status") == 200 ]]'
    stand_in gcloud <<<'grep -qF -- "$sign_in" "$CLOUDSDK_AUTH_ACCESS_TOKEN_FILE" && echo signed >>"$watch/calls"; [[ $(<"$watch/given/status") == 200 ]]'
    stand_in pulumi <<<'exit 1'
    stand_in agent-secrets <<<'exit 1'
    export DISPATCH_TOKEN_FILE=$watch/given/token DISPATCH_URL=http://dispatch.example.test
    echo '{}' >"$watch/given/answer"
    echo "${answer/TERM/200}" >"$watch/given/status"
    "$name" >"$watch/output" 2>&1 && status=0 || status=$?
    [ -z "$term" ] || want_ended_by_term "$what"
    want_no_sign_in_kept "$what (exit $status)" "$folders"
  done
}

tool export_read none 200 503
tool listener_probe none 200 503
tool azure_login folder 200 503 TERM
tool google_steps folder 200 503 TERM
summary "no Envoy tool keeps a sign-in in a saved folder"
