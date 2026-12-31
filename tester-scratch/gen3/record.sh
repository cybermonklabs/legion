#!/usr/bin/env bash
# record.sh: the list of cases and the four results at the join. Refuses while a token is open or the branch is elsewhere.
J=$(cd "$(dirname "$0")" && pwd); H=$(cut -d' ' -f1 $J/head); cd /legion/workspaces/cybermonklabs/legion/infra-9586
grep -l '@[A-Z0-9-]*@' $J/rec/c-*-{obs,nc}.txt && { echo "OPEN TOKENS"; exit 1; }
U=$(git --no-optional-locks -C "$LEGION_WORKSPACE" remote get-url origin); [ "$(git ls-remote -q "$U" refs/heads/legion/INFRA-9586 | cut -c1-40)" = "$H" ] || { echo "BRANCH ELSEWHERE"; exit 1; }
[ -n "${DRY:-}" ] && { echo "ready"; exit 0; }
dispatch artifact --issue INFRA-9586 --name cases-18690-${H:0:8}.md --path $J/rec/cases.md --summary "The cases of the four checks at ${H:0:8}, and which test shows which sentence" 2>&1 | head -1 | cut -c1-200
rec(){ dispatch result --issue INFRA-9586 --check $1 --verdict pass --commit $H --surface cli --run "$2" --observed-file $J/rec/$1-obs.txt --negative-control-file $J/rec/$1-nc.txt --failed 0 --skipped 0 2>&1 | head -1 | cut -c1-240; }
rec c-burst "go -C packages/envoy test -tags testhooks -race -count=1 -v -run '^(the three TestACommitOfManyEvents... tests)\$' ./internal/dispatch/outbox/ and '^TestAFastBatchBesideAnotherOpenOneDoesNotStall\$' ./internal/bus/, on the build service"
rec c-stream "go -C packages/envoy test -tags testhooks -race -count=1 -v -run '^(the 12 tests of stream_batched_test.go)\$' ./internal/bus/; bazel test --config=ci --nocache_test_results //packages/envoy/internal/bus/legacycap:legacycap_test (nats-server 2.10.29), on the build service"
rec c-import "bazel test --config=ci --nocache_test_results //packages/envoy/internal/orbitimports:orbitimports_test in a full checkout, on the build service"
rec c-order "go -C packages/envoy test -count=1 -v -run '^(every case by name)\$' per package, with the tags and -race that the list names; bazel test for the 2.10.29, containment and AWS targets; the two-build roll test; on the build service"
dispatch results --issue INFRA-9586 2>/dev/null | grep -E "#18690 at ${H:0:8}" | cut -c1-240
