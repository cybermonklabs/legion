set -uo pipefail
/work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts > /work/tmp/bun-install.log 2>&1 || true
mkdir -p /work/out /work/tmp/bins; A=packages/envoy/internal/dispatch/api; ROOT=$PWD
echo "NAMED commit $(git rev-parse HEAD) its head $(git rev-parse HEAD~1)"
(cd packages/envoy && go test -c -o /work/tmp/bins/head.test ./internal/dispatch/api/) > /work/out/compile.log 2>&1 || { grep -v downloading /work/out/compile.log | head -30 | sed 's/^/NAMED /'; exit 1; }
rc=0
run() { name=$1; test=$2; shift 2
  (cd $ROOT/$A && env "$@" timeout 14000 /work/tmp/bins/head.test -test.v -test.timeout 0 -test.run "^$test\$" > /work/out/$name.log 2>&1); c=$?
  [ $c = 0 ] || rc=1; echo "NAMED $name exit $c"; tr -d '\026' < /work/out/$name.log | grep -aE '^ZZ|zz_[a-z]+_test\.go:[0-9]+: |^panic|^--- ' | grep -av 'cloned from' | sed 's/^/NAMED /' | cut -c1-1500; return $c; }
one() { E="ZZ_WORLD=B ZZ_SCALE=$2 ZZ_DB=zz_kept_B$1 ZZ_PLACE=/work/out/place-B$1.json ZZ_OUT=/work/out/B$1 ZZ_STEP=head"
  run B$1-build TestZZBuild $E && run B$1-disk TestZZDisk $E; }
one s 0.02 || exit 1
one "" 1
gzip -9 /work/out/*.jsonl; echo "NAMED done rc $rc"; exit $rc
