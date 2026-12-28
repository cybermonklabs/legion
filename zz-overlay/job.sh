set -uo pipefail
/work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts > /work/tmp/bun-install.log 2>&1 || true
mkdir -p /work/out; A=packages/envoy/internal/dispatch/api
echo "NAMED commit $(git rev-parse HEAD) its head $(git rev-parse HEAD~1)"
(cd packages/envoy && go test -c -o /work/tmp/api.test ./internal/dispatch/api/) > /work/out/compile.log 2>&1 || { grep -v downloading /work/out/compile.log | head -30 | sed 's/^/NAMED /'; exit 1; }
(cd $A && ZZ_OUT=/work/out/p ZZ_SCALE=0.05 timeout 3000 /work/tmp/api.test -test.v -test.timeout 0 -test.run '^TestZZSearchPlanning$' > /work/out/p.log 2>&1); c=$?
echo "NAMED planning exit $c"; tr -d '\026' < /work/out/p.log | grep -aE '^ZZ|zz_[a-z]+_test\.go:[0-9]+: |^panic|^--- ' | grep -av 'cloned from' | sed 's/^/NAMED /' | cut -c1-420
gzip -9 /work/out/*.log; echo "NAMED done rc $c"; exit $c
