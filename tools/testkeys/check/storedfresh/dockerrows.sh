#!/usr/bin/env bash
# What the judge says of the rows of docker.tsv: each row's verdict and the start of its reasons.
# The whole judge takes over an hour; this shows in seconds what a new reference changed.
#
#   dockerrows.sh <workdir>
set -euo pipefail
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
W=${1:?usage: dockerrows.sh <workdir>}
programs=$(mktemp)
trap 'rm -f "$programs"' EXIT
grep -v '^#' "$here/docker.tsv" | cut -f1,2 >"$programs"
# The judge exits 1 for a verdict that is no pass, which is an answer here.
out=$(python3 "$here/compare.py" "$W" "$here/commits.txt" "$programs" "$here/window.tsv") || [ -n "$out" ]
rows=$(grep -E '^(PASS|FAIL|INCOMPLETE) +[0-9a-f]{40} ' <<<"$out" | cut -c1-420) || { echo "UNKNOWN: the judge read no row" >&2; exit 70; }
printf '%s\n' "$rows"
cut -d' ' -f1 <<<"$rows" | sort | uniq -c
