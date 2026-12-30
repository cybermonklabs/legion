#!/usr/bin/env bash
set -uo pipefail
export GOMAXPROCS=8
printf 'F4_DIAL_DIAGNOSE_HEAD %s\n' "$(git rev-parse HEAD)"
mkdir -p /work/follower-evidence
bash scripts/e2e/login-dispatch-follower.sh --case wave --sessions 3000 --rounds 1 --baseline 46d9861aafd4a40639ace02ec74444978f6b0b79 --evidence-dir /work/follower-evidence/wave > /work/follower-evidence/command.log 2>&1
rc=$?
python3 - <<'PY'
import pathlib
path = pathlib.Path('/work/follower-evidence/command.log')
for line in path.read_text().splitlines():
    if line.startswith(('FOLLOWER ', '{"binding"', '--- PASS:', '--- FAIL:', 'FAIL', 'PASS', 'panic:', 'login-dispatch-follower:')):
        print(line)
PY
printf 'F4_DIAL_DIAGNOSE_EXIT %d\n' "$rc"
exit "$rc"
