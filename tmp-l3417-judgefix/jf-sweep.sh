#!/usr/bin/env bash
# The collab file's generators at every seed the merge group's targets and :bun_test run, with
# STRUCTURAL_CARRY_PRINT_SHARED=1, once per pass of the passes file named by $1: each line is
# name<TAB>version<TAB>needle<TAB>with<TAB>srcpatch, the version a copy of the collab file under
# tmp-l3417-judgefix/versions, patched where a needle is given (it must stand once), or, where the
# needle is @name, by the patch tmp-l3417-judgefix/fix-patches/name. Where srcpatch is given, the
# pass runs in its own copy of packages/proof-editor, packages/pe-<name>, whose src the patch
# tmp-l3417-judgefix/src-patches/<srcpatch> changes (paths a/packages/proof-editor/...). Every
# pass's shards share one queue; each pass prints its rows' failures, the generator summaries and
# its SEED lines. Then the controls file named by $2, if any:
# name<TAB>version<TAB>needle<TAB>with<TAB>rows<TAB>srcpatch.
set -u
root=$(git rev-parse --show-toplevel)
cd "$root" || exit 70
OUT=/work/out
mkdir -p "$OUT"
JF="$root/tmp-l3417-judgefix"
LIST="$JF/list-junit.ts"
echo "commit $(git rev-parse HEAD)"
git cat-file -p HEAD | sed -n '1,3p'
/work/bin/rt-npm-cache bun install --frozen-lockfile > "$OUT/install.log" 2>&1 || {
  tail -40 "$OUT/install.log"
  exit 70
}
PE="$root/packages/proof-editor"
cd "$PE" || exit 70
sha256sum src/*.ts tests/carry-test-room.ts | sort -k2
# The package a pass or control runs in: the package itself, or a copy whose src the pass's
# source patch changes.
package_for() {
  local name=$1 srcpatch=$2
  if [ -z "$srcpatch" ]; then
    echo "$PE"
    return 0
  fi
  local copy="$root/packages/pe-$name"
  rm -rf "$copy"
  cp -a "$PE" "$copy" || return 1
  patch -s -E -p3 -d "$copy" < "$JF/src-patches/$srcpatch" >&2 || return 1
  echo "$copy"
}
make_file() {
  local file=$1 version=$2 needle=$3 with=$4
  cp "$JF/versions/$version" "$file" || return 1
  [ -z "$needle" ] && return 0
  if [ "${needle#@}" != "$needle" ]; then
    bun "$JF/fix-patches/apply.ts" "$file" "$JF/fix-patches/${needle#@}"
    return
  fi
  TARGET=$file NEEDLE=$needle WITH=$with bun -e '
const { TARGET: p, NEEDLE: n, WITH: w } = process.env;
const s = await Bun.file(p).text();
if (s.split(n).length !== 2) throw new Error(`the anchor is not in ${p} exactly once: ${n}`);
await Bun.write(p, s.replace(n, () => w));
'
}
WINDOW='generated:.other.writers.type.beside.*seed.[0-9]+$'
NOMARKER='generated:.other.writers.type.beside.*seed.[0-9]+,.a.reconnect.*writes.no.marker.*the.judge.finds.nothing.that.blocks$'
BREAKS='generated:.Bob.deletes.letters.and.inserts.or.deletes.hard.breaks.*seed.[0-9]+$'
# shard name|prefix|first|count|pattern ("" runs the whole file at :bun_test's seeds)
shards=("bun-test-share|STRUCTURAL_CARRY|1|60|")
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
  IFS='|' read -r pass name prefix first count pattern <<< "$1"
  local env=(STRUCTURAL_CARRY_PRINT_SHARED=1)
  [ "$first" != 1 ] && env+=("${prefix}_SEEDS=$count" "${prefix}_SEEDS_FROM=$first")
  local filter=()
  [ -n "$pattern" ] && filter=(-t "$pattern")
  cd "$(cat "$OUT/$pass.package")" || exit 70
  env "${env[@]}" bun test --timeout 47000 --preload @legion/test-fixtures/row-deadline \
    --reporter=junit --reporter-outfile="$OUT/$pass-$name.xml" "tests/jf-$pass.test.ts" \
    "${filter[@]}" > "$OUT/$pass-$name.log" 2>&1
  echo "$?" > "$OUT/$pass-$name.exit"
}
export -f shard
export OUT
passes=()
# A tab is whitespace to read, which would merge empty fields; the unit separator keeps them.
while IFS=$'\x1f' read -r name version needle with srcpatch; do
  [ -z "$name" ] && continue
  package=$(package_for "$name" "${srcpatch:-}") || {
    echo "pass $name: no package"
    exit 70
  }
  echo "$package" > "$OUT/$name.package"
  make_file "$package/tests/jf-$name.test.ts" "$version" "$needle" "$with" || {
    echo "pass $name: no file"
    exit 70
  }
  echo "pass $name: $version $(sha256sum < "$package/tests/jf-$name.test.ts" | cut -c1-16)${needle:+ patched}${srcpatch:+ src $srcpatch}"
  [ -n "$needle" ] && diff "$JF/versions/$version" "$package/tests/jf-$name.test.ts"
  [ -n "${srcpatch:-}" ] && diff -r "$PE/src" "$package/src"
  passes+=("$name")
done < <(tr '\t' '\037' < "$JF/$1")
start=$(date +%s)
for pass in "${passes[@]}"; do
  for entry in "${shards[@]}"; do printf '%s|%s\n' "$pass" "$entry"; done
done | xargs -d '\n' -P 7 -I{} bash -c 'shard "$1"' _ {}
echo "== all passes took $(($(date +%s) - start)) s"
for pass in "${passes[@]}"; do
  for entry in "${shards[@]}"; do
    name=${entry%%|*}
    echo "== $pass $name: exit $(cat "$OUT/$pass-$name.exit")"
    bun "$LIST" "$OUT/$pass-$name.xml" | grep -E '^(FAIL|ran:)' | cut -c1-400
    grep -E "^other writers' generated seeds: " "$OUT/$pass-$name.log" | cut -c1-1500
    grep -E '^(Ran |error: .*(SEEDS|seed of the run))' "$OUT/$pass-$name.log"
  done
  cat "$OUT/$pass"-*.log | grep -E '^SEED ' | sort -u > "$OUT/$pass-seeds.txt"
  echo "== pass $pass: SEED lines $(wc -l < "$OUT/$pass-seeds.txt")"
  sed "s/^/P $pass /" "$OUT/$pass-seeds.txt"
  cat "$OUT/$pass"-*.log | grep -E '^(FINDING|BYCONTENT|READS|ITEMS|REPORTS|EDITED|LEFTOUT) ' | sort -u | sed "s/^/P $pass /"
done
[ -z "${2:-}" ] && exit 0
# Controls: a limit taken away in a copy of the file, or a carry fix taken away in a copy of the
# package, and the rows that pin it run there.
while IFS=$'\x1f' read -r name version needle with rows srcpatch; do
  [ -z "$name" ] && continue
  package=$(package_for "$name" "${srcpatch:-}") || {
    echo "== $name: no package"
    continue
  }
  make_file "$package/tests/jf-control.test.ts" "$version" "$needle" "$with" || {
    echo "== $name: anchor missing"
    continue
  }
  diff "$JF/versions/$version" "$package/tests/jf-control.test.ts"
  (cd "$package" && bun test --timeout 47000 --preload @legion/test-fixtures/row-deadline \
    --reporter=junit --reporter-outfile="$OUT/$name.xml" tests/jf-control.test.ts -t "$rows" \
    > "$OUT/$name.log" 2>&1 < /dev/null)
  echo "== $name: exit $?"
  grep -v '^\s*at ' "$OUT/$name.log" | grep -E '^(\(fail\)|error:|Expected|Received|- |\+ )' | cut -c1-300
  bun "$LIST" "$OUT/$name.xml" | cut -c1-300
  [ "$package" != "$PE" ] && rm -rf "$package"
done < <(tr '\t' '\037' < "$JF/$2")
exit 0
