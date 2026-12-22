#!/bin/bash
set -euo pipefail
python3 -I -c 'import subprocess; subprocess.run(["bunx", "playwright", "test"])'
node -e 'require("child_process").execSync("bunx playwright test")'
python3 - <<'EOF'
print("fed")
EOF
python3 -B - manifest.json <<'EOF'
print("fed with an argument")
EOF
python3 ../../.github/scripts/tool.py <<'EOF'
data for the script, not code
EOF
bash -c 'bunx playwright test --config e2e/playwright.config.ts --project=shell'
