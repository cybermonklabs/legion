#!/usr/bin/env bash
# start-pair.sh: the run of part 1 and the run of part 2, staged one after the other.
cd /legion/scratch/tmp; W=/legion/scratch/tmp/c/comment-list-today; B=db968c52787e514c6bf0ed13c0e7250cb712cf67
export SHARED_MIRROR=/legion/scratch/cache/legion-remote-test/legion.git LEGION_REMOTE_TEST_MIRROR=/legion/scratch/cache/legion-remote-test-CommentList/legion.git; unset CAPTURE
bash comment-list-work/remote-check-fast.sh $W $B comment-list-28 ./internal/dispatch/app . ./internal/dispatch/api/tests/conversations 'TestTheCommentList|TestAPastList|TestAPost' ./internal/dispatch/api/tests/rest 'TestEachDeclaredList|TestEachListsRequestLine' ./internal/dispatch/api/tests/issues 'OpenAPI|CheckIn' ./internal/dispatch/api/tests/routes . > comment-list-work/run28.txt 2>&1 &
sleep 45
EXTRA=/legion/scratch/tmp/comment-list-work/part2 bash comment-list-work/remote-check-fast.sh $W $B comment-list-p2-5 ./internal/dispatch/app . ./internal/dispatch/api/tests/conversations 'TestTheCommentList|TestThePastList|TestTheLargestPage' ./internal/dispatch/api/tests/rest 'TestEachDeclaredList|TestEachListsRequestLine|TestThePageCheck|TestEachCase|TestANameMay' ./internal/dispatch/api/tests/routes 'TestTheV2Document|AtACut|AsOf|Tour' > comment-list-work/run-p2-5.txt 2>&1
wait; for r in run28 run-p2-5; do echo "#### $r"; grep -a "^== \|^ *--- FAIL\|^vet\|exit\|_test.go:[0-9]*: " comment-list-work/$r.txt | grep -v 'scratch_forms\|document_members\|storetest: \|walked\|NoETag=' | cut -c1-500 | head -60; done
