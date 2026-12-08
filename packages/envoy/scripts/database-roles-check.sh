#!/usr/bin/env bash
# Build once on authorized compute; run the staged native proof without Docker.
{ set +x; } 2>/dev/null
set -uo pipefail
SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)" || exit 2
exec python3 "$SCRIPT_DIR/database-roles-check.py" "$@"
