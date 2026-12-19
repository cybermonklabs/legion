#!/bin/bash
scripts=$(dirname "$(readlink -f "$0")")
cd "$(dirname "$0")/.." || exit 1
PYTHONDONTWRITEBYTECODE=1 PYTHONPATH="$scripts${PYTHONPATH:+:$PYTHONPATH}" python3 <<'PY'
import wf_rules
PY
