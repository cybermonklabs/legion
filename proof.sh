export DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" BROKER_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" GOFLAGS=-mod=readonly
cd packages/daemon || exit 1
echo "== the new row on the code before"
go test -vet=off -count=1 ./internal/daemon -run '^TestOutboxNoticeTheListenerRefusesForItselfEnds$' 2>&1 | grep -vE '^time=|^\{' | tail -25
files="catch_up_claims_test.go catch_up_copy_lock_test.go catch_up_delivery_test.go catch_up_settling_test.go closed_child_rehold_cases_test.go closed_child_rehold_repro_test.go commit_outcome_test.go goal_check_lifecycle_test.go hook_prompt_test.go kept_decision_handover_seeds_test.go kept_decision_property_test.go kept_decision_regression_seeds_test.go kept_decision_unread_handover_test.go kept_message_hour_test.go notice_exceptions_forms_test.go notice_exceptions_test.go notice_released_midway_test.go notice_routing_test.go outbox_first_publish_test.go outbox_key_store_test.go outbox_test.go owner_notice_end_test.go phase_ended_test.go podupdate_ask_test.go refusal_key_test.go retired_notice_parity_test.go servicetoken_test.go stored_notices_test.go wake_catch_up_test.go "
names=$(cd internal/daemon && grep -hoE '^func Test[A-Za-z0-9_]+\(t \*testing\.T\)' $files | sed -E 's/^func (Test[A-Za-z0-9_]+).*/\1/' | sort -u | paste -sd'|' -)
echo "== the baseline of the files that change: $(echo "$names" | tr '|' '\n' | wc -l) tests"
go test -vet=off -count=1 -timeout 1500s ./internal/daemon -run "^($names)$" 2>&1 | grep -E '^ *--- FAIL|^ok|^FAIL|^panic|build failed|cannot|undefined'
echo "== done"
