#!/bin/bash
set -euo pipefail
# The text runs the first file it writes from a here-document, and never the second.
cat >/tmp/run.sh <<'EOF'
bunx playwright test --config e2e/playwright.config.ts --project=written
EOF
cat >/tmp/kept.sh <<'EOF'
bunx playwright test --config e2e/playwright.config.ts --project=kept
EOF
bash /tmp/run.sh
