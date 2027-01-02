# landing3.sh: the member with the repairs of tests that come after it
set -e
cd /legion/scratch/tmp/join; S=/legion/scratch/tmp/talks; B=454a89983925f5c4d9266c6e8cb16d11539bab14
export GIT_INDEX_FILE=$S/l3.index; rm -f $GIT_INDEX_FILE; git read-tree $B
put() { printf '100644 %s\t%s\n' "$(git hash-object -w "$S/m/$1")" "$2"; }
I=packages/envoy/internal/dispatch/api/tests/inbox
{ put marks_page_test.go $I/marks_page_test.go; put agent_states_test.go $I/agent_states_test.go; } | git update-index --index-info
printf 'test(dispatch): the seeds of the marks hold no conversation that is dismissed and unread at once\n\nINFRA-10516\n\nOmp-Session: 01a2d4f8-22db-729e-ae87-f78dd9d1dcfa\nLegion-Role: implementer\n' > $S/l3.msg
git commit-tree "$(git write-tree)" -p $B -F $S/l3.msg | tee $S/landing3.txt
