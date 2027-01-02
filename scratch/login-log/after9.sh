#!/usr/bin/env bash
# after9.sh: part 4 as one commit on the repairs (login-log-9) as login-log-10, and its labels
cd /legion/scratch/tmp/impl || exit 2
until git -C w-lossj rev-parse -q --verify refs/keep/login-log-9 >/dev/null; do sleep 10; done
P=$(git -C w-lossj rev-parse refs/keep/login-log-9) bash login-log/go4.sh 10 w-log msg4.txt //packages/envoy/internal/cipher/signinlog:signinlog_test //packages/envoy/cmd/envoy-admin:envoy-admin_test //packages/envoy/internal/cipher/natscallout:natscallout_drops_test //packages/envoy/internal/cipher/natscallout:natscallout_test_shard_1 //packages/envoy/scripts:airlock_mutants_apply_test //:gazelle_test //:changelog_fragments_test
