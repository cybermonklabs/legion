#!/usr/bin/env bash
set -euo pipefail

exec bash "$(dirname "$0")/e7/run.sh" v-engine-legacy-replacements "$@"
