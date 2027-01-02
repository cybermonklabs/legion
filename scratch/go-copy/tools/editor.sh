#!/usr/bin/env bash
# editor.sh <checkout> <page|headless> <in.jsonl> <out.jsonl>: what the editor reads and writes.
set -euo pipefail
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
exec bun "$here/write.ts" "$(realpath "$1")" "$2" "$(realpath "$3")" "$(realpath -m "$4")"
