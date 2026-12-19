#!/bin/bash
cd "$(dirname "$0")/.." || exit 1
bun -e 'import { v } from "./lib/v.ts"; console.log(v);'
PYTHONPATH=lib python3 -c 'import code_mod; print(code_mod.C)'
python3 - <<'PY'
import sys
sys.path.insert(0, "lib")
import heredoc_mod
PY
