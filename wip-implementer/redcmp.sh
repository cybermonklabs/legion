#!/bin/bash
# usage: redcmp.sh <name> <label...>: the same tests alone on the join, on the train's tree and at our head
cd "$(dirname "$0")"; n=$1; shift; a=(); for l in "$@"; do a+=(--bazel "$l"); done
for s in "j 6c08521d98bd29b8be4fc613fa7a6a3a018b12f7" "t cface2437812373ad4a52f5b5cd2de761188be3e" "h $(cat heads.head)"; do set -- $s; setsid nohup ./one.sh $2 $n$1 "${a[@]}" > /dev/null 2>&1 & done
