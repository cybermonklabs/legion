#!/usr/bin/env bash
# The CI reading's reader self-test as a harness, which the test job's harness pool and the Bazel
# target ci_reading_test (BUILD.bazel beside it) run: `ci-reading.py --self-test` replays its cases
# against the reader's own stand-ins and exits 0 only when every case passes. One case makes a git
# repository of its own, so it needs git on the PATH beside python3; it reads no file outside this
# directory, no network and no credential. The unittest module beside it, test_reader_inventory.py,
# runs on its own (the target unittest_test, and the test job's step that runs python3 -m unittest).
#
# Usage: tools/ci-reading/ci-reading.test.sh
set -euo pipefail

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# -B writes no bytecode into this directory.
exec python3 -B "$script_dir/ci-reading.py" --self-test
