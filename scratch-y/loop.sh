#!/usr/bin/env bash
# Runs docker-daemon.test.ts alternately with Z's and Y's runner, in one pod.
set -u
/work/bin/rt-npm-cache bun install --frozen-lockfile >/dev/null 2>&1 || { echo "bun install failed"; exit 3; }
root=$PWD
for i in 1 2 3 4 5 6 7 8; do
  for v in z y; do
    if [ "$v" = z ]; then cp scratch-y/z-docker-call.py scripts/e2e/lib/docker-call.py; cp scratch-y/z-docker-call.sh scripts/e2e/lib/docker-call.sh
    else cp scratch-y/docker-call.py scripts/e2e/lib/docker-call.py; cp scratch-y/docker-call.sh scripts/e2e/lib/docker-call.sh; fi
    (cd packages/pi-legion && bun test scripts/skill-scenarios/docker-daemon.test.ts 2>&1) >"$root/run.log" || true
    python3 -I -c '
import sys,re
t=open(sys.argv[1],errors="replace").read()
for l in t.splitlines():
    if "held Docker version writer" in l or "(fail)" in l or re.search(r"^ \d+ (pass|fail)", l): print(sys.argv[2], sys.argv[3], l.strip()[:200])
' "$root/run.log" "$v" "$i"
  done
done
