set -uo pipefail
: "${NEWEST:?set NEWEST to the newest release}"
export DISPATCH_TEST_LAZY_TEMPLATES=1; mkdir -p /work/tmp/builds || exit 9
git fetch --quiet --filter=blob:none --unshallow origin 2>/dev/null || git fetch --quiet --filter=blob:none origin
git fetch --quiet --filter=blob:none origin main 'refs/tags/legion-envoy-v65.6.0:refs/tags/legion-envoy-v65.6.0' "refs/tags/$NEWEST:refs/tags/$NEWEST"
git rev-parse HEAD
printf '%s' "$ZZ" | base64 -d | gunzip > packages/envoy/cmd/dispatch/zz_kept_test.go
printf '%s' "$ZT" | base64 -d | gunzip > packages/envoy/cmd/dispatch/zz_tester_test.go
printf '%s' "$ZC" | base64 -d | gunzip > packages/envoy/cmd/dispatch/zz_cutoff_test.go
build() { (cd packages/envoy && go test -c -tags testhooks,twobuild,upkeepbuild -o /work/tmp/$1 ./cmd/dispatch); }
build zz.test || exit 1
for tag in legion-envoy-v65.6.0 $NEWEST; do
  bash packages/envoy/scripts/build-dispatch-build.sh --commit $tag --out /work/tmp/builds/$tag > /tmp/build-$tag.log 2>&1; rc=$?
  echo "BUILD $tag rc=$rc $(cat /work/tmp/builds/$tag/COMMIT 2>/dev/null)"; [ $rc = 0 ] || tail -30 /tmp/build-$tag.log
done
failed=0
run() { name=$1 want=$2 binary=$3; shift 3; echo "=== RUN-SET $name"; (cd packages/envoy/cmd/dispatch && env "$@" /work/tmp/$binary -test.v -test.timeout 15m -test.run '^TestZTCutoffAndWindowStates') > /tmp/$name.log 2>&1; rc=$?; echo "RUN-SET $name exit=$rc want=$want"; [ "$rc" = "$want" ] || failed=1; grep -E '_test\.go:[0-9]+:|^(=== RUN|--- |\s+--- |PASS|FAIL|ok|panic|SKIP)|does not exist' /tmp/$name.log | grep -vE '^\s+\{"time"' | cut -c1-700 | head -60; }
for tag in legion-envoy-v65.6.0 $NEWEST; do run cutoff-$tag 0 zz.test DISPATCH_PREVIOUS_BUILD=/work/tmp/builds/$tag; done
python3 -I - packages/envoy/internal/dispatch/store/migrations/20270101033000_server_process_facts.up.sql <<'PY'
import sys
p=sys.argv[1]; s=open(p).read()
old="""update public.server_processes p set mergeable_read_since = b.read_since
  from public.server_process_mergeable_barriers b where b.instance = p.instance;
"""
assert s.count(old)==1
open(p,'w').write(s.replace(old,""))
PY
git diff --stat
build zz-control.test || exit 1
for tag in legion-envoy-v65.6.0 $NEWEST; do run control-cutoff-$tag 1 zz-control.test DISPATCH_PREVIOUS_BUILD=/work/tmp/builds/$tag; done
exit $failed
