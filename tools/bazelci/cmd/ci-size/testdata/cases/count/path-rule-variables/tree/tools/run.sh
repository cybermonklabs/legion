#!/bin/bash
check=tools/a.sh
bash "${run_script:-$check}"
"${BUN:-bun}" tools/b.ts
lit=tools/c.sh
bash "$lit"
if [ -n "${X:-}" ]; then d=tools/d.sh; else d=tools/e.sh; fi
bash "$d"
base=tools
f="$base/f.sh"
bash "$f"
here=$(dirname "$0")
bash "$here/g.sh"
SCRIPT_DIR=$(cd "$(dirname "$0")/.." && pwd)
. "$SCRIPT_DIR/tools/h.sh"
opts=(-x -y)
bash tools/i.sh "${opts[@]}"
. "$DIR/tools/j.sh"
k=./tools/k.sh
bash "$k" "${opts[@]}"
. "$dir/l.sh"
