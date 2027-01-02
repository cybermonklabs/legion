set -u
rm -f zz-loop.sh
/work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts 2>&1 | tail -1 | cut -c1-80
(cd packages/contracts && bun run gen:api > /tmp/ga 2>&1; echo "gen:api $?")
git status --short | grep -v zz-loop | head
for p in contracts envoy-client pi-shared pi-envoy pi-legion claude-envoy dispatch; do (cd packages/$p && bun run typecheck > /tmp/o 2>&1; echo "== tsc $p exit $?"; grep error /tmp/o | head -12 | cut -c1-260); done
C=2b71e599c7fcc18893f571114268a98e4d987d8e; P=95703c049cf8495e810a37717ff1395bc5d57a30; B=0ca0d15600aed2bd8e0069597181ce81800fac59; J=$(git log -1 --format=%P)
git fetch -q --depth=1 https://github.com/cybermonklabs/legion.git $C 2>&1 | tail -1; git fetch -q --depth=1 https://github.com/cybermonklabs/legion.git $P 2>&1 | tail -1; git fetch -q --depth=1 https://github.com/cybermonklabs/legion.git $B 2>&1 | tail -1
echo "join $J"
F=$( (git diff --name-only --diff-filter=d $C; git diff --name-only --diff-filter=d $P) | sort -u | grep -E '\.(ts|tsx|json|js|mjs)$' | grep -v 'bun.lock'); echo "biome over $(echo "$F" | wc -l) files"
bunx biome check --diagnostic-level=warn $F > /tmp/o 2>&1; echo "== biome exit $?"; tail -6 /tmp/o | cut -c1-200
sum() { grep -aE '^\(fail\)|^ *[0-9]+ (pass|fail|skip|error)|^error:|^Ran ' "$1" | sort | uniq -c | sort -rn | head -40 | cut -c1-260; }
(cd packages/envoy-client; bun test --timeout=60000 > /tmp/ec 2>&1; echo "== suite envoy-client exit $?"; sum /tmp/ec)
T=$( (git diff --name-only --diff-filter=d $B $C; git diff --name-only --diff-filter=d $B $P) | sort -u | grep -E '^packages/(pi-envoy|claude-envoy|pi-shared|contracts|pi-legion)/.*\.test\.ts$|^scripts/.*\.test\.ts$'); echo "changed test files outside envoy-client: $(echo "$T" | wc -l)"
for p in packages/claude-envoy packages/pi-envoy packages/pi-shared packages/contracts packages/pi-legion scripts; do
  L=$(echo "$T" | grep "^$p/" | sed "s#^$p/#./#"); [ -n "$L" ] || continue
  for f in $L; do (cd $p; timeout 600 bun test --timeout=60000 $f > /tmp/t 2>&1; c=$?; if [ $c = 0 ]; then echo "ok $p/$f $(grep -aE '^ *[0-9]+ (pass|skip)' /tmp/t | tr -s ' \n' ' ')"; else echo "== RED $p/$f exit $c"; sum /tmp/t; fi); done
done
echo ENDCX1
