#!/usr/bin/env bash
set -euo pipefail

bash scripts/no-sandbox-git-reads/check.sh --runfiles
bash scripts/no-sandbox-git-reads/check.sh --runfiles --self-test
