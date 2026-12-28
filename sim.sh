#!/usr/bin/env bash
# sim.sh <main> <n>:<head> ...: main as it is once each pull request landed as a squash, in order.
set -uo pipefail; at=$(git rev-parse "$1^{commit}"); shift
for x in "$@"; do n=${x%%:*}; h=${x#*:}; b=$(git merge-base "$at" "$h"); o=$(git -c merge.renameLimit=20000 merge-tree --write-tree --name-only "$at" "$h" 2>/dev/null) || { echo "sim: #$n conflicts: $(grep CONFLICT <<<"$o" | sed 's/.* in //' | tr '\n' ' ')" >&2; exit 4; }
at=$(git commit-tree "$(head -n1 <<<"$o")" -p "$at" -m "sim (#$n)"); done; echo "$at"
