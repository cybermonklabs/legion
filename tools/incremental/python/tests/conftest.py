"""Leaves the tests, and each program that they start, a short list of variables. Some of these write
their variables to files, and pytest prints both sides of a comparison that fails."""

import os

PASSED_ON = {
    *("PATH", "HOME", "LANG", "TMPDIR", "XDG_CACHE_HOME", "CARGO_TARGET_DIR"),
    *("GOCACHE", "GOMODCACHE", "GOPATH", "GOTOOLCHAIN", "INCREMENTAL_PYTHON_LIB"),
    *("LEAVE_OUT_USES", "WATCH_LIBRARY", "WATCH_STANDALONE_PYTHON"),
    *("PYTEST_VERSION", "PYTHONPATH", "PYTHONDONTWRITEBYTECODE"),
}

for name in os.environ.keys() - PASSED_ON:
    del os.environ[name]
