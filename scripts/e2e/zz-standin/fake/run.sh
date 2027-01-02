#!/bin/bash
# run.sh SCRIPT CASE [FAULT]: one case of agent-stop.sh against the stand-in
set -u
here=$(cd "$(dirname "$0")" && pwd)
export FAKE FAULT=${3:-} ISSUE=T-$$
FAKE=$(mktemp -d)
[ "$FAULT" != slow ] || export LATE=4
mkdir "$FAKE/bin"
for each in kubectl bun staging stop back order dispatch; do ln -s "$here/fake.sh" "$FAKE/bin/$each"; done
echo spec >"$FAKE/spec.md"
STAGING_RUN_TARGET=staging PATH="$FAKE/bin:$PATH" AGENT_STAGING="$FAKE/bin/staging" STAGING_RUN_STOP_COMMAND="$FAKE/bin/stop" STAGING_RUN_BACK_COMMAND="$FAKE/bin/back" \
  STAGING_RUN_DISPATCH_BIN="$FAKE/bin/dispatch" STAGING_RUN_DISPATCH_URL=http://x STAGING_RUN_BROKER_URL=http://x \
  AGENT_STAGING_NAMESPACE=n AGENT_STAGING_CONTEXT=c \
  /bin/bash "$1" --program omp --case "$2" --spec-file "$FAKE/spec.md" --run-dir "$FAKE/run" --quiet "${QUIET:-8}" --limit "${LIMIT:-10}" >"$FAKE/out" 2>&1
status=$?
echo "== $2 ${3:-} exit $status: $(sed -n '/^PASS\|^FAIL\|^UNKNOWN/p' "$FAKE/out" | tail -n 1)"
[ -z "${VERBOSE:-}" ] || { sed -n 1,60p "$FAKE/out"; sed -n 1,60p "$FAKE/log"; }
sleep 1
for pid in $(sed -n p "$FAKE/all" 2>/dev/null); do kill -KILL -- "-$pid" 2>/dev/null; done
rm -rf "$FAKE"
