#!/usr/bin/env bash
set -euo pipefail
root=$(cd "$(dirname "$0")/.." && pwd)
cd "$root/scripts"
exec python3 -B -c 'from proof_selection_test import main; main()' "$@"
