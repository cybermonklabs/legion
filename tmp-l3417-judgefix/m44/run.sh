#!/usr/bin/env bash
# run.sh: judges every key of keys.txt (seed:own or seed:nomarker; own also with no carry) twice,
# with the workspace's collab file (jf-base) and with stated losses' third-writer term off
# (jf-nodisj), in four shards each, and prints every line whose verdict, stated cases or findings
# differ.
set -u
root=$(git rev-parse --show-toplevel)
cd "$root" || exit 70
OUT=/work/out
mkdir -p "$OUT"
HERE=$root/tmp-l3417-judgefix/m44
echo "commit $(git rev-parse HEAD)"
/work/bin/rt-npm-cache bun install --frozen-lockfile > "$OUT/install.log" 2>&1 || {
  tail -40 "$OUT/install.log"
  exit 70
}
cd packages/proof-editor || exit 70
cp "$HERE/jf-base.test.ts" "$HERE/jf-nodisj.test.ts" tests/
split -n l/4 -d "$HERE/keys.txt" "$OUT/keys-"
for variant in base nodisj; do
  for part in 00 01 02 03; do
    JF_KEYS=$(paste -sd, "$OUT/keys-$part") bun test --timeout 7200000 "tests/jf-$variant.test.ts" \
      -t 'JFDEBUG deletions' > "$OUT/$variant-$part.log" 2>&1 &
  done
done
wait
for variant in base nodisj; do
  for part in 00 01 02 03; do
    echo "$variant $part: $(grep -c '^JFD' "$OUT/$variant-$part.log") lines, $(grep -E '^ *[0-9]+ (pass|fail)$' "$OUT/$variant-$part.log" | tr '\n' ' ')"
  done
  cat "$OUT/$variant"-*.log | grep '^JFD' | sort > "$OUT/$variant.txt"
done
echo "keys $(wc -l < "$HERE/keys.txt"), lines base $(wc -l < "$OUT/base.txt"), nodisj $(wc -l < "$OUT/nodisj.txt")"
echo "== moved (base || without the term)"
diff "$OUT/base.txt" "$OUT/nodisj.txt" | grep -E '^[<>]'
echo "keys $(wc -l < "$HERE/keys.txt"), lines base $(wc -l < "$OUT/base.txt"), nodisj $(wc -l < "$OUT/nodisj.txt")"
for variant in base nodisj; do
  echo "$variant verdicts: $(awk '{print $3, $4}' "$OUT/$variant.txt" | sed -E 's/^(own|nomarker|own-carryoff) (\([a-z]\)|pass|not).*/\1 \2/' | sort | uniq -c | tr '\n' ';')"
done
