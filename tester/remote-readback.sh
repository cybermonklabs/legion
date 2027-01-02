set -uo pipefail
: "${NEWEST:?set NEWEST to the newest release}"
FLOOR=${FLOOR:-legion-envoy-v65.6.0}; BRIDGE=legion-envoy-v80.1.0
older() { [ "$1" != "$2" ] && [ "$(printf '%s\n' "$1" "$2" | sort -V | head -1)" = "$1" ]; }
export DISPATCH_TEST_LAZY_TEMPLATES=1; mkdir -p /work/tmp/builds || exit 9
root=$PWD
env | cut -d= -f1 | grep -E 'TEST|DATABASE|NATS|PG' | sort | tr '\n' ' '; echo
git fetch --quiet --filter=blob:none --unshallow origin 2>/dev/null || git fetch --quiet --filter=blob:none origin
git fetch --quiet --filter=blob:none origin main "refs/tags/$FLOOR:refs/tags/$FLOOR" "refs/tags/$BRIDGE:refs/tags/$BRIDGE" "refs/tags/$NEWEST:refs/tags/$NEWEST"
git rev-parse HEAD
printf '%s' "$ZZ" | base64 -d | gunzip > packages/envoy/cmd/dispatch/zz_kept_test.go
printf '%s' "$ZB" | base64 -d | gunzip > packages/envoy/cmd/dispatch/zz_bridge_test.go
printf '%s' "$ZT" | base64 -d | gunzip > packages/envoy/cmd/dispatch/zz_tester_test.go
printf '%s' "$ZC" | base64 -d | gunzip > packages/envoy/cmd/dispatch/zz_cutoff_test.go
(cd packages/envoy && go test -c -tags testhooks,twobuild,upkeepbuild -o /work/tmp/zz.test ./cmd/dispatch) || exit 1
for tag in $([ -n "${DIRECT:-}" ] || echo $BRIDGE) ${TAGS:-$FLOOR $NEWEST}; do
  case $tag in legion-*) git fetch --quiet --filter=blob:none origin "refs/tags/$tag:refs/tags/$tag" ;; *) git cat-file -e "$tag^{commit}" || git fetch --quiet --filter=blob:none origin "$tag" ;; esac
  bash packages/envoy/scripts/build-dispatch-build.sh --commit $tag --out /work/tmp/builds/$tag > /tmp/build-$tag.log 2>&1; rc=$?
  echo "BUILD $tag rc=$rc $(cat /work/tmp/builds/$tag/COMMIT 2>/dev/null)"; [ $rc = 0 ] || { tail -30 /tmp/build-$tag.log; echo "RUN-SET none: $tag did not build"; exit 1; }
done
cd packages/envoy/cmd/dispatch
run() { name=$1; shift; echo "=== RUN-SET $name"; env "$@" /work/tmp/zz.test -test.v -test.timeout 15m -test.run "$PATTERN" > /tmp/$name.log 2>&1; echo "RUN-SET $name exit=$?"; grep -vE '^\s*$' /tmp/$name.log | grep -E '_test\.go:[0-9]+:|^(=== RUN|--- |\s+--- |PASS|FAIL|ok|panic|SKIP)|does not exist|refused|holds no file of it|owes the index|FENCE_NOT| forms=' | grep -vE '^\s+\{"time"' | cut -c1-900 | head -220; }
export ZZ_BRIDGE_BUILD= PATTERN
for tag in $TAGS; do
  PATTERN='^TestZTMigrateUnderLoad$'
  [ -n "${ONLY_KEPT:-}" ] || run migrate-$tag DISPATCH_PREVIOUS_BUILD=/work/tmp/builds/$tag
  [ -n "${ONLY_KEPT:-}${NO_HELD:-}" ] || run migrate-held-$tag DISPATCH_PREVIOUS_BUILD=/work/tmp/builds/$tag ZZ_HOLD=1
  [ -z "${NO_HELD:-}" ] || run migrate-untriggered-$tag DISPATCH_PREVIOUS_BUILD=/work/tmp/builds/$tag ZZ_NOTRIGGERS=1
  PATTERN='^TestZZWritesKept$'
  [ -n "${NO_KEPT:-}" ] || run kept-$tag ZZ_ROLLBACK= DISPATCH_PREVIOUS_BUILD=/work/tmp/builds/$tag
done
echo "RUN-SETS END"
