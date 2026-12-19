#!/bin/bash
cd "$(dirname "$0")/.." || exit 1
PYTHONPATH=tools/lib${PYTHONPATH:+:$PYTHONPATH} python3 <<'PY'
import paths_mod
import unvendored_mod
PY
