#!/bin/bash
set -euo pipefail
# Builds the inputs a browser run reads and hands them to the command after it.
export DISPATCH_E2E_WEB_DIST=dist
exec "$@"
