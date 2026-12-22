#!/usr/bin/env bash
# The ported copy harness's unittest module, scripts/e2e/index-upkeep-copy/test_ported.py, on the
# Python and numpy the copy's builds Jobs run (scripts/e2e/docs/lib/index-upkeep.md): the declared
# uv (bazel/tools/defs.bzl's uv tool, first on PATH) fetches a managed Python 3.14.7 and numpy
# 2.5.5 into the test's own directory, since no Python the runner has is held to a numpy, and runs
# `python -B -m unittest -v test_ported` in that directory. It reads the network for those two
# downloads, so its target is requires-network, and external.
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
: "${TEST_TMPDIR:?run by bazel test //scripts:index_upkeep_copy_ported_test}"
export HOME="$TEST_TMPDIR/home" UV_CACHE_DIR="$TEST_TMPDIR/uv-cache" UV_PYTHON_INSTALL_DIR="$TEST_TMPDIR/uv-python"
export UV_PYTHON_PREFERENCE=only-managed UV_NO_CONFIG=1
mkdir -p "$HOME"
cd "$here/e2e/index-upkeep-copy"
exec uv run --no-project --python 3.14.7 --with numpy==2.5.5 python -B -m unittest -v test_ported
