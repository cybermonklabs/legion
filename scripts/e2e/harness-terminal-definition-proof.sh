#!/usr/bin/env bash
# Verify the definitions used by two already-prompted stock-client sessions, not the resolver output.
set -euo pipefail

if [ "$#" -ne 7 ]; then
  echo 'usage: bash harness-terminal-definition-proof.sh HARNESS REAL_CONFIG REAL_SESSION REAL_FILE FIXTURE_CONFIG FIXTURE_SESSION FIXTURE_FILE' >&2
  exit 2
fi
harness=$1
real_config=$2
real_session=$3
real_file=$(realpath -e -- "$4")
fixture_config=$5
fixture_session=$6
fixture_file=$(realpath -e -- "$7")
if [ "$real_file" = "$fixture_file" ] || [ "$real_session" = "$fixture_session" ]; then
  echo 'UNKNOWN: the stock client and its fixture control must use distinct files and sessions' >&2
  exit 2
fi
cmp_status=0
cmp -s -- "$real_file" "$fixture_file" || cmp_status=$?
case $cmp_status in
  0) ;;
  1) echo 'UNKNOWN: the origin control requires a byte-identical copy of the real definition' >&2; exit 2 ;;
  *) echo 'UNKNOWN: cmp could not read both definition files' >&2; exit 2 ;;
esac

shell_word() { printf "'%s'" "${1//\'/\'\\\'\'}"; }
read_state() {
  local config=$1 session=$2 agent request
  agent="$(shell_word "$harness") gateway --stdio --config $(shell_word "$config")"
  request=$(jq -nc --arg session "$session" '{sessionId: $session}')
  "$harness" client --agent "$agent" "_dev.theorem.legion/state $request" |
    jq -sce --arg session "$session" '
      [.[] | select(.result.sessionId == $session and (.result.agentDefinition.origin | type) == "string"
         and (.result.agentDefinition.digest | type) == "string") | .result.agentDefinition]
      | if length == 1 then .[0] else error("UNKNOWN: expected one live definition record for " + $session) end'
}

matches_definition() {
  local state=$1 file=$2 origin digest sum
  origin=$(jq -er .origin <<<"$state") || return 2
  origin=$(realpath -e -- "$origin") || return 2
  digest=$(jq -er .digest <<<"$state") || return 2
  sum=$(sha256sum <"$file") || return 2
  [ "$origin" = "$file" ] && [ "$digest" = "sha256:${sum%% *}" ]
}

# Require a valid fixture result before asking if it can fool the real-definition assertion.
fixture_state=$(read_state "$fixture_config" "$fixture_session")
if ! matches_definition "$fixture_state" "$fixture_file"; then
  echo 'UNKNOWN: the fixture session did not record its own valid definition' >&2
  exit 2
fi
control_status=0
matches_definition "$fixture_state" "$real_file" || control_status=$?
if [ "$control_status" -ne 1 ]; then
  echo 'fixture control did not produce the expected real-definition mismatch' >&2
  exit 1
fi
printf 'fixture control: the client session definition is not the dev box definition: %s\n' "$fixture_state"

real_state=$(read_state "$real_config" "$real_session")
if ! matches_definition "$real_state" "$real_file"; then
  echo 'the client session definition is not the dev box definition' >&2
  exit 1
fi
altered=$(jq -ce '.digest |= (if endswith("0") then .[:-1] + "1" else .[:-1] + "0" end)' <<<"$real_state")
digest_control=0
matches_definition "$altered" "$real_file" || digest_control=$?
if [ "$digest_control" -ne 1 ]; then
  echo 'digest control did not reject a changed digest at the real origin' >&2
  exit 1
fi
printf 'digest control: the real origin with a changed observed digest was refused: %s\n' "$altered"
printf 'real stock-client session %s: %s\n' "$real_session" "$real_state"
