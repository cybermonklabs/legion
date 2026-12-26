#!/usr/bin/env bash
# whyall.sh: for each commit transition given, name what moved the keys of (almost) every test of a
# Go test package: the changes that testkeys explain lists for at least 99% of the changed tests.
#
# Usage: tools/testkeys/whyall.sh <package dir> <commit>...   (each against its first parent)
#
# A transition with no changed test prints NOTHING-CHANGED, and one whose explain output holds no
# change line prints UNKNOWN: neither is read as "no common cause".
set -euo pipefail

pkg=${1:?package dir}
shift
root=$(git rev-parse --show-toplevel)
out=${OUT_DIR:-/work/tmp/whyall}
mkdir -p "$out/store"
export LEGION_PLATFORM=${LEGION_PLATFORM:-headroom-measurement}
(cd "$root/tools" && go build -o "$out/testkeys" ./testkeys)

for c in "$@"; do
  p=$(git -C "$root" rev-parse "$c^1")
  f=$out/explain-$c.txt
  echo "== $(git -C "$root" log -1 --format='%h %s' "$c")"
  echo "files: $(git -C "$root" diff --no-renames --name-only "$p" "$c" | wc -l)"
  git -C "$root" diff --no-renames --name-only "$p" "$c" | awk '!/_test\.go$/' | awk 'NR <= 12'
  if ! "$out/testkeys" explain -store "$out/store" -against "$p" -at "$c" "./$pkg" >"$f" 2>"$f.err"; then
    echo "UNKNOWN: explain failed: $(tail -n 3 "$f.err")"
    continue
  fi
  changed=$(grep -c ': key changed$' "$f" || true)
  echo "$(tail -n 1 "$f")"
  if [ "$changed" -eq 0 ]; then echo NOTHING-CHANGED; continue; fi
  lines=$(grep -c '^  ' "$f" || true)
  if [ "$lines" -eq 0 ]; then echo "UNKNOWN: no change line in the explain output"; continue; fi
  echo "-- changes listed for >= 99% of the $changed changed tests:"
  grep '^  ' "$f" | sort | uniq -c | awk -v n="$changed" '$1 >= 0.99 * n' | sort -rn | awk 'NR <= 25' | cut -c1-200
done
