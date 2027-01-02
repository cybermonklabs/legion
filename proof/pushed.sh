#!/usr/bin/env bash
# pushed.sh <file with a commit> <branch>: ends well only where origin's branch is exactly that whole commit.
c=$(cat "$1" 2>/dev/null); [[ $c =~ ^[0-9a-f]{40}$ ]] || { echo "NOT READY: $1 holds no commit"; exit 3; }
r=$(git -C /legion/workspaces/cybermonklabs/legion/infra-7364 ls-remote origin "refs/heads/$2" | cut -f1)
[[ $r == "$c" ]] || { echo "NOT READY: origin has '${r:-nothing}', want $c"; exit 3; }
echo "origin/$2 is $c"
