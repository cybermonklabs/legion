#!/usr/bin/env bash
# usage: run8.sh <full commit of #20257's merged head>   whole servers, schema and read-only token beside v102.3.0 (previous) and the floor of that tree (v102.0.0), one job
set -uo pipefail
cd /legion/scratch/tmp/t4; H=$1; O=$PWD/head9; mkdir -p "$O"
W=$(bash kit/whole/push.sh "$H") || { echo "push failed"; exit 1; }
echo "$W" > "$O/whole.commit"; echo "scratch commit $W on $H"
T='-test.run=^(TestThePreviousReleaseServesTheSchemaOfThisTree|TestAReadOnlyPersonalTokenWritesThroughNeitherBuild|TestZZTesterARunningServerSurvivesTheJournalMigrations)$'
exec bash launch.sh "$O/servers" --ref "$W" --two-builds-previous legion-envoy-v102.3.0 --bazel //packages/envoy/cmd/dispatch:zz_tester_check_journal_test --bazel //packages/envoy/cmd/dispatch:dispatch_twobuild_previous_test --test-arg "$T" --title "INFRA-10507 check-journal tester: whole servers, schema and token beside v102.3.0 and v102.0.0, on ${H:0:12}"
