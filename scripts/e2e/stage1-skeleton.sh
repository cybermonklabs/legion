#!/usr/bin/env bash
set -euo pipefail
cd packages/daemon
go test -p 4 -parallel 4 -count=1 -race ./internal/daemon -run '^(TestACompletedPhaseTaskIsNotRepeatedOnTheSameSession|TestAComeBackWithATaskStillPendingGivesNoSecondCopy)$' -v
