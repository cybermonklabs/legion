#!/bin/bash
# Runs the scripts that the file what names at each new commit of a branch, for a bounded time. usage: follow.sh <branch> <minutes>
root=$(git rev-parse --show-toplevel); cd "$root" || exit 1
branch=$1 until=$(( $(date +%s) + 60 * $2 )) last=
here=packages/envoy/internal/dispatch/docupload/scratch_engine
while [ "$(date +%s)" -lt "$until" ]; do
  head=$(git ls-remote https://github.com/cybermonklabs/legion "refs/heads/$branch" | cut -f1)
  if [ -n "$head" ] && [ "$head" != "$last" ]; then
    git fetch -q --depth 1 https://github.com/cybermonklabs/legion "$head" && git checkout -q -f "$head" -- packages/envoy/internal/dispatch && last=$head
    echo "==== start $head $(date -u +%T)"; for script in $(cat "$here/what"); do bash "$here/$script"; done; echo "==== end $head $(date -u +%T)"
  fi
  sleep 8
done
