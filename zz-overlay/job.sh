set -uo pipefail
/work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts > /work/tmp/bun-install.log 2>&1 || true
mkdir -p /work/out /work/tmp/bins; BASE=78a26e616feb7f0aff9f751ff9d0d439f3d1329f; PREV=703fb7a176b7e2a1a437b128db81bfd16a98c1b0; A=packages/envoy/internal/dispatch/api; ROOT=$PWD
echo "NAMED commit $(git rev-parse HEAD) its head $(git rev-parse HEAD~1) base $BASE"
for one in base:$BASE prev:$PREV; do d=/work/tmp/${one%%:*}
  git worktree add -q $d ${one##*:} && cp $A/zz_*_test.go $d/$A/ && (cd $d && git apply $ROOT/zz-overlay/meaning.patch) || exit 1
  [ -d node_modules ] && ln -s $ROOT/node_modules $d/node_modules 2>/dev/null; done
(cd packages/envoy && go test -c -o /work/tmp/bins/head.test ./internal/dispatch/api/) || exit 1
for one in base prev; do (cd /work/tmp/$one/packages/envoy && go test -c -o /work/tmp/bins/$one.test ./internal/dispatch/api/) || exit 1; done
rc=0
run() { name=$1; bin=$2; test=$3; shift 3; dir=$ROOT/$A; [ $bin = head ] || dir=/work/tmp/$bin/$A
  (cd $dir && env "$@" timeout 14000 /work/tmp/bins/$bin.test -test.v -test.timeout 0 -test.run "^$test\$" > /work/out/$name.log 2>&1); c=$?
  [ $c = 0 ] || rc=1; echo "NAMED $name exit $c"; tr -d '\026' < /work/out/$name.log | grep -aE '^ZZ|zz_[a-z]+_test\.go:[0-9]+: |^panic|^--- ' | grep -av 'cloned from' | sed 's/^/NAMED /' | cut -c1-520; return $c; }
world() { W=$1; S=$2; E="ZZ_WORLD=$W ZZ_SCALE=$S ZZ_DB=zz_kept_$W$3 ZZ_PLACE=/work/out/place-$W$3.json"; o=/work/out/$W$3
  run $W$3-build base TestZZBuild $E || return 1
  run $W$3-base base TestZZRead $E ZZ_STEP=base ZZ_ANSWERS=$o-base.gz
  run $W$3-migrate head TestZZMigrate $E || return 1
  run $W$3-old base TestZZRead $E ZZ_STEP=base ZZ_OTHERS=1 ZZ_ANSWERS=$o-old.gz
  run $W$3-prev prev TestZZRead $E ZZ_STEP=prev ZZ_OTHERS=1 ZZ_ANSWERS=$o-prev.gz
  run $W$3-head head TestZZRead $E ZZ_STEP=head ZZ_OTHERS=1 ZZ_ANSWERS=$o-head.gz
  python3 zz-overlay/compare.py "$W$3 703fb7a1, head" $o-prev.gz $o-head.gz | sed 's/^/NAMED /'
  if [ $W = A ]; then for one in prev head; do run $W$3-$one-statements $one TestZZStatements $E ZZ_STEP=$one ZZ_OUT=$o; done
  else run $W$3-head-disk head TestZZDisk $E ZZ_STEP=head ZZ_OUT=$o; fi
  python3 zz-overlay/compare.py "$W$3 merge base before the migrations, head" $o-base.gz $o-head.gz | sed 's/^/NAMED /'
  python3 zz-overlay/compare.py "$W$3 merge base, head" $o-old.gz $o-head.gz | sed 's/^/NAMED /'
  if [ $W = A ]; then run $W$3-change head TestZZChangeOneReceipt $E; run $W$3-changed head TestZZRead $E ZZ_STEP=base ZZ_ANSWERS=$o-changed.gz
    python3 zz-overlay/compare.py "$W$3 control, one receipt changed" $o-old.gz $o-changed.gz | sed 's/^/NAMED /'; fi; }
world B 0.02 s || exit 1
[ $rc = 0 ] || exit 1
world B 1 ""
gzip -9 /work/out/*.jsonl 2>/dev/null
echo "NAMED done rc $rc"; exit $rc
