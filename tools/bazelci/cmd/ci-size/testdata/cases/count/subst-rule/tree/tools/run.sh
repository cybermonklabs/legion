#!/bin/bash
set -euo pipefail
fixtures=$(cd "${FIXTURES:-tools/fixtures}" && ls)
echo "$fixtures"
bash tools/after.sh
