#!/usr/bin/env bash
# usage: push.sh <base commit>   pushes scratch/two-build-whole-check-journal and prints its commit
set -euo pipefail
base=$1; K=/legion/scratch/tmp/t4/kit/whole; W=$(mktemp -d /legion/scratch/tmp/t4/whole.XXXX)
export GIT_DIR=/legion/repos/github.com/cybermonklabs/legion/.git GIT_INDEX_FILE=$W/index
B=packages/envoy/cmd/dispatch/BUILD.bazel; F=bazel/casecap/fragments/packages/envoy/cmd/dispatch/dispatch_twobuild_previous_test.tsv
git read-tree "$base"; git show "$base:$B" > "$W/BUILD.bazel"; git show "$base:$F" > "$W/caps.tsv"
printf '["TestZZTesterARunningServerSurvivesTheJournalMigrations"]\t1500\n' >> "$W/caps.tsv"
python3 -I - "$W/BUILD.bazel" <<'P'
import sys
p=sys.argv[1]; s=open(p).read(); a='dispatch_build_test(\n    name = "dispatch_previous_schema_test",\n'; assert s.count(a)==1
new='''dispatch_build_test(
    name = "zz_tester_check_journal_test",
    size = "medium",
    builds = {
        "DISPATCH_PREVIOUS_BUILD": "//packages/envoy/scripts:dispatch_previous_release",
        "DISPATCH_ROLLBACK_FLOOR_BUILD": "//packages/envoy/scripts:dispatch_rollback_floor_release",
    },
    case_caps = "//bazel/casecap/fragments:packages/envoy/cmd/dispatch/dispatch_twobuild_previous_test.tsv",
    data = _CURRENT_DATA,
    deadline = 1500,
    declare = _CURRENT_DECLARE,
    env = dict(_CURRENT_ENV, DISPATCH_TEST_LAZY_TEMPLATES = "1"),
    inner = ":dispatch_twobuild_inner",
    services = ["postgres_dispatch_cold_start"],
    tags = [
        "cpu:5",
        "release-comparison",
        "x86_64",
    ],
    test = "TestZZTesterARunningServerSurvivesTheJournalMigrations",
)

# keep
'''
open(p,'w').write(s.replace(a,new+a))
P
cp $K/zz_tester_check_journal_test.go "$W/t.go"
if git show "$base:packages/envoy/cmd/dispatch/twobuild_harness_test.go" | grep -q 'fixtureEnv \.\.\.string'; then sed -i '/startLaneMigrate(/s/, nil)/)/g' "$W/t.go"; fi
add() { git update-index --add --cacheinfo "100644,$(git hash-object -w "$1"),$2"; }
add "$W/BUILD.bazel" "$B"; add "$W/caps.tsv" "$F"; add "$W/t.go" packages/envoy/cmd/dispatch/zz_tester_check_journal_test.go
c=$(git commit-tree "$(git write-tree)" -p "$base" -m "test(dispatch): scratch whole-server case of INFRA-10507's tester, not for merge")
git push -f origin "$c:refs/heads/scratch/two-build-whole-check-journal" >&2
echo "$c"
