# landing4.sh: the member with the repairs of tests that come after it
set -e
cd /legion/scratch/tmp/join; S=/legion/scratch/tmp/talks; B=454a89983925f5c4d9266c6e8cb16d11539bab14
export GIT_INDEX_FILE=$S/l4.index; rm -f $GIT_INDEX_FILE; git read-tree $B
put() { printf '100644 %s\t%s\n' "$(git hash-object -w "$S/m/$1")" "$2"; }
I=packages/envoy/internal/dispatch/api/tests/inbox
M=packages/envoy/internal/dispatch/store/migrations/20270102112006_user_threads_login_thread_in_project
{ put marks_page_test.go $I/marks_page_test.go; put agent_states_test.go $I/agent_states_test.go
put in_project.up.sql $M.up.sql; put in_project.down.sql $M.down.sql; put store_test.go packages/envoy/internal/dispatch/store/store_test.go; } | git update-index --index-info
printf 'feat(dispatch): a page of thread marks passes over no conversation with an agent\n\nThe seeds of the marks also hold no conversation that is dismissed and unread at once.\n\nINFRA-10516\n\nOmp-Session: 01a2d4f8-22db-729e-ae87-f78dd9d1dcfa\nLegion-Role: implementer\n' > $S/l4.msg
git commit-tree "$(git write-tree)" -p $B -F $S/l4.msg | tee $S/landing4.txt
