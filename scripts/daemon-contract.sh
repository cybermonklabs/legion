#!/usr/bin/env bash
# usage: scripts/daemon-contract.sh
#   prints the daemon API contract of the checkout that holds this script
#   exit: 0 printed, 1 the tree holds no contract (it names why), 2 a usage error
set -euo pipefail

readonly name=daemon-contract.sh
root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
readonly version="$root/packages/daemon/internal/api/version.go"

if [[ $# -ne 0 ]]; then
  sed -n '/^# usage: /,/^#   exit: /p' "$0" | sed 's/^# \{0,1\}//' >&2
  exit 2
fi
[[ -f $version ]] || {
  echo "${name}: this tree has no ${version}" >&2
  exit 1
}
contract=$(sed -En 's/^const DaemonAPIVersion = ([0-9]+)$/\1/p' "$version")
[[ -n $contract ]] || {
  echo "${name}: ${version} holds no line \`const DaemonAPIVersion = <n>\`" >&2
  exit 1
}
echo "$contract"
