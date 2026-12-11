#!/usr/bin/env bash
# Git supplies path, old file/id/mode and new file/id/mode after the marker argument.
set -euo pipefail
marker=$1
shift
printf 'configured external diff: %s\n' "$1" >>"$marker"
printf 'configured external diff: %s\n' "$1"
cat -- "$2" "$5"
