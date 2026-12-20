#!/usr/bin/env bash
# The rows these test files change, and their red controls, at a3322a99 with three test files laid
# over it: packages/proof-editor/tests/structural-carry-collab.test.ts (seed 278's row),
# tests/answer-start.test.ts (the constants row) and tests/second-case-at-main.test.ts (the merge
# base's rows, which must skip here, and with PROOF_EDITOR_MERGE_BASE set must fail on the head's
# carry).
set -u
root=$(git rev-parse --show-toplevel)
cd "$root" || exit 70
OUT=${TMPDIR:-/tmp}/e5head
mkdir -p "$OUT"
LIST="$root/tmp-l3417-proofrows/list-junit.ts"
echo "commit $(git rev-parse HEAD)"
git cat-file -p HEAD | sed -n '1,3p'
sha256sum packages/proof-editor/tests/structural-carry-collab.test.ts packages/proof-editor/tests/answer-start.test.ts packages/proof-editor/tests/second-case-at-main.test.ts
/work/bin/rt-npm-cache bun install --frozen-lockfile > "$OUT/install.log" 2>&1 || {
  tail -40 "$OUT/install.log"
  exit 70
}
cd packages/proof-editor || exit 70
COLLAB=tests/structural-carry-collab.test.ts
ANSWER=tests/answer-start.test.ts
MAINROWS=tests/second-case-at-main.test.ts
ROW278="diff set on her copy of a letter Bob deleted"
ROWCONST="the answer-start message and the refusal prefix differ"
run() {
  local name=$1
  shift
  bun test --timeout 47000 --preload @legion/test-fixtures/row-deadline \
    --reporter=junit --reporter-outfile="$OUT/$name.xml" "$@" > "$OUT/$name.log" 2>&1
  local rc=$?
  echo "== $name: exit $rc"
  grep -v '^\s*at ' "$OUT/$name.log" | tail -120
  bun "$LIST" "$OUT/$name.xml"
  return $rc
}
# mutate <file> <anchor> <replacement>: the anchor must stand in the file exactly once.
mutate() {
  TARGET=$1 NEEDLE=$2 WITH=$3 bun -e '
const { TARGET: p, NEEDLE: n, WITH: w } = process.env;
const s = await Bun.file(p).text();
if (s.split(n).length !== 2) throw new Error(`the anchor is not in ${p} exactly once`);
await Bun.write(p, s.replace(n, () => w));
' && git diff -- "$1"
}
fails() { grep -c '<failure' "$OUT/$1.xml"; }

run rows-278 "$COLLAB" -t "seed 278, a reconnect"
r278=$?
run row-constants "$ANSWER" -t "$ROWCONST"
rconst=$?
passes278=$(bun "$LIST" "$OUT/rows-278.xml" | grep -c '^PASS ')
passesconst=$(bun "$LIST" "$OUT/row-constants.xml" | grep -c '^PASS ')
run main-rows-unset "$MAINROWS"
runset=$?
unset_skips=$(grep -c '<skipped' "$OUT/main-rows-unset.xml")
PROOF_EDITOR_MERGE_BASE=c28cd59f0a0c7e7730b139d09adb78ba458368b4 run main-rows-on-the-head "$MAINROWS"
rhead=$?
head_fails=$(fails main-rows-on-the-head)

# Control 1: the head's play of seed 278 with the carry off, as main plays it.
mutate "$COLLAB" 'const head = await judgeSeed(278, undefined, NO_MARKER);' \
  'const head = { ...(await judgeSeed(278, undefined, NO_MARKER)), head: await play(278, "main", undefined, NO_MARKER) };'
run control-278-carry-off "$COLLAB" -t "$ROW278"
c1=$?
c1_fails=$(fails control-278-carry-off)
git checkout -- "$COLLAB"
# Control 2: the worse-than-main finding read against main itself, so nothing is lost.
mutate "$COLLAB" 'const lost = worseThanMain(head.head, main);' 'const lost = worseThanMain(main, main);'
run control-278-label "$COLLAB" -t "$ROW278"
c2=$?
c2_fails=$(fails control-278-label)
git checkout -- "$COLLAB"
# Control 3: an answer-start message that begins with the refusal prefix.
LIMITS="$root/packages/contracts/src/dispatch-api-limits.ts"
mutate "$LIMITS" 'export const DOCUMENT_ANSWER_START_MESSAGE = "dispatch.answer_start";' \
  'export const DOCUMENT_ANSWER_START_MESSAGE = "dispatch.update_refused:answer_start";'
run control-constants "$ANSWER" -t "$ROWCONST"
c3=$?
c3_fails=$(fails control-constants)
git checkout -- "$LIMITS"

echo "statuses: rows-278=$r278/$passes278 row-constants=$rconst/$passesconst main-rows-unset=$runset unset-skips=$unset_skips main-rows-on-the-head=$rhead head-failures=$head_fails control-278-carry-off=$c1/$c1_fails control-278-label=$c2/$c2_fails control-constants=$c3/$c3_fails"
[ "$r278" -eq 0 ] && [ "$passes278" -eq 3 ] && [ "$rconst" -eq 0 ] && [ "$passesconst" -eq 1 ] && [ "$runset" -eq 0 ] && [ "$unset_skips" -eq 5 ] &&
  [ "$rhead" -ne 0 ] && [ "$head_fails" -eq 5 ] &&
  [ "$c1" -ne 0 ] && [ "$c1_fails" -eq 1 ] && [ "$c2" -ne 0 ] && [ "$c2_fails" -eq 1 ] &&
  [ "$c3" -ne 0 ] && [ "$c3_fails" -eq 1 ]
