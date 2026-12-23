#!/usr/bin/env bash
set -euo pipefail

[ "$#" -eq 2 ] || {
  echo "usage: daemon-release-gate-group.sh <group> <tally file>" >&2
  exit 2
}
group=$1
tally=$2
project_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/../../../.." && pwd)"
scripts="${project_root}/packages/envoy/scripts"
cases="${scripts}/lib/daemon-release-gate-cases-${group}.sh"
[ -f "$cases" ] || {
  echo "daemon-release-gate-group.sh: no scenario file for the group ${group}: ${cases}" >&2
  exit 2
}
# shellcheck disable=SC2034 # the harness reads script, the gate under test, as it is sourced
readonly script="${scripts}/daemon-release-gate.sh"
# shellcheck source=lib/daemon-release-gate-harness.sh
source "${scripts}/lib/daemon-release-gate-harness.sh"
# shellcheck source=lib/daemon-release-gate-fixtures-clients.sh
source "${scripts}/lib/daemon-release-gate-fixtures-clients.sh"
# shellcheck source=/dev/null # one of lib/daemon-release-gate-cases-*.sh, named by the group
source "$cases"

printf '%s\n' "$failures" >"$tally"
[ "$failures" -eq 0 ]
