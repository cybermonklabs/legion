# merge.sh HEAD MAIN REF FILELIST DIR: a merge commit of MAIN into HEAD. The tree is MAIN's with the listed files as they stand in DIR
set -euo pipefail; cd /legion/scratch/tmp/impl
export GIT_AUTHOR_NAME='legion-implementer[bot]' GIT_COMMITTER_NAME='legion-implementer[bot]' GIT_AUTHOR_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com' GIT_COMMITTER_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com'
h=$1 m=$2 r=$3 l=$4 d=$5; x=$(mktemp -u "$TMPDIR/ix.XXXX"); export GIT_INDEX_FILE=$x; git -C w-lossj read-tree "$m"
while read -r f; do printf '100644 %s\t%s\n' "$(git -C w-lossj hash-object -w --path="$f" "$d/$f")" "$f"; done < "$l" | git -C w-lossj update-index --add --index-info
t=$(git -C w-lossj write-tree --missing-ok); rm -f "$x"; unset GIT_INDEX_FILE
c=$(printf "Merge main into the login component\n\nLegion-Role: implementer\nOmp-Session: 01a2b865-3517-7e94-9c3c-86325a5224dd\n" | git -C w-lossj commit-tree "$t" -p "$h" -p "$m")
git -C w-lossj update-ref "refs/keep/$r" "$c"; echo "$r $c"; git -C w-lossj diff --stat "$m" "$c" | cat
