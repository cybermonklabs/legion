#!/usr/bin/env bash
# tests/seed-baseline-test.sh [tools dir]: the seed step's census check, run on the baseline function
# of each script that seeds the corpus (c-write's three run scripts, clag-body.sh, cpagefz.sh) in
# <tools dir> (default: this script's parent), with psql and qnull stubbed:
#   wired   each script holds SHAPE_ARMS=124|1358|65|1|1|4680|3021|2454|1699|106|69 and
#           SHAPE_QNULL=5085, calls baseline corpus "$SHAPE_QNULL" after the base's server settles the
#           corpus, and seeds from SEED_TREE's checkout with a SEED-TREE line;
#   line    the SEED-TREE line, run with the script's head variable (SOURCE, EXPECT_HEAD or
#           FROZEN_HEAD): "SEED-TREE <sha> (the head)" where SEED_TREE is the head, and
#           "SEED-TREE <sha> (not the head <head>: ...)" where it is not;
#   ten     SHAPEA-1..SHAPEJ-1 each at those arms and Q(NULL): exit 0, ten BASELINE lines;
#   nine    the same without SHAPEJ-1: exit 1, a line saying corpus holds 9 of the ten;
#   qnull   ten, SHAPEC-1 at Q(NULL) 5084: exit 1;
#   arms    ten, SHAPEF-1 with one tuple fewer: exit 1.
# Prints PASS or each FAIL; exits non-zero on any.
set -uo pipefail
here=$(cd "$(dirname "$0")" && pwd)
tools=$(cd "${1:-$(dirname "$here")}" && pwd)
T=$(mktemp -d)
fails=()
f() { fails+=("$*"); }
arms='124|1358|65|1|1|4680|3021|2454|1699|106|69'
W=$tools/inputs/step2-m9/write-lag
scripts=("$W/v13/count-jobs/run-cwrite.sh" "$W/v13/count-jobs/run-cwrite-fn.sh" "$W/v13/count-jobs/run-cwrite-links.sh"
  "$W/clag/clag-body.sh" "$tools/inputs/step2-m9/page/cpagefz.sh")

# rows <file> <keys> [key=qnull] [key=arms]: a stub's census, "<key>|<arms>" lines and "<key> <qnull>"
# lines in <file>.q.
rows() {
  local out=$1 keys=$2 q=${3:-=} a=${4:-=} k
  local qk=${q%%=*} qv=${q#*=} ak=${a%%=*} av=${a#*=}
  : > "$out" && : > "$out.q"
  for k in $keys; do
    if [ "$k" = "$ak" ]; then echo "$k|$av"; else echo "$k|$arms"; fi >> "$out"
    if [ "$k" = "$qk" ]; then echo "$k $qv"; else echo "$k 5085"; fi >> "$out.q"
  done
}

# run <script> <census file>: the script's baseline over the census, its output in <census>.out.
run() {
  local fn
  fn=$(sed -n '/^baseline() {/,/^}/p' "$1" | sed "s|/work/|$T/work/|g")
  mkdir -p "$T/work"
  (
    say() { echo "T-$*"; }
    fail() { echo "T-FAILED $*"; exit 1; }
    psql() { cat "$CENSUS"; }
    PGPORT=5433 PGPORT_OWN=5440
    qnull() { awk -v k="$2" '$1 == k { print $2 }' "$CENSUS.q"; }
    eval "$(grep -E '^SHAPE_(ARMS|QNULL)=' "$1")"
    eval "$fn"
    CENSUS=$2 baseline corpus "$SHAPE_QNULL"
  ) > "$2.out" 2>&1
}

ten='SHAPEA-1 SHAPEB-1 SHAPEC-1 SHAPED-1 SHAPEE-1 SHAPEF-1 SHAPEG-1 SHAPEH-1 SHAPEI-1 SHAPEJ-1'
nine=${ten% SHAPEJ-1}
for s in "${scripts[@]}"; do
  n=$(basename "$s")
  # ---- wired
  grep -qxF "SHAPE_ARMS=\"$arms\"" "$s" && grep -qx 'SHAPE_QNULL=5085' "$s" || f "wired $n: SHAPE_ARMS or SHAPE_QNULL is not the earlier records'"
  grep -qE '^ *baseline corpus "\$SHAPE_QNULL"$' "$s" || f "wired $n: no baseline corpus \"\$SHAPE_QNULL\""
  grep -qE 'say "SEED-TREE \$SEED_TREE \(\$seed_is\)"' "$s" && grep -qE '^\s*\(cd "?(/work/seed|\$W/seed)/packages/envoy"? && ISSUE_SHAPE_DATABASE_URL' "$s" ||
    f "wired $n: the seed does not run from SEED_TREE's checkout with a SEED-TREE line"
  # ---- line
  lines=$(grep -E '^\s*(local )?seed_is=|\|\| seed_is=|say "SEED-TREE' "$s" | sed 's/^\s*local //')
  for c in same other; do
    out=$(
      say() { echo "T-$*"; }
      SOURCE=1111111111111111111111111111111111111111 EXPECT_HEAD=$SOURCE FROZEN_HEAD=$SOURCE
      if [ "$c" = same ]; then SEED_TREE=$SOURCE; else SEED_TREE=2222222222222222222222222222222222222222; fi
      eval "$lines"
    )
    if [ "$c" = same ]; then want="T-SEED-TREE 1111111111111111111111111111111111111111 (the head)"; else want="T-SEED-TREE 2222222222222222222222222222222222222222 (not the head 1111111111111111111111111111111111111111: the params' SEED_TREE comment says why)"; fi
    [ "$out" = "$want" ] || f "line $n $c: '$out'"
  done
  grep -q 'base-a190916b-backlink-count' "$s" && f "wired $n: names the gone oracle base-a190916b-backlink-count"
  [ -n "$(sed -n '/^baseline() {/,/^}/p' "$s")" ] || { f "wired $n: no baseline function"; continue; }
  # ---- ten
  rows "$T/$n.ten" "$ten"
  run "$s" "$T/$n.ten" && [ "$(grep -c "^T-BASELINE corpus SHAPE[A-J]-1 arms=$arms qnull=5085\$" "$T/$n.ten.out")" = 10 ] ||
    f "ten $n: $(tail -1 "$T/$n.ten.out" | cut -c1-200)"
  # ---- nine
  rows "$T/$n.nine" "$nine"
  if run "$s" "$T/$n.nine"; then f "nine $n: passed on nine copies"; fi
  grep -q '^T-BASELINE corpus holds 9 of the ten' "$T/$n.nine.out" && grep -q '^T-FAILED baseline corpus' "$T/$n.nine.out" ||
    f "nine $n: $(tail -1 "$T/$n.nine.out" | cut -c1-200)"
  # ---- qnull
  rows "$T/$n.qnull" "$ten" SHAPEC-1=5084
  if run "$s" "$T/$n.qnull"; then f "qnull $n: passed with SHAPEC-1 at 5084"; fi
  grep -q '^T-FAILED baseline corpus' "$T/$n.qnull.out" || f "qnull $n: $(tail -1 "$T/$n.qnull.out" | cut -c1-200)"
  # ---- arms
  rows "$T/$n.arms" "$ten" x=0 "SHAPEF-1=124|1358|65|1|1|4679|3021|2454|1699|106|69"
  if run "$s" "$T/$n.arms"; then f "arms $n: passed with SHAPEF-1 one tuple short"; fi
  grep -q '^T-FAILED baseline corpus' "$T/$n.arms.out" || f "arms $n: $(tail -1 "$T/$n.arms.out" | cut -c1-200)"
done

if [ "${#fails[@]}" = 0 ]; then
  echo "PASS seed-baseline-test: wired, line (the head, not the head), ten, nine (refused), qnull (refused), arms (refused) in ${#scripts[@]} scripts"
  rm -rf "$T"
  exit 0
fi
printf 'FAIL %s\n' "${fails[@]}"
echo "work dir $T"
exit 1
