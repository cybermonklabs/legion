#!/usr/bin/env bash
# rpush.sh <full sha> : pushes it to the rest branch, and refuses anything that is not a whole commit id
set -euo pipefail
[[ $1 =~ ^[0-9a-f]{40}$ ]]
git -C /legion/workspaces/cybermonklabs/legion/infra-10563.editor-reader push -q origin "$1:refs/heads/legion/INFRA-10563.editor-reader-rest"
echo "pushed $1"
