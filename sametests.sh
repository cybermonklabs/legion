#!/bin/bash
# usage: sametests.sh <clone> <rev> : tests added to or removed from the daemon package, or moved between targets, since 813d98c1b3
cd "$1"; D=packages/daemon/internal/daemon; J=813d98c1b344daab6e18397fdfc4c94577834795
l(){ git grep -hoE '^func Test\w+\(' "$1" -- "$D/*_test.go" | sort; }
diff <(l $J) <(l "$2") | grep '^[<>]'; git diff --stat $J "$2" -- $D/test_parts.bzl $D/BUILD.bazel | cat
echo "shards: $(git grep -hoE 'shards = [0-9]+' "$2" -- $D/BUILD.bazel | head -2 | tr '\n' ' ')"
