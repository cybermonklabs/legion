set -euo pipefail
W=/legion/workspaces/cybermonklabs/legion/infra-8402.page-marks; BR=legion/INFRA-8402.page-marks; old=$(cat $TMPDIR/pm/head.sha)
jj -R $W diff --name-only
if [ "$(jj -R $W log --no-graph -r @-- -T commit_id)" = "$old" ]; then jj -R $W describe -r @- -m "$(cat $TMPDIR/pm/msg4.txt)" 2>&1 | tail -1; fi
[ "$(jj -R $W log --no-graph -r 'description(exact:"") & '"$old"'..@-' -T 'commit_id')" = "" ] || { echo "an undescribed commit is left"; exit 1; }
jj -R $W commit -m "$(cat $1)" 2>&1 | tail -1
new=$(jj -R $W log --no-graph -r @- -T commit_id); [ "$new" != "$old" ]
jj -R $W bookmark set "$BR" -r @- 2>&1 | tail -1
jj -R $W git push --remote origin --bookmark "exact:$BR" 2>&1 | tail -2
at=$(git -C /legion/repos/github.com/cybermonklabs/legion ls-remote origin refs/heads/$BR | cut -f1)
[ "$at" = "$new" ] || { echo "origin is at $at, not $new"; exit 1; }
printf %s "$new" > $TMPDIR/pm/head.sha; echo "PUSHED $new"; jj -R $W --ignore-working-copy log --no-graph -r "$old..@-" -T 'commit_id.short() ++ " " ++ description.first_line() ++ "\n"'; date -u
