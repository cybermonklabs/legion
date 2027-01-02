set -uo pipefail
: "${NEWEST:?set NEWEST to the newest release}"
export DISPATCH_TEST_LAZY_TEMPLATES=1; mkdir -p /work/tmp/builds || exit 9
root=$PWD
env | cut -d= -f1 | grep -E 'TEST|DATABASE|NATS|PG' | sort | tr '\n' ' '; echo
git fetch --quiet --filter=blob:none --unshallow origin 2>/dev/null || git fetch --quiet --filter=blob:none origin
git fetch --quiet --filter=blob:none origin main 'refs/tags/legion-envoy-v65.6.0:refs/tags/legion-envoy-v65.6.0' 'refs/tags/legion-envoy-v80.1.0:refs/tags/legion-envoy-v80.1.0' "refs/tags/$NEWEST:refs/tags/$NEWEST"
git rev-parse HEAD
printf '%s' "$ZZ" | base64 -d | gunzip > packages/envoy/cmd/dispatch/zz_kept_test.go
printf '%s' "$ZB" | base64 -d | gunzip > packages/envoy/cmd/dispatch/zz_bridge_test.go
for tag in legion-envoy-v80.1.0 legion-envoy-v65.6.0; do
  bash packages/envoy/scripts/build-dispatch-build.sh --commit $tag --out /work/tmp/builds/$tag > /tmp/build-$tag.log 2>&1; rc=$?
  echo "BUILD $tag rc=$rc $(cat /work/tmp/builds/$tag/COMMIT 2>/dev/null)"; [ $rc = 0 ] || tail -30 /tmp/build-$tag.log
done
cd packages/envoy
go test -c -tags testhooks,twobuild,upkeepbuild -o /work/tmp/zz.test ./cmd/dispatch || exit 1
cd cmd/dispatch
run() { name=$1; shift; echo "=== RUN-SET $name"; env "$@" /work/tmp/zz.test -test.v -test.timeout 15m -test.run "$PATTERN" > /tmp/$name.log 2>&1; echo "RUN-SET $name exit=$?"; grep -vE '^\s*$' /tmp/$name.log | grep -E '_test\.go:[0-9]+:|^(=== RUN|--- |\s+--- |PASS|FAIL|ok|panic|SKIP)|does not exist|refused|holds no file of it|owes the index|FENCE_NOT| forms=' | grep -vE '^\s+\{"time"' | cut -c1-900 | head -150; }
B=/work/tmp/builds/legion-envoy-v80.1.0; F=/work/tmp/builds/legion-envoy-v65.6.0
PATTERN='^TestZZWritesKept$'; export PATTERN
run refused ZZ_BRIDGE_BUILD= DISPATCH_PREVIOUS_BUILD=$F
run kept ZZ_BRIDGE_BUILD=$B ZZ_ROLLBACK=1 DISPATCH_PREVIOUS_BUILD=$F
PATTERN='^TestZZReadToken$'
run token ZZ_BRIDGE_BUILD=$B DISPATCH_PREVIOUS_BUILD=$F
