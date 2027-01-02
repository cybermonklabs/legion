#!/bin/bash
# commit_push.sh <message-file>: commits @, moves the issue bookmark and pushes it
set -euo pipefail
cd "$LEGION_WORKSPACE"
msg="$(cat "$1")

Legion-Role: implementer
Omp-Session: $PI_SESSION_ID"
jj -R . describe -m "$msg" >/dev/null 2>&1
jj -R . new >/dev/null 2>&1
jj -R . bookmark set legion/INFRA-10576 -r @- >/dev/null 2>&1
timeout 280 jj -R . git push --remote origin --bookmark legion/INFRA-10576 2>&1 | tail -3
git rev-parse legion/INFRA-10576
git ls-remote origin refs/heads/legion/INFRA-10576
