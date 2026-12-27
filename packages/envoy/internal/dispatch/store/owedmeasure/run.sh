#!/usr/bin/env bash
cd "$(dirname "$0")/../../../.." || exit 1
OWED_READ_MEASURE=1 exec go test -count=1 -v -timeout 150m -run '^TestOwedReadMeasure$' ./internal/dispatch/store/owedmeasure/
