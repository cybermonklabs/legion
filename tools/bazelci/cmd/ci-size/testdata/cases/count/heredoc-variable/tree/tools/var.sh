#!/bin/bash
read -r -d '' CODE <<'PY' || true
import shared_mod
PY
PYTHONPATH=lib python3 -c "$CODE"
