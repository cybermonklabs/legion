#!/bin/bash
cd "$(dirname "$0")/.." || exit 1
PYTHONDONTWRITEBYTECODE=1 PYTHONPATH=tools/lib:bazel${PYTHONPATH:+:$PYTHONPATH} python3 <<'PY'
import paths_mod
import patterns_mod
import vendored_mod
PY
