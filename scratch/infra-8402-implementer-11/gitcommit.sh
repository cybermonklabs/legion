# usage: [FORCE=1] gitcommit.sh <dir> <parent sha> <message file> <branch> <path>...   builds only the trees that change, then pushes with tinypush.sh
set -euo pipefail
W=$1 P=$2 M=$3 B=$4; shift 4
export GIT_DIR=$(git -C $LEGION_WORKSPACE rev-parse --path-format=absolute --git-common-dir)
L=$(mktemp); N=$(mktemp); trap 'rm -f $L $N $L.*' EXIT
for f in "$@"; do if [ -e "$W/$f" ]; then printf '%s\n' "$f"; fi; done > $L.in
(cd "$W" && git hash-object -w --no-filters --stdin-paths < $L.in) > $L.oid
paste -d'\t' $L.oid $L.in | awk -F'\t' '{print "100644 blob " $1 "\t" $2}' > $L
for f in "$@"; do [ -e "$W/$f" ] || printf -- '- - -\t%s\n' "$f"; done >> $L
while :; do
  d=$(cut -f2 $L | awk -F/ '{n=NF-1; p=$0; sub(/\/?[^\/]*$/,"",p); print n "\t" p}' | sort -k1,1nr -k2 | head -1); n=${d%%	*}; d=${d#*	}
  awk -F'\t' -v d="$d" '{p=$2; sub(/\/?[^\/]*$/,"",p); if (p==d) print}' $L | sed "s#	${d:+$d/}#	#" > $N
  awk -F'\t' -v d="$d" '{p=$2; sub(/\/?[^\/]*$/,"",p); if (p!=d) print}' $L > $L.rest
  t=$({ git ls-tree "$P:$d" 2>/dev/null || true; } | awk -F'\t' -v n=$N 'BEGIN { while ((getline l < n) > 0) { split(l, a, "\t"); new[a[2]]=l } } { if ($2 in new) { if (new[$2] !~ /^-/) { split(new[$2],b," "); split($1,c," "); if (b[2]=="blob" && c[2]=="blob") sub(/^[0-9]+/, c[1], new[$2]); print new[$2] } delete new[$2] } else print } END { for (k in new) if (new[k] !~ /^-/) print new[k] }' | git mktree)
  if [ "$n" = 0 ]; then break; fi
  cp $L.rest $L; printf '040000 tree %s\t%s\n' $t "$d" >> $L
done
c=$(git commit-tree $t -p $P -F $M)
unset GIT_DIR
FORCE=${FORCE:-} bash $TMPDIR/tinypush.sh $c $B >&2
echo $c
