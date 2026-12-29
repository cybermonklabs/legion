set -uo pipefail
/work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts > /work/tmp/bun-install.log 2>&1 || true
mkdir -p /work/out; A=packages/envoy/internal/dispatch/api
echo "NAMED commit $(git rev-parse HEAD) its head $(git rev-parse HEAD~1)"
python3 - <<'P'
p='packages/envoy/internal/dispatch/api/issue_list_equality_test.go'; s=open(p).read()
if 's.queryListing(ctx,' in s and 'queryListing(' not in open('packages/envoy/internal/dispatch/api/issue_queries.go').read(): open(p,'w').write(s.replace('s.queryListing(ctx,','s.queryListingAtCut(ctx,')); print('NAMED stand-in for the queryListing that main misses')
P
(cd packages/envoy && go test -c -o /work/tmp/api.test ./internal/dispatch/api/) > /work/out/compile.log 2>&1 || { grep -v downloading /work/out/compile.log | head -30 | sed 's/^/NAMED /'; exit 1; }
one() { w=$1; (cd $A && ZZ_OUT=/work/out/$w ZZ_SCALE=$2 ZZ_SHARE=0.0366 timeout 13400 /work/tmp/api.test -test.v -test.timeout 0 -test.run '^TestZZSearchLimit$' 2>&1) | tee /work/out/$w.log | stdbuf -o0 tr -d '\026' | grep --line-buffered -aE '^ZZ|zz_[a-z]+_test\.go:[0-9]+: |^panic|^--- ' | grep --line-buffered -av 'cloned from' | sed -u 's/^/NAMED /' | stdbuf -oL cut -c1-600; c=${PIPESTATUS[0]}
  echo "NAMED $w exit $c"; return $c; }
one smoke 0.02 || exit 1
rc=0; one full 1 || rc=1
echo "NAMED done rc $rc"; exit $rc
