set -euo pipefail
W=/legion/workspaces/cybermonklabs/legion/infra-8402.page-marks; BR=legion/INFRA-8402.page-marks; old=$(cat $TMPDIR/pm/head.sha)
[ "$(jj -R $W log --no-graph -r @- -T commit_id)" = "$old" ] || { echo "parent is not $old"; exit 1; }
jj -R $W diff --name-only
jj -R $W commit -m "$(cat $1)"
new=$(jj -R $W log --no-graph -r @- -T commit_id); [ "$new" != "$old" ]
jj -R $W bookmark set "$BR" -r @-
jj -R $W git push --remote origin --bookmark "exact:$BR"
at=$(git -C /legion/repos/github.com/cybermonklabs/legion ls-remote origin refs/heads/$BR | cut -f1)
[ "$at" = "$new" ] || { echo "origin is at $at, not $new"; exit 1; }
printf %s "$new" > $TMPDIR/pm/head.sha; echo "PUSHED $new"; date -u
