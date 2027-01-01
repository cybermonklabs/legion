#!/usr/bin/env bash
# people-replies-start.sh NAME COMMAND: one run of w-conn that the end of a turn does not stop; writes people-replies-NAME.pid and .out beside the logs
I=/legion/scratch/tmp/impl
setsid nohup bash "$I/worktest-sh.sh" "people-replies-$1" "$I/w-conn" "$2" > "$I/people-replies-$1.out" 2>&1 < /dev/null &
echo $! > "$I/people-replies-$1.pid"; echo "$1 $!"
