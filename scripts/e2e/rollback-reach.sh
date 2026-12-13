#!/usr/bin/env bash
# Hosted rollback proof: unreachable-claims.sh resolves the public base, records it, then runs rollback-notices.sh.
set -euo pipefail
exec bash "$(dirname "$0")/unreachable-claims.sh" --part rollback
