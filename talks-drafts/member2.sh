# member2.sh: the member with the generated texts and the files of m/
set -e
cd /legion/scratch/tmp/join; S=/legion/scratch/tmp/talks; A=${A:-e17bcb10a88532d5c18b34716755733866d788c1}
export GIT_INDEX_FILE=$S/m2.index; rm -f $GIT_INDEX_FILE; git read-tree 9ee91449d6cab0f1054dfed2b7e6ec6689d8a308
git apply --cached $S/gen1art/art/gen.patch
put() { printf '100644 %s\t%s\n' "$(git hash-object -w "$S/m/$1")" "$2"; }
{ put merged.go packages/envoy/checks/marks/marks_test.go; put snoozes.go packages/envoy/internal/dispatch/store/snoozes_in_threads_test.go; } | git update-index --index-info
M=$(git commit-tree "$(git write-tree)" -p "$A" -p d794c8db8b3e74f79b209bdb73d2169d75255ad0 -m "feat(dispatch): one row holds a person's marks on a conversation with an agent (INFRA-10516)")
echo "$M" > $S/member.txt; echo "member $M"
