#!/usr/bin/env bash
# The collab file's generators at every seed the merge group's targets and :bun_test run, with
# STRUCTURAL_CARRY_PRINT_SHARED=1, twice: as committed (pass "record"), and where two proved limits
# meet on one item, with the look one gives back overriding the other's removal (pass "noremoval"),
# listing every seed and delivery whose verdict differs; then the pinned rows' controls.
set -u
root=$(git rev-parse --show-toplevel)
cd "$root" || exit 70
OUT=/work/out
mkdir -p "$OUT"
LIST="$root/tmp-l3417-proofrows/list-junit.ts"
echo "commit $(git rev-parse HEAD)"
git cat-file -p HEAD | sed -n '1,3p'
/work/bin/rt-npm-cache bun install --frozen-lockfile > "$OUT/install.log" 2>&1 || {
  tail -40 "$OUT/install.log"
  exit 70
}
cd packages/proof-editor || exit 70
FILE=tests/structural-carry-collab.test.ts
cp "$FILE" "$OUT/collab.orig"
WINDOW='generated:.other.writers.type.beside.*seed.[0-9]+$'
NOMARKER='generated:.other.writers.type.beside.*seed.[0-9]+,.a.reconnect.*writes.no.marker.*no.surface.reads.worse.than.main.past.the.run.with.nothing.replaced$'
BREAKS='generated:.Bob.deletes.letters.and.inserts.or.deletes.hard.breaks.*seed.[0-9]+$'
# name|prefix|first|count|pattern ("" runs the whole file at :bun_test's seeds)
shards=(
  "bun-test-share|STRUCTURAL_CARRY|1|60|"
)
for from in 61 241 421 601 781 961 1141 1321; do
  shards+=("window-$from|STRUCTURAL_CARRY|$from|$((from + 179))|$WINDOW")
done
for from in 61 541 1021; do
  shards+=("no-marker-$from|STRUCTURAL_CARRY|$from|$((from + 479))|$NOMARKER")
done
for from in 151 651; do
  shards+=("breaks-$from|STRUCTURAL_CARRY_BREAK|$from|$((from + 499))|$BREAKS")
done
shard() {
  IFS='|' read -r name prefix first count pattern <<< "$1"
  local env=(STRUCTURAL_CARRY_PRINT_SHARED=1)
  [ "$first" != 1 ] && env+=("${prefix}_SEEDS=$count" "${prefix}_SEEDS_FROM=$first")
  local filter=()
  [ -n "$pattern" ] && filter=(-t "$pattern")
  env "${env[@]}" bun test --timeout 47000 --preload @legion/test-fixtures/row-deadline \
    --reporter=junit --reporter-outfile="$OUT/$PASS-$name.xml" "$FILE" "${filter[@]}" > "$OUT/$PASS-$name.log" 2>&1
  echo "$?" > "$OUT/$PASS-$name.exit"
}
export -f shard
export OUT FILE
patch_file() {
  TARGET=$FILE NEEDLE=$1 WITH=$2 bun -e '
const { TARGET: p, NEEDLE: n, WITH: w } = process.env;
const s = await Bun.file(p).text();
if (s.split(n).length !== 2) throw new Error(`the anchor is not in ${p} exactly once`);
await Bun.write(p, s.replace(n, () => w));
'
}
run_pass() {
  export PASS=$1
  local start
  start=$(date +%s)
  printf '%s\n' "${shards[@]}" | xargs -d '\n' -P 7 -I{} bash -c 'shard "$1"' _ {}
  echo "== pass $PASS: all shards took $(($(date +%s) - start)) s"
  for entry in "${shards[@]}"; do
    name=${entry%%|*}
    echo "== $PASS $name: exit $(cat "$OUT/$PASS-$name.exit")"
    bun "$LIST" "$OUT/$PASS-$name.xml" | grep -E '^(FAIL|ran:)' | cut -c1-400
    grep -E "^other writers' generated seeds: " "$OUT/$PASS-$name.log" | cut -c1-3000
    grep -E '^(Ran |error: .*(SEEDS|seed of the run))' "$OUT/$PASS-$name.log"
  done
  cat "$OUT/$PASS"-*.log | grep -E '^SEED ' | sort -u > "$OUT/$PASS-seeds.txt"
  echo "== pass $PASS: SEED lines $(wc -l < "$OUT/$PASS-seeds.txt")"
}
run_pass record
cat "$OUT/record-seeds.txt"
patch_file 'const removalWins = without !== "removal over a look";' 'const removalWins = false;' || exit 70
run_pass noremoval
cp "$OUT/collab.orig" "$FILE"
compare() {
  bun -e '
const read = async (p) => {
  const map = new Map();
  for (const line of (await Bun.file(p).text()).split("\n")) {
    const m = /^SEED (seed \d+), (.*?), verdict (.*?), worse than main/.exec(line);
    if (m === null) continue;
    const key = `${m[1]}, ${m[2]}`;
    map.set(key, [...(map.get(key) ?? []), m[3]].sort());
  }
  return map;
};
const [ours, theirs] = [await read(process.argv[1]), await read(process.argv[2])];
let changed = 0;
for (const [key, verdicts] of ours) {
  const other = theirs.get(key);
  if (other !== undefined && other.join(" / ") !== verdicts.join(" / ")) { changed++; console.log(`CHANGED ${key}: ${verdicts.join(" / ")} || ${other.join(" / ")}`); }
}
console.log(`changed: ${changed} of ${ours.size}`);
' "$1" "$2"
}
echo "== verdicts the removal over a look changes (seed, delivery: as committed || the look overriding)"
compare "$OUT/record-seeds.txt" "$OUT/noremoval-seeds.txt"

# Controls: each limit taken away in a copy of the file, and the rows that pin it run there.
control() {
  local name=$1 needle=$2 with=$3 rows=$4
  patch_file "$needle" "$with" || { echo "$name: anchor missing"; return; }
  diff -u "$OUT/collab.orig" "$FILE"
  bun test --timeout 47000 --preload @legion/test-fixtures/row-deadline \
    --reporter=junit --reporter-outfile="$OUT/$name.xml" "$FILE" -t "$rows" > "$OUT/$name.log" 2>&1
  echo "== $name: exit $?"
  grep -v '^\s*at ' "$OUT/$name.log" | grep -E '^(\(fail\)|error:|Expected|Received|- |\+ )' | cut -c1-300
  bun "$LIST" "$OUT/$name.xml"
  cp "$OUT/collab.orig" "$FILE"
}
control control-carried-rewrite 'without === "carried rewrite"' 'true' "seed 54 reads the seed's b twice|seed 422 reads, on every"
control control-diff-marks 'without === "diff marks"' 'true' "seed 60 reads Carol's R"
control control-late-delete 'without === "late delete"' 'true' 'seed 1091, with nothing before the answer from'
control control-mark-loss 'without === "mark on a deleted copy"' 'true' "seed 278, in acb|seed 1399 reads her|seed 1207 reads Alice's look"
control control-ordinary-edit 'without === "ordinary edit"' 'true' 'seed (422|247) reads'
control control-order-by-origin 'const byOrigin = without !== "order by origin";' 'const byOrigin = false;' 'seed 1380 reads by item|seed 1190 reads, on every|seed 208, with nothing before'
control control-looks-set-by-place 'const setByPlace = without !== "looks set by place";' 'const setByPlace = false;' 'seed 283, two writers: Alice types|seed 583, with Carol|seed 399: Carol'
control control-removal-over-a-look 'const removalWins = without !== "removal over a look";' 'const removalWins = false;' 'seed 399: Carol'
control control-nodes-by-place 'without === "nodes by place"' 'true' 'seed 1466 records Bob'
