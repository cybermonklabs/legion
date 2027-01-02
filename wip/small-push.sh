#!/usr/bin/env bash
# usage: small-push.sh <clone> <base on origin> <branch> <commit>... : copies the commits' new objects, and the base's
# trees on the same paths, into a repository whose history starts at the base, and pushes the last commit to the branch
set -euo pipefail
big=$1 base=$2 branch=$3; shift 3
small=$(mktemp -d /legion/scratch/tmp/small-push.XXXX)
git init -q "$small"; git -C "$small" remote add origin "$(git -C "$big" config remote.origin.url)"
copy() { git -C "$big" cat-file "$1" "$2" | git -C "$small" hash-object -w --stdin -t "$1" --literally > /dev/null; }
copy commit "$base"; copy tree "$(git -C "$big" rev-parse "$base^{tree}")"; echo "$base" > "$small/.git/shallow"
parent=$base
for commit in "$@"; do
  copy tree "$(git -C "$big" rev-parse "$commit^{tree}")"; copy commit "$commit"
  git -C "$big" diff-tree -r -t --no-renames --raw --no-abbrev "$parent" "$commit" |
    awk '{sub(/^:/,"",$1)} $1=="040000"{print "tree",$3} $2=="040000"{print "tree",$4} $2!="040000" && $4 !~ /^0+$/{print "blob",$4}' | sort -u |
    while read -r kind id; do copy "$kind" "$id"; done
  parent=$commit
done
last=${!#}
git -C "$small" push origin "$last:refs/heads/$branch"
git -C "$small" ls-remote origin "refs/heads/$branch"
