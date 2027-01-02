# abr-join-commit.sh <first parent> <second parent> <merged tree> <message file> <keep ref> <dir> <removed path list> <schema patch or "">
# One merge commit: the merged tree, with the files under <dir> in place, the listed paths removed, and the
# generated schemas. Two schema files in conflict come from the second parent before the patch.
cd /legion/scratch/tmp/clones/presence-write || exit 1
g=/opt/legion/bin/git; A=${1:?}; B=${2:?}; TREE=${3:?}; M=${4:?}; K=${5:?}; R=${6:?}; GONE=${7:?}; S=$8
W=$(mktemp -d /legion/scratch/tmp/abr-commit.XXXXXX); export GIT_INDEX_FILE=$W/index
export GIT_AUTHOR_NAME='legion-implementer[bot]' GIT_AUTHOR_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com'
export GIT_COMMITTER_NAME="$GIT_AUTHOR_NAME" GIT_COMMITTER_EMAIL="$GIT_AUTHOR_EMAIL"
$g read-tree "$TREE" || exit 1
V=packages/contracts/schemas/dispatch-openapi-v2/paths
[ -n "$S" ] && for f in "$V/%2Fapi%2Fv2%2Fagents.json" "$V/%2Fapi%2Fv2%2Fissues%2F%7Bkey%7D.json"; do
  O=$($g rev-parse "$B:$f") && $g update-index --add --cacheinfo "100644,$O,$f" || exit 1
done
(cd "$R" && find . -type f ! -name '*.theirs' | sed 's#^\./##' | sort) > "$W/files"
while IFS= read -r f; do O=$($g hash-object -w "$R/$f") && $g update-index --add --cacheinfo "100644,$O,$f" || exit 1; done < "$W/files"
while IFS= read -r f; do $g update-index --force-remove "$f" || exit 1; done < "$GONE"
if [ -n "$S" ]; then $g apply --cached --whitespace=nowarn "$S" || exit 1; fi
T=$($g write-tree) && C=$($g commit-tree "$T" -p "$A" -p "$B" -F "$M") || exit 1
$g update-ref "$K" "${C:?}"; rm -r "$W"; echo "commit $C at $K"
echo "files in which the commit is neither side's:"; $g diff-tree --cc --name-only --no-commit-id "$C" | cat
echo "markers left:"; $g grep -nE '^(<<<<<<< |>>>>>>> )' "$C" -- packages/envoy packages/contracts packages/envoy-client docs/site | grep -vE '\.patch:' | head
