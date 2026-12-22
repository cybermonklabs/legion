#!/usr/bin/env bash
# Builds #7530's merge of #6960's YES head (sg5's pushed head and #6960) into b53e7697, carrying
# the resolutions of the rehearsal e77a5c78 (b53e7697 + sg5r ce2efad7, then #6960's preview
# 46b05a6b). For each path where e77a5c78 differs from git's own merge of b53e7697 and 46b05a6b
# (the conflicts and the edits beyond them), the rehearsal's version carries only where the YES
# head's version of that path equals 46b05a6b's; any other such path, and any conflict outside that
# set, is printed for hand resolution and nothing is committed.
# Usage: yes-merge.sh <yes-head> <message-file> [--push]   (--push: refs/train/check/7530-sg6)
set -uo pipefail
REPO=/legion/workspaces/cybermonklabs/legion/infra-7125
G=$(git -C $REPO rev-parse "$1^{commit}") || exit 1
C2=b53e769740f87903724cc35ad7e449fc2d14c63f
G4c=46b05a6bd6be3c4d7b0322e71234472686735a2c
R=e77a5c78f9a45d405fe8d5ad5b560cd90b70a52e
cd $REPO
blob() { git rev-parse -q --verify "$1:$2" 2>/dev/null || echo absent; }
own_c=$(git merge-tree --write-tree --name-only $C2 $G4c | head -1)
mapfile -t carried < <(git diff --name-only "$own_c" $R)
echo "rehearsal paths beyond git's own merge with 46b05a6b: ${#carried[@]}"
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
    hand+=("$p (the YES head changed it since 46b05a6b)")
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
echo "paths differing from e77a5c78 that the YES head did not change since 46b05a6b: ${extra:-none}"
[ -z "$extra" ] || exit 1
msg=$(cat "$2")
NM="$(jj -R $REPO config get user.name)"; EM="$(jj -R $REPO config get user.email)"
C=$(git -c user.name="$NM" -c user.email="$EM" commit-tree $M -p $C2 -p $G -m "$msg")
echo "commit $C (parents $C2 $G)"
if [ "${3:-}" = --push ]; then
  timeout 800 git push -f origin $C:refs/train/check/7530-sg6 2>&1 | tail -1
fi
