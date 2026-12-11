#!/usr/bin/env bash
set -euo pipefail
exec bash "$(dirname "$0")/lib/infra-8409-shards.sh" launcher-race
