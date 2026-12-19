#!/bin/bash
cd "$(dirname "$0")/.." || exit 1
check() {
  local name=$1 seconds=$2
  shift 2
  timeout --kill-after=10s "$seconds" "$@"
}
check "the inventory" 60 tools/inventory.sh
check "the audit" 60 bash -c 'python3 tools/audit.py "$1"' audit graph.jsonl
