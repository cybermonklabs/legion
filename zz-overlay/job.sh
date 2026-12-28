set -uo pipefail
/work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts > /work/tmp/bun-install.log 2>&1 || true
mkdir -p /work/out /work/tmp/bins; BASE=c289f76bf52b6482e4af749e6d4de2cee5cf541a; A=packages/envoy/internal/dispatch/api; ROOT=$PWD
echo "NAMED commit $(git rev-parse HEAD) its head $(git rev-parse HEAD~1) base $BASE"
git worktree add -q /work/tmp/base $BASE || exit 1
cp $A/zz_*_test.go /work/tmp/base/$A/ && (cd /work/tmp/base && git apply $ROOT/zz-overlay/meaning.patch) || exit 1
[ -d node_modules ] && ln -s $ROOT/node_modules /work/tmp/base/node_modules 2>/dev/null
for w in head base; do d=$ROOT; [ $w = base ] && d=/work/tmp/base
  (cd $d/packages/envoy && go test -c -o /work/tmp/bins/$w.test ./internal/dispatch/api/) > /work/out/compile-$w.log 2>&1 || { grep -v downloading /work/out/compile-$w.log | head -30 | sed 's/^/NAMED /'; exit 1; }; done
rc=0
run() { name=$1; bin=$2; test=$3; shift 3; dir=$ROOT/$A; [ $bin = base ] && dir=/work/tmp/base/$A
  (cd $dir && env "$@" timeout 14000 /work/tmp/bins/$bin.test -test.v -test.timeout 0 -test.run "^$test\$" > /work/out/$name.log 2>&1); c=$?
  [ $c = 0 ] || rc=1; echo "NAMED $name exit $c"; tr -d '\026' < /work/out/$name.log | grep -aE '^ZZ|zz_[a-z]+_test\.go:[0-9]+: |^panic|^--- ' | grep -av 'cloned from' | sed 's/^/NAMED /' | cut -c1-900; return $c; }
one() { n=S$1; E="ZZ_WORLD=A ZZ_SCALE=$2 ZZ_DB=zz_kept_$n ZZ_PLACE=/work/out/place-$n.json ZZ_OUT=/work/out/$n"; o=/work/out/$n
  run $n-build base TestZZBuild $E && run $n-shape base TestZZSlowAskShape $E || return 1
  run $n-base base TestZZRead $E ZZ_STEP=base ZZ_OTHERS=1 ZZ_ANSWERS=$o-base.gz
  run $n-base-statements base TestZZStatements $E ZZ_STEP=base
  run $n-migrate head TestZZMigrate $E || return 1
  run $n-head head TestZZRead $E ZZ_STEP=head ZZ_OTHERS=1 ZZ_ANSWERS=$o-head.gz
  run $n-head-statements head TestZZStatements $E ZZ_STEP=head
  python3 zz-overlay/compare.py "$n merge base, head" $o-base.gz $o-head.gz | sed 's/^/NAMED /'; }
one s 0.02; [ $rc = 0 ] || exit 1
one "" 1
gzip -9 /work/out/*.jsonl; echo "NAMED done rc $rc"; exit $rc
