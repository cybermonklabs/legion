[ -e $TMPDIR/rec/HOLD ] && { echo "held: the architect asked to wait"; exit 7; }
set -euo pipefail
sha=$1
G=$(git -C "$LEGION_WORKSPACE" rev-parse --path-format=absolute --git-common-dir)
cd /legion/workspaces/cybermonklabs/legion/infra-10519.record-code
old=$(git --git-dir=$G ls-remote origin refs/heads/legion/INFRA-10519.record-code | cut -f1)
git --git-dir=$G merge-base --is-ancestor $old $sha && echo "fast-forward of $old"
jj --ignore-working-copy log --no-graph -r "$sha" -T 'description ++ "conflict=" ++ conflict ++ "\n"'
gh pr edit 21562 --repo cybermonklabs/legion --base main
jj --ignore-working-copy bookmark set legion/INFRA-10519.record-code -r $sha
jj --ignore-working-copy git push --remote origin --bookmark exact:legion/INFRA-10519.record-code 2>&1 | tail -3
new=$(git --git-dir=$G ls-remote origin refs/heads/legion/INFRA-10519.record-code | cut -f1)
echo "origin $new"; test "$new" = "$sha"
gh pr view 21562 --repo cybermonklabs/legion --json baseRefName,headRefOid,isDraft,mergeable -q '[.baseRefName,.headRefOid,.isDraft,.mergeable]|@tsv'
