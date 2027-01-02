#!/usr/bin/env bash
# ref23.sh main|branch: the pages of the reference from main (23) or from part 8 step 1 (22, with its live test)
cd /legion/scratch/tmp/impl || exit 2
if [ "$1" = main ]; then
  bash login-log/go8.sh 23 f4b718303a0ec373d817dfc78b3c3356a7c39043 ref17 msg-wip.txt files-ref.txt //docs/site:broker_refusals_test
  python3 -I login-log/pages.py login-log/run-23.log login-log/pages-main
else
  bash login-log/go8.sh 22 077b699fd9da4fb1fdae740208a89c4b92ee09b4 ref17 msg-wip.txt files-ref.txt "--test-arg=-test.run=^(TestTheEndCallAnswersOnlyWhenBothAreStored)$" //packages/envoy/cmd/cipherd:cipherd_test_shard_1 //docs/site:broker_refusals_test
  python3 -I login-log/pages.py login-log/run-22.log login-log/pages-branch
fi
