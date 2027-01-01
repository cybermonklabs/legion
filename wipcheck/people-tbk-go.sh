#!/usr/bin/env bash
# people-tbk-go.sh: the tests of the two builds' comparison
set -uo pipefail
cd packages/envoy; go vet -tags testhooks,multiprocess ./cmd/dispatch/; echo "TBK_VET $?"
go test -tags testhooks,multiprocess ./cmd/dispatch/ -count=1 -v -run '^(TestAManifestEntryChangedByOneByteFailsTheComparisonNamingItsVersionAndRoute|TestAV2RefusalAnsweredAsAProblemReadsAsThePreviousReleasesRefusal|TestPreviousComparisonPassesOverAQueryKeyThatOnlyThisBuildServes)$' 2>&1 | grep -vE '^=== ' | cut -c1-900 | tail -60; echo "TBK_TEST ${PIPESTATUS[0]}"
