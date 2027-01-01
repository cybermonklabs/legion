set -uo pipefail
/work/bin/rt-npm-cache bun install --frozen-lockfile > /work/tmp/inst.log 2>&1 || { tail -20 /work/tmp/inst.log; exit 1; }
one() { (cd packages/pi-envoy; timeout -k 2 100 bun test --timeout=30000 --preload @legion/test-fixtures/row-deadline extensions/envoy.test.ts -t 'host leaves while Dispatch stores its 1' > /work/tmp/o.$1.$2 2>&1; echo $? > /work/tmp/s.$1.$2); }
many() { for l in 1 2 3 4 5 6 7 8 9 10 11 12; do for j in $(seq 1 16); do one $1 $l-$j & done; wait; done; n=$(cat /work/tmp/s.$1.* | wc -l); b=$(grep -Lx 0 /work/tmp/s.$1.* | wc -l); echo "CTL $1 $n runs $b red"; for f in $(grep -Lx 0 /work/tmp/s.$1.* | sed 's,/s\.,/o.,' | head -40); do grep -E '^\(fail\)|^\+ |^error' $f; done | cut -c1-200 | sort | uniq -c | sort -rn | head -8; }
nproc; many n5
git cat-file -e 825a4e28e9b402a49397b2b306e12f49396475b2 2>/dev/null && git checkout -q 825a4e28e9b402a49397b2b306e12f49396475b2 -- packages && echo "on main: $(git diff --cached --stat HEAD | tail -1)" && many main
git checkout -q HEAD -- packages; python3 -I fix.py && many fixed
