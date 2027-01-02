#!/usr/bin/env bash
set -u
D=$1; C=$(cat "$D/final"); E=//packages/envoy/internal/dispatch
cd /legion/workspaces/cybermonklabs/legion/infra-10507 || exit 1
"$LEGION_REMOTE_TEST" --ref "$C" --bazel $E/mergewindow:mergewindow_test --bazel $E/mergewindow:mergewindow_check_states_test --bazel $E/mergebot/mergebotgithub:mergebotgithub_test --out "$D/window.log" > "$D/window.out" 2>&1
r=$?; echo "window exit $r $(date -u +%H:%M:%SZ)"; [ $r = 0 ] || { tail -40 "$D/window.out" | cut -c1-300; exit $r; }
"$LEGION_REMOTE_TEST" --ref "$C" --bazel $E/store:store_test --out "$D/store.log" > "$D/store.out" 2>&1
r=$?; echo "store exit $r $(date -u +%H:%M:%SZ)"; tail -12 "$D/store.out" | cut -c1-300; exit $r
