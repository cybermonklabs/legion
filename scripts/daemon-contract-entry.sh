#!/usr/bin/env bash
# usage: scripts/daemon-contract-entry.sh <slug>
#   <slug>  the entry's name: [a-z0-9]+(-[a-z0-9]+)*, beginning with a letter, since the
#           constant is the slug in lowerCamel case (fix-attempts: fixAttemptsContract)
#   exit: 0 written, 1 refused (it names why), 2 a usage error
set -euo pipefail

readonly name=daemon-contract-entry.sh
root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
readonly root
readonly api=packages/daemon/internal/api

usage() {
  sed -n '/^# usage: /,/^#   exit: /p' "$0" | sed 's/^# \{0,1\}//' >&2
  exit 2
}

[[ $# == 1 ]] || usage
slug=$1
[[ $slug =~ ^[a-z][a-z0-9]*(-[a-z0-9]+)*$ ]] ||
  { echo "${name}: '${slug}' is no slug: it must be [a-z0-9]+(-[a-z0-9]+)* and begin with a letter" >&2; exit 1; }

id=$(date -u +%Y%m%d%H%M%S)
path="${api}/contract_${id}_${slug}.go"

held() {
  local file base
  for file in "$root/$api"/$1; do
    base=${file##*/}
    [[ $base =~ ^contract_[0-9]{14}_[a-z0-9]+(-[a-z0-9]+)*[.]go$ ]] || continue
    echo "${name}: ${api}/${base} is an entry of $2 already" >&2
    exit 1
  done
}
shopt -s nullglob
held "contract_[0-9]*_${slug}.go" "the slug ${slug}"
held "contract_${id}_*.go" "the id ${id}"

constant=$(printf '%s\n' "$slug" |
  awk -F- '{ s = $1; for (i = 2; i <= NF; i++) s = s toupper(substr($i, 1, 1)) substr($i, 2); print s "Contract" }')

set -o noclobber
printf '%s\n' \
  'package api' \
  '' \
  "// ${id} ${slug}: <the entry's text: what this change does to the contract, and why>." \
  "const ${constant} = ${id}" \
  '' \
  'func init() {' \
  "	registerEntry(contractEntry{id: ${constant}, slug: \"${slug}\"})" \
  '}' >"$root/$path"
echo "$path"
