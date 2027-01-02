#!/usr/bin/env bash
# Runs one role replay case on every arm, in one machine that the rig runs on: a build Job of
# legion-remote-test (--omp --model-gateway), or a container of the caller's own.
#
# usage: role-replay-job.sh <work> <out> <old commit> <new commit> <group> <case> <count> <label>...
#
# <work> is the rig's work directory (SKILL_SCENARIOS_WORK); give every machine of one replay the
# same absolute path, so the blinding step redacts the same paths it finds in the run records.
# Labels are arm names: old (the tree at <old commit>), new (the tree at <new commit>), ctl-<group>
# and loss-<group> (<new commit> with controls/role-replay-own-part-<group>.txt or
# controls/role-replay-loss-<group>.txt applied). <out> gets runs.tar.gz (maps, runs and their logs,
# each label's built-from, label-tree record and install log) and job.log.
#
# Environment: ROLE_REPLAY_MODEL_BASE_URL and ROLE_REPLAY_MODEL_KEY_COMMAND name the Anthropic
# gateway and the absolute command that prints its key on each call (defaults: the cluster
# gateway and a build pod's /work/bin/model-token). ROLE_REPLAY_MODEL_KEY_FILE names a file that
# holds a current key in place of the command; the agent's Oh My Pi in a replay run produced no key
# from a command of the caller's own, and reads the file with `!cat`. SKILL_SCENARIOS_OMP defaults
# to LEGION_TEST_OMP, and SKILL_SCENARIOS_NATS_URL to LEGION_TEST_NATS_URL (the Job's sidecar).
set -euo pipefail
[ $# -ge 8 ] || {
  echo "usage: $0 <work> <out> <old commit> <new commit> <group> <case> <count> <label>..." >&2
  exit 64
}
work=$1 out=$2 old=$3 new=$4 group=$5 case_id=$6 count=$7
shift 7
labels=("$@")
here=$(cd "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)
root=$(cd "$here/../../../.." && pwd -P)
mkdir -p "$out"
exec > >(tee -a "$out/job.log") 2>&1
say() { printf 'role-replay-job: %s %s\n' "$(date -u +%FT%TZ)" "$*"; }

export SKILL_SCENARIOS_WORK=$work
export SKILL_SCENARIOS_OMP=${SKILL_SCENARIOS_OMP:-${LEGION_TEST_OMP:-}}
export SKILL_SCENARIOS_NATS_URL=${SKILL_SCENARIOS_NATS_URL:-${LEGION_TEST_NATS_URL:-nats://127.0.0.1:4222}}
export SKILL_SCENARIOS_PARALLEL=1
export SKILL_SCENARIOS_ROLE_REPLAY_GROUP=$group
[ "${ROLE_REPLAY_PREP_ONLY:-}" = 1 ] || export SKILL_SCENARIOS_ROLE_REPLAY_CASE=$case_id
unset SKILL_SCENARIOS_ROLE_REPLAY_CASES SKILL_SCENARIOS_POSTGRES_URL
mkdir -p "$work"
provider_file=$(dirname -- "$work")/models.yml
base_url=${ROLE_REPLAY_MODEL_BASE_URL:-http://api.model-gateway.internal:4000}
key_command=${ROLE_REPLAY_MODEL_KEY_COMMAND:-/work/bin/model-token}
key_file=${ROLE_REPLAY_MODEL_KEY_FILE:-}
if [ "${SKILL_SCENARIOS_MODEL:-}" != standin ]; then
  if [ -n "$key_file" ]; then
    [ -r "$key_file" ] && [ "${key_file#/}" != "$key_file" ] || {
      say "the key file $key_file is not an absolute readable file"
      exit 70
    }
    api_key="!cat $key_file"
  else
    [ -x "$key_command" ] || {
      say "the key command $key_command is not executable"
      exit 70
    }
    api_key="!$key_command"
  fi
  cat >"$provider_file" <<EOF
providers:
  anthropic:
    baseUrl: $base_url
    api: anthropic-messages
    auth: apiKey
    apiKey: "$api_key"
    headers:
      x-litellm-tags: "legion-issue:INFRA-6331,legion-role:role-replay"
    models:
      - id: claude-opus-4-8
        name: claude-opus-4-8
        api: anthropic-messages
        reasoning: true
        input: [text, image]
        contextWindow: 200000
        maxTokens: 64000
EOF
  export LEGION_E2E_MODEL_ROUTE=provider LEGION_E2E_MODEL_PROVIDER_FILE=$provider_file LEGION_E2E_MODEL_PROVIDER=anthropic
fi

say "root $(git -C "$root" rev-parse HEAD), old $old, new $new, group $group, case $case_id, count $count, labels ${labels[*]}"
for label in "${labels[@]}"; do
  if [ -e "$work/maps/profiles/$label" ]; then
    say "label $label: profile $(readlink -f -- "$work/maps/profiles/$label") given"
    continue
  fi
  case $label in
  old) commit=$old manifest=- ;;
  new) commit=$new manifest=- ;;
  ctl-"$group") commit=$new manifest=$here/controls/role-replay-own-part-$group.txt ;;
  loss-"$group") commit=$new manifest=$here/controls/role-replay-loss-$group.txt ;;
  *)
    say "label $label is no arm of group $group"
    exit 64
    ;;
  esac
  say "label-tree $label"
  bash "$here/rig.sh" label-tree "$label" "$commit" "$manifest"
  tree=$work/label-trees/$label/tree
  say "bun install in $label"
  if [ -x /work/bin/rt-npm-cache ]; then
    (cd "$tree" && /work/bin/rt-npm-cache bun install --frozen-lockfile >"$work/label-trees/$label/bun-install.log" 2>&1)
  else
    (cd "$tree" && bun install --frozen-lockfile >"$work/label-trees/$label/bun-install.log" 2>&1)
  fi
  say "profile $label"
  bash "$here/rig.sh" profile "$label" "$tree"
done
if [ "${ROLE_REPLAY_PREP_ONLY:-}" = 1 ]; then
  say "labels ready: ${labels[*]}"
  exit 0
fi

say "batch"
status=0
bash "$here/rig.sh" batch-scored role-replay "$count" "${labels[@]}" || status=$?
say "batch exited $status"

keep=(maps runs)
[ ! -d "$work/run-logs" ] || keep+=(run-logs)
for label in "${labels[@]}"; do
  for file in label-trees/"$label"/label-tree label-trees/"$label"/diff.numstat label-trees/"$label"/bun-install.log; do
    [ ! -f "$work/$file" ] || keep+=("$file")
  done
  P=$(realpath -e -- "$work/maps/profiles/$label" 2>/dev/null) || continue
  for file in built-from install.log; do [ ! -f "$P/$file" ] || keep+=("${P#"$work"/}/$file"); done
done
tar -C "$work" --exclude='*/node_modules' -czf "$out/runs.tar.gz" "${keep[@]}"
say "packed $(du -h "$out/runs.tar.gz" | cut -f1) into $out/runs.tar.gz"
exit "$status"
