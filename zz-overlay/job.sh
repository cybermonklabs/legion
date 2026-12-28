set -uo pipefail
/work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts > /work/tmp/bun-install.log 2>&1 || true
mkdir -p /work/out /work/tmp/bins; BASE=c289f76bf52b6482e4af749e6d4de2cee5cf541a; A=packages/envoy/internal/dispatch/api; ROOT=$PWD
echo "NAMED commit $(git rev-parse HEAD) its head $(git rev-parse HEAD~1) base $BASE"
git worktree add -q /work/tmp/base $BASE || exit 1
cp $A/zz_*_test.go /work/tmp/base/$A/ && (cd /work/tmp/base && git apply $ROOT/zz-overlay/meaning.patch) || exit 1
[ -d node_modules ] && ln -s $ROOT/node_modules /work/tmp/base/node_modules 2>/dev/null
(cd packages/envoy && go test -c -o /work/tmp/bins/head.test ./internal/dispatch/api/) || exit 1
(cd /work/tmp/base/packages/envoy && go test -c -o /work/tmp/bins/base.test ./internal/dispatch/api/) || exit 1
rc=0
run() { name=$1; bin=$2; test=$3; shift 3; dir=$ROOT/$A; [ $bin = base ] && dir=/work/tmp/base/$A
  (cd $dir && env "$@" timeout 14000 /work/tmp/bins/$bin.test -test.v -test.timeout 0 -test.run "^$test\$" > /work/out/$name.log 2>&1); c=$?
  [ $c = 0 ] || rc=1; echo "NAMED $name exit $c"; tr -d '\026' < /work/out/$name.log | grep -aE '^ZZ|zz_[a-z]+_test\.go:[0-9]+: |^panic|^--- ' | grep -av 'cloned from' | sed 's/^/NAMED /' | cut -c1-520; return $c; }
world() { W=$1; S=$2; E="ZZ_WORLD=$W ZZ_SCALE=$S ZZ_DB=zz_kept_$W$3 ZZ_PLACE=/work/out/place-$W$3.json"; o=/work/out/$W$3
  run $W$3-build base TestZZBuild $E || return 1
  run $W$3-base base TestZZRead $E ZZ_STEP=base ZZ_ANSWERS=$o-base.gz
  run $W$3-migrate head TestZZMigrate $E || return 1
  run $W$3-old base TestZZRead $E ZZ_STEP=base ZZ_OTHERS=1 ZZ_ANSWERS=$o-old.gz
  run $W$3-head head TestZZRead $E ZZ_STEP=head ZZ_OTHERS=1 ZZ_ANSWERS=$o-head.gz
  python3 zz-overlay/compare.py "$W$3 merge base before the migrations, head" $o-base.gz $o-head.gz | sed 's/^/NAMED /'
  python3 zz-overlay/compare.py "$W$3 merge base, head" $o-old.gz $o-head.gz | sed 's/^/NAMED /'
  if [ $W = A ]; then run $W$3-change head TestZZChangeOneReceipt $E; run $W$3-changed head TestZZRead $E ZZ_STEP=base ZZ_ANSWERS=$o-changed.gz
    python3 zz-overlay/compare.py "$W$3 control, one receipt changed" $o-old.gz $o-changed.gz | sed 's/^/NAMED /'; fi; }
asks() { W=A; S=$1; E="ZZ_WORLD=A ZZ_SCALE=$S ZZ_DB=zz_kept_A$2 ZZ_PLACE=/work/out/place-A$2.json ZZ_ONLY=/asks/open"; o=/work/out/A$2
  run A$2-build base TestZZBuild $E && run A$2-migrate head TestZZMigrate $E || return 1
  run A$2-old base TestZZRead $E ZZ_STEP=base ZZ_OTHERS=1 ZZ_ANSWERS=$o-old.gz
  run A$2-head head TestZZRead $E ZZ_STEP=head ZZ_OTHERS=1 ZZ_ANSWERS=$o-head.gz
  python3 zz-overlay/compare.py "A$2 merge base, head: open asks alone" $o-old.gz $o-head.gz | sed 's/^/NAMED /'; }
world B 0.02 s && asks 0.02 s || exit 1
[ $rc = 0 ] || exit 1
world B 1 ""; asks 1 ""
echo "NAMED done rc $rc"; exit $rc
