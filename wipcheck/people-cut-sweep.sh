#!/usr/bin/env bash
# people-cut-sweep.sh: the sweep's test three times, its two planted faults, and the Bazel targets that failed for a reason not printed, with their whole output
set -uo pipefail; bad=0; E=//packages/envoy
go -C packages/envoy test -tags testhooks -count=3 -run '^TestTheSweep' -v ./internal/cipher/ends 2>&1 | grep -E '^(---|ok|FAIL)|_test\.go'; rc=${PIPESTATUS[0]}; echo "SWEEP_EXIT $rc"; [ $rc = 0 ] || bad=1
bash wipcheck/why.sh nats-cut-sweep-picks-for-each-row nats-cut-sweep-deletes-every-kind; rc=$?; echo "SWEEP_FAULTS_EXIT $rc"; [ $rc = 0 ] || bad=1
. .github/scripts/ci-tools.sh; tools=$(mktemp -d); ci_tools_fetch bazel "$tools/bazel" || exit 4; chmod +x "$tools/bazel"
"$tools/bazel" --output_user_root="$TMPDIR/bazel" --host_jvm_args=-Xmx1536m test --jobs=8 --local_test_jobs=2 --keep_going --spawn_strategy=local --test_output=errors --test_summary=terse $E/internal/cipher/ends:all $E/natslayout:natslayout_conforacle_test $E:edited_migrations $E:squawk_migrations //packages/envoy-client:bun_test_connections //packages/envoy-client:typecheck >/tmp/bt.log 2>&1; echo "SWEEP_BAZEL_EXIT $?"
grep -vE '^(Loading|Analyzing|\[|INFO|Computing)' /tmp/bt.log | cut -c1-600 | tail -n 160; exit $bad
