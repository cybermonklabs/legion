#!/usr/bin/env bash
set -euo pipefail
gzip -1 <"$1" >"$TEST_UNDECLARED_OUTPUTS_DIR/loadgen.gz"
sha256sum <"$1" >"$TEST_UNDECLARED_OUTPUTS_DIR/loadgen.sha256"
