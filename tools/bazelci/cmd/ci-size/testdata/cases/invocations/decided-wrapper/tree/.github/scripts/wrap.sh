#!/bin/bash
set -euo pipefail
export DISPATCH_E2E_WRAPPED=1
exec "$@"
