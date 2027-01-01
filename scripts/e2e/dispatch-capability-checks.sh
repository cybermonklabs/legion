#!/usr/bin/env bash
set -eu

root=$(cd "$(dirname "$0")/../.." && pwd)

# shellcheck source-path=SCRIPTDIR source=lib/dispatch-live-test.sh
. "$root/scripts/e2e/lib/dispatch-live-test.sh"

dispatch_live_test 'dispatch capability checks' TestCapabilityChecksLive
