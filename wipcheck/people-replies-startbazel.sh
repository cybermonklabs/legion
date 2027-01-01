#!/usr/bin/env bash
# people-replies-startbazel.sh NAME LABEL...: worktest-bazel.sh for w-conn, detached as people-replies-start.sh does it; TREE names the tree
I=/legion/scratch/tmp/impl; n=$1; shift
setsid nohup bash "$I/worktest-bazel.sh" "people-replies-$n" "$I/w-conn" "$@" > "$I/people-replies-$n.out" 2>&1 < /dev/null &
echo $! > "$I/people-replies-$n.pid"; echo "$n $!"
