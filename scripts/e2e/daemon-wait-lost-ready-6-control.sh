#!/usr/bin/env bash
set -euo pipefail
# shellcheck source-path=SCRIPTDIR source=lib/subreaper.sh
. "$(dirname "$0")/lib/subreaper.sh"
root=$(cd "$(dirname "$0")/../.." && pwd -P)
# shellcheck source-path=SCRIPTDIR source=lib/daemon-wait-row.sh
. "$root/scripts/e2e/lib/daemon-wait-row.sh"
daemon_wait_row daemon-wait-lost-ready-6-control "$@"
