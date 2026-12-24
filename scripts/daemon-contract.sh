#!/usr/bin/env bash
# usage: scripts/daemon-contract.sh [<rev>]
#   <rev>  the commit to read; with none, the working tree of the checkout that holds this script
#   exit: 0 printed, 1 the tree holds no contract (it names why), 2 a usage error
set -euo pipefail

readonly name=daemon-contract.sh
root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
readonly root
readonly released=packages/contracts/fixtures/daemon-api/released-contracts.json
readonly fixtures=packages/contracts/fixtures/daemon-api/contracts
readonly version=packages/daemon/internal/api/version.go

usage() {
  sed -n '/^# usage: /,/^#   exit: /p' "$0" | sed 's/^# \{0,1\}//' >&2
  exit 2
}

die() {
  echo "${name}: $*" >&2
  exit 1
}

[[ $# -le 1 ]] || usage
[[ ${1:-} != -* ]] || usage

greatest() {
  jq -er 'if type == "array" and length > 0 and all(.[]; type == "number" and . == floor)
      and (. as $l | all(range(1; length); $l[.] > $l[. - 1])) then .[-1] else empty end' ||
    die "${released} of $1 is no JSON list of integers in strictly ascending order"
}

count_fixtures() {
  awk '{ sub(/^.*\//, "") } /^[0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9]_.+[.]json$/ { n++ } END { print n + 0 }'
}

constant() {
  local n
  n=$(sed -En 's/^const DaemonAPIVersion = ([0-9]+)$/\1/p')
  [[ -n $n ]] || die "$1 holds neither ${released} nor a \`const DaemonAPIVersion = <n>\` line in ${version}"
  echo "$n"
}

if [[ $# == 1 ]]; then
  rev=$(git -C "$root" rev-parse --verify --quiet "${1}^{commit}") || die "$1 names no commit of ${root}"
  if git -C "$root" cat-file -e "${rev}:${released}" 2>/dev/null; then
    last=$(git -C "$root" cat-file blob "${rev}:${released}" | greatest "$1")
    count=$(git -c core.quotePath=false -C "$root" ls-tree --name-only "$rev" -- "${fixtures}/" | count_fixtures)
    echo $((last + count))
  else
    git -C "$root" cat-file blob "${rev}:${version}" 2>/dev/null | constant "$1"
  fi
elif [[ -f "$root/$released" ]]; then
  last=$(greatest 'the working tree' <"$root/$released")
  shopt -s nullglob
  names=("$root/$fixtures"/*)
  count=$(printf '%s\n' ${names[@]+"${names[@]}"} | count_fixtures)
  echo $((last + count))
elif [[ -f "$root/$version" ]]; then
  constant 'the working tree' <"$root/$version"
else
  die "the working tree at ${root} holds neither ${released} nor ${version}"
fi
