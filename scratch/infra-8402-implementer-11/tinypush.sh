# usage: tinypush.sh <commit> <branch>   pushes one commit, whose parent origin has, from a repository that holds its own objects alone
set -euo pipefail
c=$1 b=$2; FORCE=${FORCE:-}
G=$(git -C $LEGION_WORKSPACE rev-parse --path-format=absolute --git-common-dir)
P=$(git --git-dir=$G rev-parse $c^)
T=$(mktemp -d /tmp/tp.XXXXXX); trap 'rm -rf "$T"' EXIT
git init -q --bare $T
git --git-dir=$G config --get-regexp '^(remote\.origin\.(url|pushurl)|credential\..*|url\..*|http\..*)' | while read -r k v; do git --git-dir=$T config --add "$k" "$v"; done
: > $T/list; printf '%s\n%s\n' $c $P >> $T/list
git --git-dir=$G diff-tree -r --no-commit-id --raw --no-abbrev $P $c > $T/raw
awk '$4 !~ /^0+$/ {print $4}' $T/raw >> $T/list
cut -f2 $T/raw | awk -v c=$c -v p=$P '{ d=$0; while (sub(/\/?[^\/]*$/, "", d) || 1) { if (!(d in seen)) { seen[d]=1; print c ":" d; print p ":" d } if (d == "") break } }' > $T/dirs
git --git-dir=$G cat-file --batch-check='%(objectname)' < $T/dirs | grep -E '^[0-9a-f]{40}$' >> $T/list
sort -u $T/list | git --git-dir=$G -c pack.threads=1 -c pack.window=0 pack-objects -q --stdout > $T/o.pack
git --git-dir=$T index-pack --threads=1 --stdin < $T/o.pack >/dev/null
echo $P > $T/shallow
git --git-dir=$T update-ref refs/heads/x $c
for n in 1 2 3 4 5 6 7 8; do
  git --git-dir=$T -c pack.threads=1 push ${FORCE:+-f} origin $c:refs/heads/$b > $TMPDIR/tp.$$.err 2>&1 && { echo "tiny push of $c done at try $n"; exit 0; }
  tail -12 $TMPDIR/tp.$$.err | cut -c1-300; sleep 3
done; exit 1
