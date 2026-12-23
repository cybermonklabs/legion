#!/usr/bin/env bash
set -euo pipefail
[ "$#" = 2 ] || { echo "usage: key-table-without.sh <key> <keytable.go>" >&2; exit 2; }
awk -v key="$1" '
function trim(text) {
  gsub(/^[ \t]+|[ \t]+$/, "", text)
  return text
}
{ line[NR] = $0 }
END {
  for (i = 1; i <= NR; i++) {
    if (index(line[i], "Name: \"" key "\"")) {
      named = i
      break
    }
  }
  if (!named) {
    printf "the daemon'"'"'s key table names no row `Name: \"%s\"`\n", key > "/dev/stderr"
    exit 2
  }
  for (first = named; first >= 1 && trim(line[first]) != "{"; first--) {}
  for (last = named; last <= NR && trim(line[last]) != "},"; last++) {}
  if (first < 1 || last > NR) {
    printf "the row of %s in the daemon'"'"'s key table is no brace block of its own\n", key > "/dev/stderr"
    exit 2
  }
  for (i = 1; i <= NR; i++) {
    if (i < first || i > last) print line[i]
  }
}
' "$2"
