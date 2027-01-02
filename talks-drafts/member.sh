# member.sh <repairs commit> <agents' member>: merge the repairs on agents' member, put the resolved files of m/ over it, print the member
set -e
cd /legion/scratch/tmp/join
R=$1 A=$2 S=/legion/scratch/tmp/talks
git merge-tree --write-tree --merge-base=e97029081a2472d24ad1440abbacff52d5e2b9d2 "$A" "$R" > $S/member-merge.txt || true
grep -E '^CONFLICT' $S/member-merge.txt || echo no conflict
T=$(head -1 $S/member-merge.txt)
export GIT_INDEX_FILE=$S/m.index
rm -f $GIT_INDEX_FILE; git read-tree "$T"
put() { printf '100644 %s\t%s\n' "$(git hash-object -w "$S/m/$1")" "$2"; }
{ put merged.go packages/envoy/checks/marks/marks_test.go; put snoozes.go packages/envoy/internal/dispatch/store/snoozes_in_threads_test.go; } | git update-index --index-info
M=$(git commit-tree "$(git write-tree)" -p "$A" -p d794c8db8b3e74f79b209bdb73d2169d75255ad0 -m "feat(dispatch): one row holds a person's marks on a conversation with an agent (INFRA-10516)")
echo "$M" > $S/member.txt; echo "member $M"
