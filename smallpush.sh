# smallpush.sh SOURCE COMMIT REF [BRANCH-HEAD-AT-ORIGIN] [-f]: carries COMMIT from the repository SOURCE into small.git, a clone of main without
# blobs whose leak check takes a minute, and pushes it to REF. Its own objects come over as a pack; what main or the old head has is not packed.
Q=/legion/scratch/tmp/t9024/small.git; G=$1; C=$2; R=$3; H=$4; F=$5; X=$(mktemp /legion/scratch/tmp/t9024/small.pack.XXXXXX)
git -C $Q fetch -q --no-tags --filter=blob:none origin +refs/heads/main:refs/remotes/origin/main || exit 1
NOT="^$(git -C $G rev-parse origin/main 2>/dev/null || git -C $G rev-parse refs/remotes/origin/main)"
[ -n "$H" ] && { git -C $Q fetch -q --no-tags --filter=blob:none origin $H || exit 1; NOT="$NOT ^$H"; }
printf '%s\n' $C $NOT | git -C $G pack-objects --revs --stdout -q > $X || exit 1
git -C $Q index-pack --stdin --fix-thin < $X > /dev/null || exit 1; rm -f $X
# The leak check has gitleaks run git log --remerge-diff over the pushed range, and gitleaks stops at any error output. In a clone that is
# marked partial that log asks GitHub for contents that it merges in memory, and GitHub's refusal is such output: the check then misses its own
# canary and passes nothing. So the contents of the range come from the full clone first, the mark is off while the push runs, and the
# log has to be silent. A content that lacks makes git, and so the check, fail.
python3 /legion/scratch/tmp/t9024/fillblobs.py $C || exit 1
mark() { git -C $Q config remote.origin.promisor true; git -C $Q config remote.origin.partialclonefilter blob:none; }
trap mark EXIT; git -C $Q config --unset remote.origin.promisor; git -C $Q config --unset remote.origin.partialclonefilter
E=$(git -C $Q log -p -U0 --remerge-diff --text --root --no-renames $C --not refs/remotes/origin/main 2>&1 >/dev/null) && [ -z "$E" ] || { echo "the log of the range is not silent: $E" | head -3; exit 1; }
set -o pipefail; time git -C $Q push $F origin $C:$R 2>&1 | tail -3 || { echo "PUSH FAILED $C -> $R"; exit 1; }
