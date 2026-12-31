#!/usr/bin/env bash
# people-replies-shards.sh SIDE COMMIT PACKAGE SHARDS MINUTES [TEST-REGEX]: a package of packages/envoy in shards, each its own process with its own limit, on COMMIT (SIDE base) or on the tree (SIDE tree); one line for each test that did not pass
set -uo pipefail
side=$1 base=$2 pkg=$3 shards=$4 minutes=$5 only=${6:-.}
x=$(mktemp -d); root=$PWD
if [ "$side" = base ]; then git worktree add -q --detach "$x/base" "$base" || exit 1; root=$x/base; fi
go -C "$root/packages/envoy" test -c -tags testhooks -o "$x/t.test" "./$pkg" || exit 1
cd "$root/packages/envoy/$pkg" || exit 1
"$x/t.test" -test.list "$only" | grep '^Test' > "$x/names"
echo "SIDE $side of $(git -C "$root" rev-parse HEAD), $(wc -l < "$x/names") tests of $pkg in $shards shards of at most $minutes min"
for k in ${SHARD_SET:-$(seq 0 $((shards-1)))}; do
  awk -v k="$k" -v n="$shards" 'NR%n==k' "$x/names" | grep -vxE "${SKIP_TESTS:-none}" > "$x/s$k"
  [ -s "$x/s$k" ] || continue
  began=$(date +%s)
  "$x/t.test" -test.v -test.count 1 -test.parallel 6 -test.timeout "${minutes}m" -test.run "^($(paste -sd'|' "$x/s$k"))\$" > "$x/o$k" 2>&1; a=$?
  grep -oE '^--- (PASS|SKIP|FAIL): [^ ]+' "$x/o$k" | awk '{print $3}' | sort -u > "$x/v$k"
  echo "SHARD $k exit $a in $(( $(date +%s)-began )) s: $(wc -l < "$x/s$k") tests, $(grep -c '^--- PASS' "$x/o$k") passed, $(grep -c '^--- SKIP' "$x/o$k") skipped, $(grep -c '^--- FAIL' "$x/o$k") failed"
  grep -E '^ *--- FAIL' "$x/o$k" | sed -E 's/^ *--- FAIL: ([^ ]+) \((.*)\)/FAILED \1 \2/'
  sort -u "$x/s$k" | comm -23 - "$x/v$k" | sed 's/^/NO-VERDICT /'
  grep -E '^panic: |^fatal error' "$x/o$k" | sort | uniq -c | head -4
  grep -hE '^NILPROBE' "$x/o$k" | sort | uniq -c
done
echo FULL-BEGIN; for k in $(seq 0 $((shards-1))); do [ -f "$x/o$k" ] && grep -vE '"level":"(DEBUG|INFO)"' "$x/o$k"; done | gzip -9c | base64 -w 180; echo FULL-END
echo "SHARDS-DONE $side $pkg"
