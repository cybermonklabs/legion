#!/bin/bash
set -euo pipefail
# The text runs the first variable a here-document sets, and never the second.
read -r -d '' run <<'EOF' || true
bunx playwright test --config e2e/playwright.config.ts --project=held
EOF
read -r -d '' kept <<'EOF' || true
bunx playwright test --config e2e/playwright.config.ts --project=kept
EOF
bash -c "$run"
echo "$kept"
