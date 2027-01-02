#!/usr/bin/env bash
# copies the working copy's proof-editor sources and tests over the scratch tree that holds node_modules
set -euo pipefail
W=/legion/workspaces/cybermonklabs/legion/infra-8402.page-marks; D=$TMPDIR/pm/base
for d in src tests; do cp -ru "$W/packages/proof-editor/$d/." "$D/packages/proof-editor/$d/"; done
