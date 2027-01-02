# push-scratch.sh : put the scripts on legion/INFRA-10504.scratch-tests, on top of what stands there
set -euo pipefail
W=$LEGION_WORKSPACE R=refs/heads/legion/INFRA-10504.scratch-tests T=$TMPDIR/t10504
S=$(mktemp -d "$T/push.XXXX"); mkdir -p "$S/scratch-tests"
B=$(git -C "$W" ls-remote origin $R | cut -f1)
git -C "$W" cat-file -e "$B"
git -C "$W" show "$B:scratch-tests/README.md" >"$S/scratch-tests/README.md"
cp -r "$T/drive" "$T/mut" "$S/scratch-tests/"
cp "$T"/{run-reads2.sh,mig.sh,fn.py,move.sql} "$S/scratch-tests/"
export GIT_INDEX_FILE=$S/index
git -C "$W" read-tree "$B"
(cd "$S" && find scratch-tests -type f | sort) | while read -r f; do
  m=100644; case $f in *.sh) m=100755 ;; esac
  git -C "$W" update-index --add --cacheinfo "$m,$(git -C "$W" hash-object -w "$S/$f"),$f"
done
N=$(git -C "$W" write-tree); unset GIT_INDEX_FILE
if [ "$N" = "$(git -C "$W" rev-parse "$B^{tree}")" ]; then echo "nothing new: $B"; exit 0; fi
git -C "$W" diff --stat "$B" "$N" | tail -4
C=$(printf 'test(dispatch): more scripts for text_links and text_editions (INFRA-10504)\n\nScratch of the tester. It belongs to no pull request.\n\nLegion-Role: tester\n' | git -C "$W" commit-tree "$N" -p "$B")
git -C "$W" push origin "$C:$R" 2>&1 | tail -2 | sed -E 's#//[^@/]*@#//#'
echo "pushed $C"; echo "read back $(git -C "$W" ls-remote origin $R)"
