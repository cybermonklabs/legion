set -u
cd /legion/workspaces/cybermonklabs/legion/infra-10516.talks/packages/envoy
export DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN"
L=/legion/scratch/tmp/talks; M=internal/dispatch/store/migrations/20270102084506_dismissed_conversations_leave_the_key_fill.up.sql
go vet -tags testhooks ./internal/dispatch/store/... && echo vet ok || exit 1
cp $M $L/before.sql
go test -tags testhooks -count=1 ./internal/dispatch/store -run '^TestContentRowSecurityMigrationMatchesRegistry$' -update-content-row-security > $L/join-render.log 2>&1; tail -3 $L/join-render.log
git status --short internal/dispatch/store/migrations; cmp $L/before.sql $M && echo "the leaving migration is unchanged"
bash $L/patch/join3.sh
$L/run.sh join-store ./internal/dispatch/store 'NoTableOf|PastConversations|PastAgentMarks|PastTheMarks|TestContentRowSecurityMigrationMatchesRegistry|TestTheDatabaseHoldsWhatTheGeneratorRenders|TestDismissedConversationsMove|TestEachWriteOf|TestALateReplyMoves|TestAgentMarksOfTwo|TestThisChangesMigrations|TestAConversationHas' -timeout 12m | grep -E '^\s+[a-z_0-9]+_test.go|FAIL|^ok|exit|panic' | cut -c1-600
