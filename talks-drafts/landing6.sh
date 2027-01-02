# landing6.sh: the member with the repairs of tests that come after it
set -e
cd /legion/scratch/tmp/join; S=/legion/scratch/tmp/talks; B=$(cat /legion/scratch/tmp/talks/landing5.txt)
export GIT_INDEX_FILE=$S/l6.index; rm -f $GIT_INDEX_FILE; git read-tree $B
put() { printf '100644 %s\t%s\n' "$(git hash-object -w "$S/m/$1")" "$2"; }
A=packages/envoy/internal/dispatch/api/tests
{ put conversation_reads_test.go $A/inbox/conversation_reads_test.go; put direct_messages_test.go $A/conversations/direct_messages_test.go
put access_log_test.go $A/access/access_log_test.go; put twobuild_conversation_marks_test.go packages/envoy/cmd/dispatch/twobuild_conversation_marks_test.go; } | git update-index --index-info
printf 'test(dispatch): a mark on a conversation that both builds lose, and a reply read at the same time as another, fail a test\n\nOne client marks a conversation of its own on both builds and knows what each mark leaves. The unread replies are compared by id.\n\nINFRA-10516\n\nOmp-Session: 01a2d4f8-22db-729e-ae87-f78dd9d1dcfa\nLegion-Role: implementer\n' > $S/l6.msg
git commit-tree "$(git write-tree)" -p $B -F $S/l6.msg | tee $S/landing6.txt
