#!/usr/bin/env bash
set -euo pipefail

lib=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)
# shellcheck source-path=SCRIPTDIR source=daemon-go-job-fakes.sh
. "$lib/daemon-go-job-fakes.sh"
daemon_go_fakes daemon-go-job-script-out-namespace
# shellcheck source-path=SCRIPTDIR source=daemon-go-job-out-fakes.sh
. "$lib/daemon-go-job-out-fakes.sh"
daemon_go_sweep_fixture

hold namespace unshare --user --map-root-user --pid --fork
expect 'a client in another PID namespace: it runs in one' \
  "$([ "$(<"$FAKE_CALLS/held-pid-ns")" != "$(readlink /proc/self/ns/pid)" ] && echo another || echo same)" another
aged "$running" '13 hours'
sweep beside-namespace
expect 'a running client in another PID namespace, unchanged for 13 hours: its directory stays' "$(there "$running")" kept
finish
ended
expect 'a client in another PID namespace whose Bazel query fails: it refuses' "$held_status" 2
expect 'a client in another PID namespace: it removes its directory when it ends' "$(there "$running")" removed

exit "$failed"
