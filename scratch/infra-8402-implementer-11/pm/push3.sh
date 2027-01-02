set -uo pipefail
W=/legion/workspaces/cybermonklabs/legion/infra-8402.page-marks; BR=legion/INFRA-8402.page-marks; old=$(cat $TMPDIR/pm/head.sha)
again() { local n; for n in 1 2 3 4 5 6; do "$@" && return 0; echo "attempt $n of $2 $3 $4 failed" >&2; sleep 4; done; return 1; }
at() { again jj -R $W log --no-graph -r "$1" -T "$2"; }
again jj -R $W diff --name-only || exit 1
d=$(at @- 'description') || exit 1
if [ -z "$d" ]; then again jj -R $W describe -r @- -m "$(cat $TMPDIR/pm/msg4.txt)" || exit 1; fi
if [ "$(at @ empty)" = false ]; then again jj -R $W describe -r @ -m "$(cat $1)" || exit 1; again jj -R $W new || exit 1; fi
[ "$(at @ empty)" = true ] || exit 1
new=$(at @- commit_id) || exit 1; [ "$new" != "$old" ] || exit 1
[ -z "$(at "$old..@-" 'if(description, "", "undescribed ")')" ] || { echo "an undescribed commit is left"; exit 1; }
again jj -R $W bookmark set "$BR" -r @- || exit 1
again jj -R $W git push --remote origin --bookmark "exact:$BR" || exit 1
got=$(git -C /legion/repos/github.com/cybermonklabs/legion ls-remote origin refs/heads/$BR | cut -f1)
[ "$got" = "$new" ] || { echo "origin is at $got, not $new"; exit 1; }
printf %s "$new" > $TMPDIR/pm/head.sha; echo "PUSHED $new"; at "$old..@-" 'commit_id.short() ++ " " ++ description.first_line() ++ "\n"'; date -u
