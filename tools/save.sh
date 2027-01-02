set -eu
D=$1; R=$2
export GIT_INDEX_FILE=$D/save.index GIT_CONFIG_COUNT=2 GIT_CONFIG_KEY_0=pack.threads GIT_CONFIG_VALUE_0=1 GIT_CONFIG_KEY_1=pack.windowMemory GIT_CONFIG_VALUE_1=32m
rm -f "$GIT_INDEX_FILE"
cd "$D/save"
find . -type f | sed 's#^\./##' | sort | while read -r f; do printf '100644 %s\t%s\n' "$(git -C "$R" hash-object -w --no-filters "$D/save/$f")" "$f"; done | git -C "$R" update-index --add --index-info
T=$(git -C "$R" write-tree)
P=$(git -C "$R" ls-remote origin refs/heads/scratch/INFRA-10507-implementer-4 | cut -f1)
C=$(printf 'scratch: the tools and notes of the journal move and its deletion (INFRA-10507)\n\nOmp-Session: 01a2cf79-b492-77da-a492-6697e57b59c7\nLegion-Role: implementer\n' | git -C "$R" commit-tree "$T" ${P:+-p $P})
git -C "$R" push origin "$C:refs/heads/scratch/INFRA-10507-implementer-4" 2>&1 | tail -1
git -C "$R" ls-remote origin refs/heads/scratch/INFRA-10507-implementer-4
