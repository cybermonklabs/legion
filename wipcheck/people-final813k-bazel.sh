#!/usr/bin/env bash
# people-final813k-bazel.sh BASE: after the join: Gazelle, the guides, the changelog, the scripts and every Bazel part of the packages of both sides, the migrations against BASE, the time of each part of the broker, and three rounds on four processors of the parts whose limit the join halves
set -uo pipefail; bad=0; E=//packages/envoy; c=$E/internal/cipher
. .github/scripts/ci-tools.sh; tools=$(mktemp -d); ci_tools_fetch bazel "$tools/bazel" || exit 4; chmod +x "$tools/bazel"; export PATH="$tools:$PATH"
JOBS=2 bash wipcheck/people-inboxes-bazel.sh --gazelle //:gazelle_test //:changelog_fragments_test //scripts:bun_test_semantic_line_breaks_guides //docs/site:all $E/scripts:all $E/accesswire:all $E/internal/oidc:all $E/internal/login/... $c/{api,closer,config,dispatchread,ends,enroll,exchange,helper,hold,logindb,natscallout,oauth,oauthstore,oauthwire,policy,projectaccess,proxy,requests,secrets,sessionlist,sessionpath,store,wake}:all $E/internal/cipherclient:all $E/internal/ciphertoken:all $E/internal/holdrecord/... $E/natslevel/... $E/natsgrant:all $E/natslayout/... $E/cipherclient:all $E/cmd/cipher-refgen/... $E/infra/{core,gcp,hubfile,barrierread,census}:all $E/cmd/cipherd:all; rc=$?; echo "K_BAZEL_EXIT $rc"; [ $rc = 0 ] || bad=1
for f in $(find -L bazel-testlogs/packages/envoy/cmd/cipherd -name test.xml); do echo "PART_TIME $(basename "$(dirname "$f")") $(grep -oE '<testsuites? [^>]*time="[0-9.]+"' "$f" | grep -oE '[0-9.]+"$' | tr -d '"' | sort -rn | head -1)"; done | sort -k3 -rn | head -24
bash wipcheck/people-migrations.sh "$1"; rc=$?; echo "K_MIGRATIONS_EXIT $rc"; [ $rc = 0 ] || bad=1
go -C packages/envoy test -tags testhooks -c -o /tmp/cipherd.test ./cmd/cipherd || bad=1; cd packages/envoy/cmd/cipherd; export GOMAXPROCS=4
cpus=$(taskset -pc $$ | sed 's/.*: //' | python3 -I -c "
o=[]
for p in input().split(','):
    a,_,b=p.partition('-'); o+=range(int(a),int(b or a)+1)
print(','.join(map(str,o[:4])))")
part() { # NAME PARALLEL TEST...
  local name=$1 parallel=$2; shift 2; local s=$SECONDS; taskset -c "$cpus" /tmp/cipherd.test -test.v $parallel -test.timeout 10m -test.run "^($(IFS='|'; echo "$*"))\$" >/tmp/part.log 2>&1; local rc=$?; [ $rc = 0 ] || { bad=1; grep -aE '_test\.go:[0-9]+: ' /tmp/part.log | grep -avE '_test\.go:[0-9]+: > ' | tail -40; }
  echo "FOUR_CPUS $name round $round rc $rc $((SECONDS-s)) s $(grep -aE '^--- ' /tmp/part.log | tr '\n' ' ')"
}
for round in 1 2 3; do
  part connection_cut -test.parallel=8 TestTheConnectionsOfAnEndedRightAreCutWithinTenSeconds TestASignInThatWasJudgedBeforeTheEndIsCut TestAPreApplyAnswerIsCutAcrossTheFirstLook TestNothingFromAfterTheEndReachesASessionOnAServerThatIsCutOff
  part frozen_server -test.parallel=4 TestAServerThatStandsStillKeepsTheEndOpenAndCutsOnceItGoesOn TestFrozenMoveDoesNotWaitForItsCut TestFrozenListChangeUsesExpiryWithoutAFalseProof TestFrozenLossAdmitsTheSameRequestedList
  part list_look -test.parallel=8 TestRestartedProgramChangesListAfterAbsentLook TestPresentOrRenewedFirstListBlocksAReplacement
done
echo "K_BAZEL_ALL_EXIT $bad"; exit $bad
