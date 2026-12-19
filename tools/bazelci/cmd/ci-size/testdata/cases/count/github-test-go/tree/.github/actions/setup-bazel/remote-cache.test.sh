#!/usr/bin/env bash
set -euo pipefail
(cd "$(dirname "$0")/testdata" && go test remote-cache_test.go)
