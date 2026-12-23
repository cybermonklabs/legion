#!/usr/bin/env bash
set -euo pipefail
LISTENER_FENCE_HOSTED_MODE=recipient-ack-red exec bash "$(dirname -- "${BASH_SOURCE[0]}")/listener-terminal-fence.sh"
