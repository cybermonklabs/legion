#!/bin/bash
# the launcher, with git packing on one thread and a mirror without other runs' refs
n=${GIT_CONFIG_COUNT:-0}
export GIT_CONFIG_KEY_$n=pack.threads GIT_CONFIG_VALUE_$n=1
export GIT_CONFIG_KEY_$((n+1))=pack.deltaCacheSize GIT_CONFIG_VALUE_$((n+1))=16m
export GIT_CONFIG_COUNT=$((n+2))
export LEGION_REMOTE_TEST_MIRROR=/legion/scratch/cache/legion-remote-test-small-texts/legion.git
exec "$LEGION_REMOTE_TEST" "$@"
