#!/usr/bin/env bash
set -uo pipefail
export CMP_OUT=/work/out/cmp; mkdir -p "$CMP_OUT"
bun install --frozen-lockfile --ignore-scripts > "$CMP_OUT/install.txt" 2>&1 || exit 70
for n in before after; do
  bun test --timeout 170000 -t "dump the real tree" "scripts/e2e/lib/cmp-$n.test.ts" > "$CMP_OUT/$n.txt" 2>&1; echo "$n exit $?"
  grep -aE "^$n |\(fail\)|error" "$CMP_OUT/$n.txt"
done
sha256sum "$CMP_OUT"/dump-*.json; cmp "$CMP_OUT/dump-before.json" "$CMP_OUT/dump-after.json" && echo READINGS-IDENTICAL
bun --cpu-prof --cpu-prof-md --cpu-prof-dir="$CMP_OUT" test --timeout 170000 -t "dump the real tree" scripts/e2e/lib/cmp-after.test.ts > "$CMP_OUT/profile.txt" 2>&1; echo "profile exit $?"; ls -la "$CMP_OUT"
