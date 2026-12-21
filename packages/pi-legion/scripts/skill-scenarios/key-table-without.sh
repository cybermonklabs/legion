#!/usr/bin/env bash
# key-table-without.sh <key> <keytable.go>: prints the daemon's table of its top-level keys
# (packages/daemon/internal/config/keytable.go) without the row of <key>: the lines of that row's own
# brace block, the `{` line above its `Name: "<key>"` line through the `},` line below it. That is
# the daemon of a checkout from before the key, read without a clone of one. daemon-pane.ts
# keyTableWithout and daemon-pane-build.sh both make the table with this script, so the program
# daemon_pane_programs builds against it is the one a row asks for. A table whose row is not one
# such block exits 2, naming why, so a reshaped table fails the row that reads it rather than
# passing with a table that still holds the key.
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
