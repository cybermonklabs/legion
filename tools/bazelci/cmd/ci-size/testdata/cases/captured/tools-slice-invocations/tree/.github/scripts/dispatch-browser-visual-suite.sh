#!/usr/bin/env bash
set -euo pipefail
bun x playwright test --project=visual --project=visual-phone
