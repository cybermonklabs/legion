#!/usr/bin/env bash
# wait-relaunch.sh <name> <pattern> [lines]: waits for relaunch.sh of <name> to end, then prints the matching lines.
cd /legion/scratch/tmp/edit-size.EMSQLO || exit 1
p=$(pgrep -f "relaunch.sh $1 " | sed -n 1p)
[[ -n $p ]] && /usr/bin/tail --pid="$p" -f /dev/null
grep -aE "$2" "$1.log" | cut -c1-280 | tail -n "${3:-80}"
tail -1 "$1.launcher" | cut -c1-200
