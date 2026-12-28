#!/usr/bin/env bash
set -euo pipefail

lib=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)
# shellcheck source-path=SCRIPTDIR source=v36-forward-repair-judges-harness.sh
. "$lib/v36-forward-repair-judges-harness.sh"

expect 'a served boot judges the older start' \
  "$(judge_start_boot outlived "$(jq -cn --argjson o "$(obs "$marked" "$ran_older" false 1)" '{bootState: "served", observed: $o}')")" false
expect 'a served boot that stopped serving decides nothing' \
  "$(judge_start_boot outlived "$(jq -cn --argjson o "$(obs "$marked" "$quiet" false 0 "$older" false)" '{bootState: "served", observed: $o}')")" null
expect 'a served boot judges the ordinary start' \
  "$(judge_start_boot ordinary "$(jq -cn --argjson o "$(obs "$quiet" "$ran_older" false 1)" '{bootState: "served", observed: $o}')")" true
expect 'a refusal before any schema change that keeps the older start queued holds' \
  "$(judge_start_boot outlived '{"bootState":"exited","bootExit":1,"schemaUnchanged":true,"uncontestedServes":true,"refusalLine":"x","startPending":true}')" true
expect 'an exit that names nothing decides nothing about the older start' \
  "$(judge_start_boot outlived '{"bootState":"exited","bootExit":1,"schemaUnchanged":true,"uncontestedServes":true,"refusalLine":null,"startPending":true}')" null
expect 'a refusal of the ordinary store decides nothing about its start' \
  "$(judge_start_boot ordinary '{"bootState":"exited","bootExit":1,"schemaUnchanged":true,"uncontestedServes":true,"refusalLine":"x","startPending":true}')" null

judges_wrong
