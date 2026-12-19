#!/usr/bin/env bash
set -euo pipefail
here=$(dirname "$0")
(cd "$here/testdata" && go test downloader-config_test.go)
