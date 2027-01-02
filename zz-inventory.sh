#!/usr/bin/env bash
export LEGION_BASE_SHA=14efd23aaa5bd40c2a8241d83a2e62d32d159f1a
exec bash bazel/check-inventory.sh "$@"
