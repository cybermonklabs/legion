# member3.sh: member 3ee11ef35cc7 with more files of m/
set -e
cd /legion/scratch/tmp/join; S=/legion/scratch/tmp/talks; D=packages/envoy/internal/dispatch
export GIT_INDEX_FILE=$S/m3.index; rm -f $GIT_INDEX_FILE; git read-tree 3ee11ef35cc7d4e45155c9a0627975f742a82163
put() { printf '100644 %s\t%s\n' "$(git hash-object -w "$S/m/$1")" "$2"; }
{ put moves.go packages/envoy/internal/dispatch/store/conversations_in_threads_test.go; put kept.go packages/envoy/internal/dispatch/store/key_fill_leaves_kept_decisions_test.go; put answered.go $D/api/tests/conversations/agent_answered_dismissal_test.go; put marksconv.go $D/marks/conversations_test.go; put store_test.go $D/store/store_test.go; } | git update-index --index-info
M=$(git commit-tree "$(git write-tree)" -p e17bcb10a88532d5c18b34716755733866d788c1 -p d794c8db8b3e74f79b209bdb73d2169d75255ad0 -m "feat(dispatch): one row holds a person's marks on a conversation with an agent (INFRA-10516)")
echo "$M" > $S/member.txt; echo "member $M"
