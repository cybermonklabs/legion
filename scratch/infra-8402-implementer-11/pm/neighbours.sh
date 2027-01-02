G=/legion/repos/github.com/cybermonklabs/legion; H=$1
git -C $G fetch -q origin main pull/22303/head:refs/tmp/pm/22303 pull/22331/head:refs/tmp/pm/22331 pull/22544/head:refs/tmp/pm/22544 --force 2>&1 | tail -3
M=$(git -C $G rev-parse origin/main); echo "main $M"
lands() { t=$(git -C $G merge-tree --write-tree $M $1 2>/dev/null) || return 1; git -C $G commit-tree $t -p $M -m first; }
L=$(lands $H) && echo "mine lands cleanly" || echo "MINE CONFLICTS WITH MAIN"
for n in 22303 22331 22544; do P=$(git -C $G rev-parse refs/tmp/pm/$n); echo "== $n $P"
  o=$(git -C $G merge-tree --write-tree --name-only $L $P 2>&1); c=$?; echo "mine first: exit $c $([ $c = 0 ] || echo "$o" | sed -n '2,/^$/p' | tr '\n' ' ')"
  if O=$(lands $P); then o=$(git -C $G merge-tree --write-tree --name-only $O $H 2>&1); c=$?; echo "theirs first: exit $c $([ $c = 0 ] || echo "$o" | sed -n '2,/^$/p' | tr '\n' ' ')"; else echo "theirs conflicts with main"; fi
  git -C $G update-ref -d refs/tmp/pm/$n
done
