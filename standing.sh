# standing.sh: join the newest main onto the pushed head as one unpushed merge commit, print conflicts and main's new lines on our names
set -u
W=/legion/workspaces/cybermonklabs/legion/infra-10519.record-code
G=$(git -C $W rev-parse --path-format=absolute --git-common-dir)
P=$(git --git-dir=$G ls-remote origin refs/heads/legion/INFRA-10519.record-code | cut -f1)
git --git-dir=$G fetch -q origin main:refs/remotes/origin/main
M=$(git --git-dir=$G rev-parse refs/remotes/origin/main)
OLD=$(cat $TMPDIR/rec/main-joined.txt)
echo "pushed $P main $M (joined before: $OLD)"
echo "-- pushed head against main:"; git --git-dir=$G merge-tree --write-tree --name-only $P $M | sed -n '2,/^$/p'
echo "-- new move maps:"; git --git-dir=$G diff --name-only --diff-filter=A $OLD $M -- tools/moves/registry | head
echo "-- commits:"; git --git-dir=$G log --format='%h %cI %s' $OLD..$M | cut -c1-140
echo "-- main's new lines on our names:"
git --git-dir=$G diff -U0 $OLD $M | grep -E '^(\+\+\+|\+)' | grep -E 'delivery_(settings|runs|run_|pull_requests|reconcile_progress|session_group|changes)|settings/delivery|pull_request_deploys|DeliverySettings|DeliveryChangeLog|issue\.deployed|linearhistory|SettingsCache|SettingsWake|production_job_names' | cut -c1-220
echo "-- files that both sides changed (main since the last join):"
BASE=$(git --git-dir=$G merge-base $P $M); comm -12 <(git --git-dir=$G diff --name-only $OLD $M | sort) <(git --git-dir=$G diff --name-only $BASE $P | sort)
echo "-- new migrations with our trigger or tables:"
git --git-dir=$G diff --name-only --diff-filter=AM $OLD $M -- '*/migrations/*' | while read -r f; do git --git-dir=$G show $M:"$f" | grep -qE 'events_row_security_stamp|delivery_|pull_request_deploys' && echo "$f"; done
cd $W
if git --git-dir=$G merge-tree --write-tree --name-only $P $M >/dev/null || [ "${PLAIN:-}" = 1 ] || [ -z "$(git --git-dir=$G diff --name-only --diff-filter=A $OLD $M -- tools/moves/registry | grep manifest.json)" ]; then
  J=$(cat $TMPDIR/rec/standing-change.txt 2>/dev/null)
  if [ -n "$J" ] && [ "$(jj log --no-graph -r "$J" -T 'if(immutable,"i","m")' 2>/dev/null)" = m ] && [ "$(cat $TMPDIR/rec/standing-base.txt)" = "$P" ]; then
    jj rebase -s "$J" -d "$P" -d "$M" 2>&1 | tail -2
  else
    jj new "$P" "$M" -m "merge main into the release without the delivery record (INFRA-10519)

Omp-Session: 01a2cfc4-bd68-7cf8-9a3a-c2d063a5049b
Legion-Role: implementer" 2>&1 | tail -2
    jj log --no-graph -r @ -T change_id > $TMPDIR/rec/standing-change.txt; echo $P > $TMPDIR/rec/standing-base.txt
    jj new 2>&1 | tail -1
  fi
  echo "-- conflicts in the join:"; jj resolve --list -r "$(cat $TMPDIR/rec/standing-change.txt)" 2>&1 | head -20
  echo $M > $TMPDIR/rec/main-joined.txt
  jj log --no-graph -r "$(cat $TMPDIR/rec/standing-change.txt)" -T 'commit_id ++ " conflict=" ++ conflict ++ "\n"'
else echo "A MOVE MAP CAME WITH A CONFLICT: use legion-carry"; fi
date -u +%T
