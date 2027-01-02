#!/bin/bash
# usage: onto-parts.sh <parts head>   builds the repair of entry 10 and the limit of entry 5 on that head, without a worktree, and prints the new head
P=$1; O=/legion/scratch/tmp/impl/onequeue; G=/usr/bin/git
cd /legion/scratch/tmp/merger-push.git || exit 1
export GIT_AUTHOR_NAME='legion-implementer[bot]' GIT_AUTHOR_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com'
export GIT_COMMITTER_NAME="$GIT_AUTHOR_NAME" GIT_COMMITTER_EMAIL="$GIT_AUTHOR_EMAIL"
B=38659576d845fe61c77ea7c8ac13db75cd2c5996; C1=93a2fa2021479827b68d2cb7cdbbf67a0bc24fef; C2=98d06e4c72ea8299565767ef7be051dc2c7d411f; C3=33769d0be5d345400380bbf1efab75b472b38673
on() { # merge base, commit, parent tree-ish
  $G merge-tree --write-tree --merge-base="$1" "$3" "$2" || { echo "conflict with $2" >&2; exit 1; }
}
T1=$(on $B $C1 $P) || exit 1; X=$($G commit-tree $T1 -p $P -m x)
T1=$(on $C2 $C3 $X) || exit 1; N1=$($G commit-tree $T1 -p $P -F $O/msg-told.txt)
T2=$(on $C1 $C2 $N1) || exit 1; N2=$($G commit-tree $T2 -p $N1 -F $O/msg-limit.txt)
echo $N2
