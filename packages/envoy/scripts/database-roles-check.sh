#!/usr/bin/env bash
# Build once on authorized compute; run the staged native proof without Docker.
# build --mode bootstrap stages H, its bootstrap controls and C-before/C-after
# without an image. The default build --mode all still requires the immutable
# released image and all three authorized extraction files. A bootstrap-only
# manifest cannot be used by the processes subcommand.
{ set +x; } 2>/dev/null
set -uo pipefail
SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)" || exit 2
exec python3 "$SCRIPT_DIR/database-roles-check.py" "$@"
