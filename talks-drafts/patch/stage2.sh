#!/bin/bash
set -e
T=/legion/scratch/tmp/talks; W=/legion/workspaces/cybermonklabs/legion/infra-10516.talks
cd $W/packages/envoy
python3 -I $T/patch/leave.py
gofmt -w internal/dispatch/store/row_security_comment_acts.go internal/dispatch/store/row_security_classes.go internal/dispatch/store/row_security_materialize_test.go internal/dispatch/store/row_security_generated_functions_test.go internal/dispatch/store/key_fill_past_conversations_test.go
git diff --stat -- internal/dispatch/store
$T/run.sh leave-render ./internal/dispatch/store '^TestContentRowSecurityMigrationMatchesRegistry$' -update-content-row-security -timeout 6m
ls -la internal/dispatch/store/migrations | tail -3
python3 $T/patch/leave_tests.py
$T/run.sh leave-green ./internal/dispatch/store 'NoTableOfDismissals|PastConversations|TestContentRowSecurityMigrationMatchesRegistry|TestAFilledMessagePassesLate|TestRequiredMessageStamps|TestWhatBecameOfAHiddenComment|TestTheRowsBelowADirectPost|TheReleasedSwitch|TestTheDatabaseHoldsWhatTheGeneratorRenders|NoTableOfSnoozes|NoTableOfFollows|TestThisChangesMigrations|TestTheLists' -timeout 9m
