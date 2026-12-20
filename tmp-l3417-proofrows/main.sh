#!/usr/bin/env bash
# The second case's five examples at the merge base: this commit is c28cd59f with one head test
# file, packages/proof-editor/tests/second-case-at-main.test.ts, laid over it (and this script).
# Runs the file with PROOF_EDITOR_MERGE_BASE naming the merge base (every row must pass), without
# it (every row must skip), and a control copy whose expected readings are the head's (every row
# must fail).
set -u
root=$(git rev-parse --show-toplevel)
cd "$root" || exit 70
OUT=${TMPDIR:-/tmp}/e5main
mkdir -p "$OUT"
LIST="$root/tmp-l3417-proofrows/list-junit.ts"
BASE=c28cd59f0a0c7e7730b139d09adb78ba458368b4
echo "commit $(git rev-parse HEAD)"
git cat-file -p HEAD | sed -n '1,3p'
sha256sum packages/proof-editor/tests/second-case-at-main.test.ts
/work/bin/rt-npm-cache bun install --frozen-lockfile > "$OUT/install.log" 2>&1 || {
  tail -40 "$OUT/install.log"
  exit 70
}
cd packages/proof-editor || exit 70
FILE=tests/second-case-at-main.test.ts
run() {
  local name=$1
  shift
  bun test --timeout 47000 --preload @legion/test-fixtures/row-deadline \
    --reporter=junit --reporter-outfile="$OUT/$name.xml" "$@" > "$OUT/$name.log" 2>&1
  local rc=$?
  echo "== $name: exit $rc"
  grep -v '^\s*at ' "$OUT/$name.log" | tail -200
  bun "$LIST" "$OUT/$name.xml"
  return $rc
}

PROOF_EDITOR_MERGE_BASE=$BASE run main-results "$FILE"
main=$?
run unset "$FILE"
unset_rc=$?
unset_skips=$(grep -c '<skipped' "$OUT/unset.xml")
main_passes=$(bun "$LIST" "$OUT/main-results.xml" | grep -c '^PASS ')

# The control: each row's expected reading replaced by the reading the head's rows assert.
CONTROL=tests/second-case-at-main-control.test.ts
FROM="$FILE" TO="$CONTROL" bun -e '
const { FROM: from, TO: to } = process.env;
let text = await Bun.file(from).text();
const swaps = [
  ["onEveryPage(\"bc<hardbreak>d\")", "onEveryPage(\"<hardbreak>bc<hardbreak>d\")", 2],
  ["[delivery, onEveryPage(\"a<hardbreak>b\")]", "[delivery, onEveryPage(\"a<hardbreak>b<hardbreak>x\")]", 1],
  ["expect(read).toEqual(onEveryPage(\"a<hardbreak>b\"));", "expect(read).toEqual(onEveryPage(typedRead));", 1],
];
for (const [old, now, count] of swaps) {
  const found = text.split(old).length - 1;
  if (found !== count) throw new Error(`${old} is in the file ${found} times, not ${count}`);
  text = text.replaceAll(old, now);
}
await Bun.write(to, text);
' || exit 70
diff -u "$FILE" "$CONTROL"
PROOF_EDITOR_MERGE_BASE=$BASE run control-head-readings "$CONTROL"
control=$?
control_fails=$(grep -c '<failure' "$OUT/control-head-readings.xml")
rm -f "$CONTROL"

echo "statuses: main-results=$main main-passes=$main_passes unset=$unset_rc unset-skips=$unset_skips control=$control control-failures=$control_fails"
[ "$main" -eq 0 ] && [ "$main_passes" -eq 5 ] && [ "$unset_rc" -eq 0 ] && [ "$unset_skips" -eq 5 ] && [ "$control" -ne 0 ] && [ "$control_fails" -eq 5 ]
