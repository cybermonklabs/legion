#!/usr/bin/env bash
# people-lostnext-times.sh: the times of the five tests that passed the 60 s cap, with this change and without it, alternately in one pod
bad=0; export BROKER_TEST_DATABASE_URL="${BROKER_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}" DISPATCH_TEST_DATABASE_URL="${DISPATCH_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}"
A=packages/envoy/internal/dispatch/api/tests; root=$PWD; out=$(mktemp -d /tmp/times.XXXXXX)
echo "TIMES_BASE $(git rev-parse HEAD^) tree $(git rev-parse 'HEAD^^{tree}')"
build() { for p in graph issues; do go -C packages/envoy test -c -race -tags testhooks -o "$out/$1.$p" "./internal/dispatch/api/tests/$p"; rc=$?; echo "TIMES_BUILD_$1_$p $rc"; [ $rc = 0 ] || bad=1; done; }
build with
git diff --name-only HEAD^ HEAD -- packages/envoy | grep '\.go$' | while read -r f; do git checkout -q HEAD^ -- "$f" || echo "TIMES_NO_BASE $f"; done
echo "TIMES_DIFF_TO_BASE $(git diff --name-only HEAD^ -- packages/envoy | grep -c '\.go$')"
build without
one() { (cd "$root/$A/$2" && "$out/$1.$2" -test.v -test.count=1 -test.timeout 15m -test.run "$3" 2>&1 | tr -d '\026' | grep -aE '^(--- |panic|FAIL)' | sed "s/^/TIME|$r|$1|/"; exit "${PIPESTATUS[0]}") || { bad=1; echo "TIMES_RED $r $1 $2"; }; }
r=0; for side in ${SIDES:-with without without with with without without with}; do r=$((r+1))
  one $side graph '^(TestEveryReadAnswersTheSameWithAndWithoutABlocksOwnValues|TestEveryReadOfBlocksWithoutTheirOwnValuesAnswersTheSameOnARestoredCopy)$'
  [ -n "${GRAPH_ONLY:-}" ] || one $side issues '^(TestACloseCountsAPassOnlyForTheWordsOfItsCheck|TestTheIssueListContinuationRefusesInTheSpecsOrder|TestThePicksSetStatementRunsThePlanForItsValuesOnEveryRun)$'
done
echo "NEXT_TIMES_EXIT $bad"; exit $bad
