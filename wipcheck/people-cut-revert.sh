#!/usr/bin/env bash
# people-cut-revert.sh BASE: after the sweep's own statement came back: the package of the ends with its planted faults, its Bazel targets, the migrations' checks against BASE, the guides' line breaks
set -uo pipefail; bad=0; E=//packages/envoy
go -C packages/envoy vet -tags testhooks ./internal/cipher/ends; rc=$?; echo "REVERT_VET_EXIT $rc"; [ $rc = 0 ] || bad=1
go -C packages/envoy test -tags testhooks -count=2 ./internal/cipher/ends ./internal/cipher/logindb 2>&1 | grep -aE '^(---|ok|FAIL)|_test\.go'; rc=${PIPESTATUS[0]}; echo "REVERT_TEST_EXIT $rc"; [ $rc = 0 ] || bad=1
bash wipcheck/why.sh $(ls packages/envoy/internal/cipher/ends/testdata/mutants | sed 's/\.patch$//'); rc=$?; echo "REVERT_FAULTS_EXIT $rc"; [ $rc = 0 ] || bad=1
. .github/scripts/ci-tools.sh; tools=$(mktemp -d); ci_tools_fetch bazel "$tools/bazel" || exit 4; chmod +x "$tools/bazel"
git cat-file -e "$1^{commit}" 2>/dev/null || git fetch -q origin "$1" || echo "the base is not here"
"$tools/bazel" --output_user_root="$TMPDIR/bazel" --host_jvm_args=-Xmx1536m test --repo_env=LEGION_BASE_SHA="$1" --jobs=8 --local_test_jobs=2 --keep_going --spawn_strategy=local --test_output=errors --test_summary=terse $E/internal/cipher/ends:all $E:edited_migrations $E:squawk_migrations $E/scripts:airlock_mutants_apply_test //scripts:bun_test_semantic_line_breaks_guides >/tmp/bt.log 2>&1; rc=$?; echo "REVERT_BAZEL_EXIT $rc"; [ $rc = 0 ] || bad=1
grep -vE '^(Loading|Analyzing|\[|INFO|Computing)' /tmp/bt.log | cut -c1-600 | tail -n 80; echo "REVERT_ALL_EXIT $bad"; exit $bad
