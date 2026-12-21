#!/usr/bin/env bash
# The third-writer family's census of typed breaks over seeds 1 to 1,500, own delivery, each break
# read by its own item, printed one line per break, with totals by class.
set -u
root=$(git rev-parse --show-toplevel)
cd "$root" || exit 70
OUT=/work/out
mkdir -p "$OUT"
echo "commit $(git rev-parse HEAD)"
git cat-file -p HEAD | sed -n '1,3p'
/work/bin/rt-npm-cache bun install --frozen-lockfile > "$OUT/install.log" 2>&1 || {
  tail -40 "$OUT/install.log"
  exit 70
}
cd packages/proof-editor || exit 70
FILE=tests/structural-carry-collab.test.ts
export OUT FILE
echo "== the census of typed breaks"
cp "$FILE" tests/census-collab.test.ts
bun "$root/tmp-l3417-proofrows/census.ts" tests/census-collab.test.ts || exit 70
census() {
  local from=$1 to=$2
  CENSUS_FROM=$from CENSUS_TO=$to bun test --timeout 2000000 --preload @legion/test-fixtures/row-deadline \
    tests/census-collab.test.ts -t "CENSUS of the typed breaks" > "$OUT/census-$from.log" 2>&1
  echo "census $from-$to: exit $?" > "$OUT/census-$from.exit"
}
export -f census
printf '%s\n' "1 215" "216 430" "431 645" "646 860" "861 1075" "1076 1290" "1291 1500" | xargs -d '\n' -P 7 -I{} bash -c 'census $1' _ {}
cat "$OUT"/census-*.exit
rm -f tests/census-collab.test.ts
cat "$OUT"/census-*.log | grep -E '^CENSUS' | sort -t' ' -k3,3n > "$OUT/census.txt"
cat "$OUT/census.txt"
echo "== census totals"
grep -E '^CENSUS seed' "$OUT/census.txt" | sed -E 's/^CENSUS seed [0-9]+ break [0-9]+ [0-9:]+: //' | sort | uniq -c
echo "typed breaks: $(grep -cE '^CENSUS seed' "$OUT/census.txt"), apart: $(grep -cE '^CENSUS-APART' "$OUT/census.txt")"

