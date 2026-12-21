#!/usr/bin/env bash
# Job main: no public body, runtime credentials or replay bytes in its diagnostics.
set -euo pipefail
umask 077
here=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)
root=$(cd -- "$here/../../../.." && pwd -P)
case_dir=/work/replay/case
model_token=/run/pod-wish-model/token
[ "${SKILL_SCENARIOS_POD_WISH_NAMESPACE:-}" = builds-pod-wish-replay ] || {
  echo 'pod-wish-job: not in the fenced namespace' >&2; exit 1;
}
[ ! -n "${RT_STORE:-}${AGENT_SECRETS_URL:-}${LEGION_GH_OWNERS_DIR:-}" ] || {
  echo 'pod-wish-job: production credentials or the shared store are configured' >&2; exit 1;
}
[ "$#" = 0 ] || { echo 'pod-wish-job reads its configuration from the prepared input' >&2; exit 2; }
work=$(mktemp -d)
pg_started='' nats_pid=''
# shellcheck disable=SC2329 # EXIT trap.
cleanup() {
  [ -z "$nats_pid" ] || { kill "$nats_pid" 2>/dev/null || :; wait "$nats_pid" 2>/dev/null || :; }
  [ -z "$pg_started" ] || pg_ctl -D "$work/postgres" stop -m fast >/dev/null 2>&1 || :
}
trap cleanup EXIT
trap 'exit 143' TERM
trap 'exit 130' INT
bundle=$case_dir/case.json
config=$case_dir/launch.json
# Keep setup failures' private text off container stdout/stderr; emit only the phase's status.
phase=configuration
trap 'echo "pod-wish-job: $phase failed" >&2' ERR
export SKILL_SCENARIOS_WORK=$work/rig
mkdir "$SKILL_SCENARIOS_WORK"
(
  set -euo pipefail
  : "${SKILL_SCENARIOS_OMP:?the pinned image must provide Oh My Pi}"
  : "${SKILL_SCENARIOS_TEXTS_BIN:?the pinned image must provide the label composers}"
  bun "$here/pod-wish-cases-run.ts" check-launch "$config"
  test "$(git -C "$root" rev-parse --verify HEAD)" = "$(jq -er .product "$config")"
  bun "$here/pod-wish-cases-run.ts" check "$bundle" "$(jq -r .id "$config")"
) >"$work/setup.log" 2>&1
label=$(jq -r .label "$config")
count=$(jq -r .count "$config")
model=$(jq -r .model "$config")
base=$(jq -r .base "$config")
export SKILL_SCENARIOS_PREBUILT_KEY
SKILL_SCENARIOS_PREBUILT_KEY=$(jq -er .product "$config")
phase=credentials-and-isolation
bun -e 'const { scanForCredentials } = await import(process.argv[1]); const result = await scanForCredentials(process.argv[2], process.env.SKILL_REBUILD_LEGION || "legion"); if (result.result !== "clean") process.exit(3)' "$here/credential-scans.ts" "$bundle" >"$work/scan.log" 2>&1
bun "$here/pod-wish-isolation.ts" "$case_dir/denied-peers.json" "$base" "$model" >"$SKILL_SCENARIOS_WORK/isolation.json" 2>"$work/isolation.log"
phase=local-services
export SKILL_SCENARIOS_POSTGRES_URL='postgres://replay@127.0.0.1:55432/postgres?sslmode=disable'
export SKILL_SCENARIOS_NATS_URL=nats://127.0.0.1:54222
initdb -D "$work/postgres" -U replay -A trust >"$work/postgres-init.log" 2>&1
pg_ctl -D "$work/postgres" -o '-h 127.0.0.1 -p 55432 -c max_connections=200' -l "$work/postgres.log" start >/dev/null 2>&1
pg_started=1
nats-server -a 127.0.0.1 -p 54222 -js -sd "$work/nats" >"$work/nats.log" 2>&1 &
nats_pid=$!
phase=compose-and-run
unset SKILL_SCENARIOS_MODEL
export LEGION_E2E_MODEL_ROUTE=provider LEGION_E2E_MODEL_PROVIDER=replay
export LEGION_E2E_MODEL_PROVIDER_MODEL=$model
export LEGION_E2E_MODEL_PROVIDER_FILE=$work/model.json
jq -n --arg url "${base%/}/v1" --arg model "$model" --arg key "!cat $model_token" \
  '{providers:{replay:{baseUrl:$url, api:"openai-responses", auth:"apiKey", apiKey:$key,
    models:[{id:$model,name:$model,baseUrl:$url,reasoning:false,input:["text"],contextWindow:200000,maxTokens:32768,
      cost:{input:0,output:0,cacheRead:0,cacheWrite:0}}]}}}' >"$LEGION_E2E_MODEL_PROVIDER_FILE"
co=$root
if [ "$label" = ctl-pod-line ]; then
  co=${SKILL_SCENARIOS_POD_WISH_CONTROL_CHECKOUT:?the image must provide the removed-line label tree}
fi
bash "$here/rig.sh" profile "$label" "$co" >"$work/profile.log" 2>&1
if [ -d "$case_dir/prior" ]; then
  mkdir -p "$SKILL_SCENARIOS_WORK/maps"
  cp -a -- "$case_dir/prior/maps/runs" "$case_dir/prior/maps/built-from" "$SKILL_SCENARIOS_WORK/maps/"
fi
export SKILL_SCENARIOS_POD_WISH_CASE SKILL_SCENARIOS_POD_WISH_BUNDLE=$bundle
SKILL_SCENARIOS_POD_WISH_CASE=$(jq -r .id "$config")
# Budget from submission time so scheduling and startup cannot consume the evidence reserve.
export SKILL_SCENARIOS_POD_WISH_STOP_FILE=$work/batch-stop
export SKILL_SCENARIOS_POD_WISH_FINISH_BEFORE
SKILL_SCENARIOS_POD_WISH_FINISH_BEFORE=$(($(jq -er .finishBefore "$config") - 120))
finish_batch() {
  phase=protected-evidence
  local stop=interrupted
  if [ -f "$SKILL_SCENARIOS_POD_WISH_STOP_FILE" ]; then
    case $(<"$SKILL_SCENARIOS_POD_WISH_STOP_FILE") in
      complete) stop=complete ;;
      launch-cap) stop=launch-cap ;;
      deadline) stop=deadline ;;
    esac
  fi
  printf '{"exit":%s,"stop":"%s"}\n' "$1" "$stop" >"$SKILL_SCENARIOS_WORK/batch.json"
  python3 "$here/pod-wish-evidence.py" "$SKILL_SCENARIOS_WORK" "$model_token"
}
remaining=$((SKILL_SCENARIOS_POD_WISH_FINISH_BEFORE - $(date -u +%s)))
if (( remaining <= 0 )); then
  printf '%s\n' deadline >"$SKILL_SCENARIOS_POD_WISH_STOP_FILE"
  finish_batch 0
  exit 0
fi
timeout --kill-after=15s "${remaining}s" bash "$here/rig.sh" batch-scored pod-wish-cases "$count" "$label" >"$work/run.log" 2>&1 &
batch_pid=$!
# shellcheck disable=SC2329 # TERM and INT traps.
stop_batch() {
  trap '' TERM INT
  kill -TERM "$batch_pid" 2>/dev/null || :
  wait "$batch_pid" 2>/dev/null || :
  finish_batch "$1"
  exit "$1"
}
trap 'stop_batch 143' TERM
trap 'stop_batch 130' INT
batch_exit=0
wait "$batch_pid" || batch_exit=$?
trap 'exit 143' TERM
trap 'exit 130' INT
finish_batch "$batch_exit"
exit "$batch_exit"
