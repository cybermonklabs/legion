#!/bin/bash
set -euo pipefail
# A shell reads the first here-document and runs it; cat only prints the second.
bash <<'EOF'
bunx playwright test --config e2e/playwright.config.ts --project=fed
EOF
cat <<'EOF'
bunx playwright test --config e2e/playwright.config.ts --project=printed
EOF
