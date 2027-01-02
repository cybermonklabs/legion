#!/usr/bin/env bash
# start-page.sh <commit of commit.sh> <log>: push that commit first. The target is the shard that holds e2e/busy-server.e2e.ts; it can move with the base.
exec "${RUNNER:?}" --ref "$1" --project "${PROJECT:?}" --browser --bazel "${SHARD:-//packages/dispatch:e2e_full_shard_1059}" --deadline 5400 --out "$2"
