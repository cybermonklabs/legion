#!/usr/bin/env bash
# movecopy.sh <commit file> <branch at origin that holds it>: puts the task's jj working copy on that commit.
set -u
C=/legion/workspaces/cybermonklabs/legion/infra-7364.background-callers; N=$(cat /legion/scratch/tmp/bc/$1)
date +%T; jj -R $C --ignore-working-copy git fetch --remote origin --branch "exact:\"$2\"" 2>&1 | tail -3
date +%T; jj -R $C --ignore-working-copy log --no-graph -r "@|@-" -T 'commit_id ++ " " ++ if(empty,"empty","holds edits") ++ " " ++ description.first_line() ++ "\n"'
date +%T; jj -R $C new "$N" 2>&1 | tail -5
date +%T; jj -R $C --ignore-working-copy log --no-graph -r "@-" -T 'commit_id ++ "\n"'
