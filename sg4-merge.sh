#!/usr/bin/env bash
# Builds #7530's merge of sg4's pushed head into c7ebaf4d, carrying the resolutions of the rehearsal
# 498695aa (c7ebaf4d + sg4c e4f304d8). For each path where 498695aa differs from git's own merge of
# c7ebaf4d and e4f304d8 (the conflicts and the edits beyond them), the rehearsal's version carries
# only where the pushed head's version of that path equals e4f304d8's; any other such path, and any
# conflict outside that set, is printed for hand resolution and nothing is committed.
# Usage: sg4-merge.sh <sg4-head> [--push]   (--push pushes the commit to refs/train/check/7530-sg4)
set -uo pipefail
REPO=/legion/workspaces/cybermonklabs/legion/infra-7125
G=$(git -C $REPO rev-parse "$1^{commit}") || exit 1
C2=c7ebaf4d20f28bd5855a27dbc14e13857572e9b1
G4c=e4f304d87588735294793ca3c09e5eb5894e2209
R=498695aaa1b06b5c736a5d9434788d0bf1ef0015
cd $REPO
blob() { git rev-parse -q --verify "$1:$2" 2>/dev/null || echo absent; }
own_c=$(git merge-tree --write-tree --name-only $C2 $G4c | head -1)
mapfile -t carried < <(git diff --name-only "$own_c" $R)
echo "rehearsal paths beyond git's own merge with e4f304d8: ${#carried[@]}"
out=$(git merge-tree --write-tree --name-only $C2 $G)
T=$(echo "$out" | head -1)
mapfile -t conflicts < <(echo "$out" | sed -n '2,/^$/p' | grep .)
echo "merge-tree of $G: ${#conflicts[@]} conflicted paths"
hand=()
export GIT_INDEX_FILE=$(mktemp -d)/idx
git read-tree "$T"
for p in "${carried[@]}"; do
  if [ "$(blob $G "$p")" = "$(blob $G4c "$p")" ]; then
    b=$(blob $R "$p")
    if [ "$b" = absent ]; then git update-index --force-remove -- "$p"
    else git update-index --add --cacheinfo "$(git ls-tree $R -- "$p" | awk '{print $1}')","$b","$p"; fi
  else
    hand+=("$p (sg4 changed it since e4f304d8)")
  fi
done
for p in "${conflicts[@]}"; do
  printf '%s\n' "${carried[@]}" | grep -q -x -F -- "$p" || hand+=("$p (a new conflict)")
done
if [ ${#hand[@]} -gt 0 ]; then
  echo "hand resolution needed:"; printf '  %s\n' "${hand[@]}"; exit 2
fi
M=$(git write-tree)
markers=$(git grep -l -E '^(<<<<<<<|>>>>>>>) ' $M -- packages docs 2>/dev/null | wc -l)
echo "tree $M; conflict markers: $markers"
[ "$markers" = 0 ] || exit 1
# Outside the carried paths, the result must be git's own merge; against the rehearsal it may differ
# only where sg4 changed since e4f304d8.
extra=$(comm -23 <(git diff --name-only $M $R | sort) <(git diff --name-only $G4c $G | sort))
echo "paths differing from 498695aa that sg4 did not change since e4f304d8: ${extra:-none}"
[ -z "$extra" ] || exit 1
msg=$(sed "1s/merge sg4 [0-9a-f]*/merge sg4 ${G:0:8}/" $TMPDIR/rec/msg-sg4.txt)
NM="$(jj -R $REPO config get user.name)"; EM="$(jj -R $REPO config get user.email)"
C=$(git -c user.name="$NM" -c user.email="$EM" commit-tree $M -p $C2 -p $G -m "$msg")
echo "commit $C (parents $C2 $G)"
if [ "${2:-}" = --push ]; then
  timeout 800 git push -f origin $C:refs/train/check/7530-sg4 2>&1 | tail -1
fi
