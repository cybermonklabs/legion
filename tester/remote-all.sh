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
for tag in ${TAGS:-$FLOOR $NEWEST}; do
  export ZZ_BRIDGE_BUILD=; [ -z "${DIRECT:-}" ] && older $tag $BRIDGE && ZZ_BRIDGE_BUILD=/work/tmp/builds/$BRIDGE
  PATTERN='^TestZTMigrateUnderLoad$'; export PATTERN
  if [ -z "${ONLY_RESTARTS:-}" ]; then
  run migrate-$tag DISPATCH_PREVIOUS_BUILD=/work/tmp/builds/$tag
  run migrate-held-$tag DISPATCH_PREVIOUS_BUILD=/work/tmp/builds/$tag ZZ_HOLD=1
  run migrate-untriggered-$tag DISPATCH_PREVIOUS_BUILD=/work/tmp/builds/$tag ZZ_NOTRIGGERS=1
  fi
  PATTERN='^TestZTRegistryFacts$'
  run registry-$tag DISPATCH_PREVIOUS_BUILD=/work/tmp/builds/$tag
  run control-registry-$tag DISPATCH_PREVIOUS_BUILD=/work/tmp/builds/$tag ZZ_CONTROL=facts
  PATTERN='^TestZTReadRowInTheGoingTable$'
  run readrow-$tag DISPATCH_PREVIOUS_BUILD=/work/tmp/builds/$tag
  PATTERN='^TestZTRunningProcessesAndWindowStates$'
  run windows-$tag DISPATCH_PREVIOUS_BUILD=/work/tmp/builds/$tag
done
for tag in ${TAGS:-$FLOOR $NEWEST}; do
  PATTERN='^TestZZWritesKept$'
  run kept-$tag ZZ_ROLLBACK= DISPATCH_PREVIOUS_BUILD=/work/tmp/builds/$tag
  PATTERN='^TestZZReadToken$'
  [ -n "${ONLY_RESTARTS:-}" ] || run token-$tag DISPATCH_PREVIOUS_BUILD=/work/tmp/builds/$tag
  PATTERN='^TestZZWritesKept$'
  run control-$tag DISPATCH_PREVIOUS_BUILD=/work/tmp/builds/$tag ZZ_CONTROL=facts
done
cd "$root" && rm -f packages/envoy/cmd/dispatch/zz_*_test.go && unset PATTERN
[ -n "${ONLY_RESTARTS:-}${SKIP_TAIL:-}" ] || (
set -uo pipefail
export DISPATCH_TEST_LAZY_TEMPLATES=1
: "${BASE:?set BASE to the main side of the merge}"; base=$BASE
git fetch --quiet --filter=blob:none --unshallow origin 2>/dev/null || git fetch --quiet --filter=blob:none origin
git cat-file -e $base^{commit} || git fetch --quiet --filter=blob:none origin $base; head=$(git rev-parse HEAD); d=packages/envoy/internal/dispatch/processes; g=packages/envoy/internal/dispatch/api/tests/going
put() { printf '%s' "$ZP" | base64 -d | gunzip > $d/zz_prune_test.go; printf '%s' "$ZG" | base64 -d | gunzip > $g/zz_going_test.go; }
run() { name=$1 want=$2 pattern=$3 dir=$4; (cd packages/envoy && go test -count=1 -tags testhooks -timeout 20m -v -run "$pattern" ./$dir) > /tmp/$name.log 2>&1; rc=$?; echo "RUN-SET $name at $(git rev-parse --short=10 HEAD) exit=$rc want=$want"; grep -E '_test.go:[0-9]+:|^(=== RUN|--- |\s+--- |PASS|FAIL|ok|panic|#)|\.go:[0-9]+:[0-9]+:' /tmp/$name.log | grep -v 'cloned from' | cut -c1-420 | tail -60; }
put
run going-head 0 '^TestZTGoingRunOfAReadRow$' internal/dispatch/api/tests/going
[ -n "${SKIP_PRUNE:-}" ] || run prune-head 0 '^(TestZTAReadmission|TestAReadmissionBesideAPrune)' internal/dispatch/processes
if [ -z "${SKIP_PRUNE:-}" ]; then
python3 -I - $d/processes.go <<'PY'
import re,sys
p=sys.argv[1]; s=open(p).read()
n=re.search(r'select instance, \$(\d+)::bigint from registered',s).group(1)
cte="""		), recording as (
			insert into server_process_session_recording (instance, session_recording)
			select instance, $12::bigint from registered
			on conflict (instance) do nothing
		)
		insert into server_process_search_upkeep (instance)
		select instance from registered
		on conflict (instance) do nothing`,"""
cte=cte.replace("$12::","$"+n+"::")
assert s.count(cte)==1
s=s.replace(cte,"""		)
		select instance, $12::bigint from registered`,""".replace("$12::","$"+n+"::"))
at="	if _, err := tx.Exec(ctx, `\n\t\twith registered as (\n\t\t\tinsert into server_processes (instance, commit"
assert s.count(at)==1
s=s.replace(at,"""	for _, early := range []string{
		`insert into server_process_session_recording (instance, session_recording) values ($1, 1) on conflict (instance) do nothing`,
		`insert into server_process_search_upkeep (instance) values ($1) on conflict (instance) do nothing`,
	} {
		if _, err := tx.Exec(ctx, early, id); err != nil {
			return nil, err
		}
	}
"""+at)
open(p,'w').write(s)
PY
git diff --stat
run control-prune 1 '^(TestZTAReadmission|TestAReadmissionBesideAPrune)' internal/dispatch/processes
fi
git checkout --quiet -- $d/processes.go; rm -f $d/zz_prune_test.go $g/zz_going_test.go
w=packages/envoy/internal/dispatch/docs/moved_window_marks.go
run moved-windows-head 0 '^(TestTheMarkOfOldPosts|TestAMovedPost|TestADeleteOnEitherSideLeavesNoWindowOfThePost)' internal/dispatch/docs
python3 -I - $w <<'PY'
import sys
p=sys.argv[1]; s=open(p).read()
new="""	    and not exists (select from embeddings w where w.kind = 'comment_block' and split_part(w.id, '#', 1) = 'comment/' || c.id::text)
	    and not exists (select from embedding_queue w where w.kind = 'comment_block' and split_part(w.id, '#', 1) = 'comment/' || c.id::text)
"""
assert s.count(new)==1
open(p,'w').write(s.replace(new,"	    and not exists (select from embedding_window_states w where w.kind = 'comment_block' and w.owner_key = 'comment/' || c.id::text)\n"))
PY
git diff --stat
run control-moved-windows 1 '^TestTheMarkOfOldPostsPassesOverAPostThatHoldsItsWindows$' internal/dispatch/docs
git checkout --quiet -- $w
git checkout --quiet $base && put && rm -f $d/zz_prune_test.go
run control-going-base 1 '^TestZTGoingRunOfAReadRow$' internal/dispatch/api/tests/going
c=packages/envoy/cmd/dispatch; last=$(printf '%s\n' ${TAGS:-$NEWEST} | tail -1)
printf '%s' "$ZZ" | base64 -d | gunzip > $c/zz_kept_test.go; printf '%s' "$ZB" | base64 -d | gunzip > $c/zz_bridge_test.go; printf '%s' "$ZT" | base64 -d | gunzip > $c/zz_tester_test.go; printf '%s' "$ZC" | base64 -d | gunzip > $c/zz_cutoff_test.go
if (cd packages/envoy && go test -c -tags testhooks,twobuild,upkeepbuild -o /work/tmp/base.test ./cmd/dispatch); then
  (cd $c && ZZ_BRIDGE_BUILD= DISPATCH_PREVIOUS_BUILD=/work/tmp/builds/$last /work/tmp/base.test -test.v -test.timeout 15m -test.run '^TestZTRunningProcessesAndWindowStates$') > /tmp/cwb.log 2>&1; rc=$?
  echo "RUN-SET control-windows-base at $(git rev-parse --short=10 HEAD) beside $last exit=$rc want=1"; grep -E '_test\.go:[0-9]+:|^(--- |PASS|FAIL|panic)' /tmp/cwb.log | cut -c1-600 | head -60
else echo "RUN-SET control-windows-base did not compile"; fi
)
echo "RUN-SETS END"
