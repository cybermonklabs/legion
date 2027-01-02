# usage: fold.sh <@-|@--> <branch> <sha name> <path>...   folds the paths of @ into that commit, pushes it
set -uo pipefail
W=/legion/workspaces/cybermonklabs/legion/infra-8402.reading-words; cd $W
into=$1 branch=$2 name=$3; shift 3
again() { local n; for n in 1 2 3 4 5 6; do "$@" && return 0; echo "attempt $n failed" >&2; sleep 4; done; return 1; }
again jj -R $W squash --from @ --into $into --use-destination-message --ignore-immutable "$@" || exit 1
s=$(jj -R $W --ignore-working-copy log --no-graph -r "$into" -T commit_id); G=$(git -C $LEGION_WORKSPACE rev-parse --path-format=absolute --git-common-dir)
again git --git-dir=$G push -f origin $s:refs/heads/$branch || exit 1
echo $s > $TMPDIR/rw/$name.sha; echo "$name $s"; jj -R $W --ignore-working-copy diff --from $into --to @ --stat | tail -3
