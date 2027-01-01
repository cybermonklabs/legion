#!/usr/bin/env bash
# people-cut-join6.sh PART BASE: the cut after its join with main at BASE. PART bazel: the list of refusals made anew and shown, Gazelle, the changed parts, the guides, the migrations; go: vets, the packages of both sides
set -uo pipefail; bad=0; C=./internal/cipher; E=//packages/envoy
case $1 in
go) export GOMAXPROCS=12; for tag in none testhooks; do f=(); [ $tag = none ] || f=(-tags $tag); go -C packages/envoy vet "${f[@]}" ./...; rc=$?; echo "JOIN6_VET_${tag}_EXIT $rc"; [ $rc = 0 ] || bad=1; done
  for p in "$C/closer $C/natscallout $C/api $C/ends $C/logindb $C/sessionlist $C/sessionpath $C/config $C/requests $C/exchange $C/wake $C/oauth $C/oauthwire ./internal/ciphertoken ./natslevel/... ./internal/holdrecord/... ./cmd/cipher-refgen/... ./infra/core ./infra/gcp ./infra/hubfile ./infra/cmd/envoy-infra/..." ./cmd/cipherd; do
    go -C packages/envoy test -tags testhooks -count=1 -p 3 -timeout 28m $p >/tmp/o.log 2>&1; rc=$?; grep -aE '^(ok|FAIL|panic)|--- FAIL|cannot find' /tmp/o.log | cut -c1-200; [ $rc = 0 ] || { bad=1; grep -aE '_test\.go:[0-9]+: |\.go:[0-9]+:[0-9]+: ' /tmp/o.log | grep -avE '_test\.go:[0-9]+: > ' | cut -c1-500 | tail -60; }; echo "JOIN6_TEST_EXIT $rc $p" | cut -c1-120
  done;;
bazel) r=packages/envoy/cmd/cipher-refgen/testdata/refusals.json; (cd packages/envoy && go run ./cmd/cipher-refgen --refusals ../.. >/tmp/refusals.json) || bad=1; diff -u $r /tmp/refusals.json; echo REFUSALS_BEGIN; gzip -9c /tmp/refusals.json | base64 -w 200; echo REFUSALS_END; cp /tmp/refusals.json $r
  git -c user.name=x -c user.email=x@example.com commit -q --no-verify -am 'refusals' || true; git cat-file -e "$2^{commit}" 2>/dev/null || git fetch -q origin "$2"; export JOBS=2
  sed 's/ test --build_tests_only/ test --repo_env=LEGION_BASE_SHA='"$2"' --build_tests_only/' wipcheck/people-inboxes-bazel.sh > /tmp/b.sh
  bash /tmp/b.sh --gazelle //:gazelle_test //:changelog_fragments_test //scripts:bun_test_semantic_line_breaks_guides //docs/site:all $E/scripts:all $E:edited_migrations $E:squawk_migrations $E/internal/cipher/ends:all $E/internal/cipher/logindb:all $E/internal/cipher/closer:all $E/internal/cipher/natscallout:all $E/internal/cipher/api:all $E/internal/cipher/requests:all $E/natslevel/... $E/internal/holdrecord/... $E/cmd/cipher-refgen/... $E/infra/core:all $E/infra/gcp:all $E/cmd/cipherd:all; rc=$?; echo "JOIN6_BAZEL_EXIT $rc"; [ $rc = 0 ] || bad=1
  for f in $(find -L bazel-testlogs/packages/envoy/cmd/cipherd -name test.xml); do echo "PART_TIME $(basename $(dirname $f)) $(grep -oE '<testsuites? [^>]*time="[0-9.]+"' $f | grep -oE '[0-9.]+"$' | tr -d '"' | sort -rn | head -1)"; done | sort -k3 -rn | head -20
  go -C packages/envoy test -tags testhooks -c -o /tmp/cipherd.test ./cmd/cipherd && cd packages/envoy/cmd/cipherd && export GOMAXPROCS=4; cpus=$(taskset -pc $$ | sed 's/.*: //' | python3 -I -c "
o=[]
for p in input().split(','):
    a,_,b=p.partition('-'); o+=range(int(a),int(b or a)+1)
print(','.join(map(str,o[:4])))")
  for round in 1 2 3; do for R in '^(TestRestartedProgramChangesListAfterAbsentLook|TestPresentOrRenewedFirstListBlocksAReplacement)$' '^(TestTheConnectionsOfAnEndedRightAreCutWithinTenSeconds|TestASignInThatWasJudgedBeforeTheEndIsCut|TestNothingFromAfterTheEndReachesASessionOnAServerThatIsCutOff)$'; do
    s=$SECONDS; taskset -c "$cpus" /tmp/cipherd.test -test.v -test.parallel=8 -test.timeout 10m -test.run "$R" >/tmp/part.log 2>&1; rc=$?; [ $rc = 0 ] || { bad=1; grep -aE '_test\.go:[0-9]+: ' /tmp/part.log | tail -40; }; echo "FOUR_CPUS round $round rc $rc $((SECONDS-s)) s $(grep -aE '^--- ' /tmp/part.log | tr '\n' ' ')"
  done; done;;
esac; echo "JOIN6_$1_ALL_EXIT $bad"; exit $bad
