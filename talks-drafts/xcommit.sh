# xcommit.sh <base tree-ish> <xtree> <message file> <parents...>: commit the base with every file of xtree over it
set -e
B=$1 X=$2 M=$3; shift 3
cd /legion/scratch/tmp/join
export GIT_INDEX_FILE=/legion/scratch/tmp/talks/x.index
rm -f "$GIT_INDEX_FILE"; git read-tree "$B"
(cd "$X" && find . -type f | sed 's|^\./||') | while IFS= read -r f; do h=$(git hash-object -w --path="$f" "$X/$f"); printf '100644 %s\t%s\n' "$h" "$f"; done | git update-index --index-info
T=$(git write-tree)
P=(); for p in "$@"; do P+=(-p "$p"); done
git commit-tree "$T" "${P[@]}" -F "$M"
