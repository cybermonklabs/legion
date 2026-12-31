#!/usr/bin/env bash
# variants.sh <seconds each> <variant>:<setting>,<setting> ...: the searches of search.sh on a changed copy of the model
here=$(cd "$(dirname "$0")" && pwd); each=$1; shift
for v in "$@"; do echo "== variant ${v%%:*}"; EVERY="$here/v/${v%%:*}/every.qnt" "$here/search.sh" "$each" $(echo "${v#*:}" | tr , ' ') | grep -v ": OK"; done
