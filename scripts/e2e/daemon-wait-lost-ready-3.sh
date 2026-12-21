#!/usr/bin/env bash
# The 416-minute eight-episode positive requires the issue-pod route, beyond GitHub Actions' six-hour job ceiling.
set -euo pipefail
# shellcheck source-path=SCRIPTDIR source=lib/subreaper.sh
. "$(dirname "$0")/lib/subreaper.sh"
root=$(cd "$(dirname "$0")/../.." && pwd -P)
# shellcheck source-path=SCRIPTDIR source=lib/daemon-wait-row.sh
. "$root/scripts/e2e/lib/daemon-wait-row.sh"
daemon_wait_row daemon-wait-lost-ready-3 "$@"
