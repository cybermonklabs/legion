#!/bin/bash
D=//packages/daemon/internal/daemon
"$LEGION_REMOTE_TEST" --ref "$1" --bazel $D:daemon_test_shard_82 --bazel $D:daemon_test_shard_83 --bazel $D:daemon_test_shard_91 --out "$TMPDIR/$2.log" > "$TMPDIR/$2.out" 2>&1
echo "$2 exit $? $(grep -ohE '[0-9]{8}T[0-9]{6}Z-[0-9a-f]{12}-[0-9a-f]{4}' "$TMPDIR/$2.out" | head -1)"; python3 -I $TMPDIR/bin/fails.py "$TMPDIR/$2.log" | grep '^##'; grep -hE '^//.*(PASSED|FAILED|TIMEOUT)' "$TMPDIR/$2.log" | sort -u | cut -c1-120
