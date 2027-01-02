#!/usr/bin/env bash
# ref22.sh: the live test of the end and the pages of the reference, on part 8 step 1 (login-log-15); then the pages of both sides and their diff
cd /legion/scratch/tmp/impl || exit 2
bash login-log/go8.sh 22 077b699fd9da4fb1fdae740208a89c4b92ee09b4 ref17 msg-wip.txt files-ref.txt "--test-arg=-test.run=^(TestTheEndCallAnswersOnlyWhenBothAreStored)$" //packages/envoy/cmd/cipherd:cipherd_test_shard_1 //docs/site:broker_refusals_test
mkdir -p login-log/pages-22 && sed -n '/^PAGES-BEGIN/,/^PAGES-END/p' login-log/run-22.log | grep -v "^PAGES" | base64 -d | tar -xzf - -C login-log/pages-22 && diff -ru login-log/pages-17 login-log/pages-22 > login-log/reference.diff; wc -l login-log/reference.diff
