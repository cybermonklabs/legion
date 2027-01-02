# landing8.sh: the repair of the agents' state alone, on landing 7
set -e
cd /legion/scratch/tmp/join; S=/legion/scratch/tmp/talks; B=$(cat $S/landing7.txt); D=packages/envoy/internal/dispatch/api
export GIT_INDEX_FILE=$S/l8.index; rm -f $GIT_INDEX_FILE; git read-tree $B
{ printf '100644 %s\t%s\n' "$(git hash-object -w "$S/m/agent_states.go")" $D/inbox/agent_states.go
printf '100644 %s\t%s\n' "$(git hash-object -w "$S/m/agent_states_test.go")" $D/tests/inbox/agent_states_test.go
printf '100644 %s\t%s\n' "$(git hash-object -w "$S/m/query_plan_test.go")" $D/tests/rest/query_plan_test.go; } | git update-index --index-info
git commit-tree "$(git write-tree)" -p $B -F $S/l8.msg | tee $S/landing8.txt
git diff --stat $B "$(cat $S/landing8.txt)" | cat
