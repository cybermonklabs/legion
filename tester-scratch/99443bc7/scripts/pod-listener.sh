#!/usr/bin/env bash
# pod-listener.sh: main 956c17e6's real listener, then the head's.
N=$(cat /legion/scratch/tmp/infra9586-tester-current); [ -d $N/mainwt ] || git -C $N/clone worktree add -q --detach $N/mainwt 956c17e6db; bash $N/drive-listener.sh; echo "exit $?"
