#!/usr/bin/env bash
# people-lossschedule.sh: the report row of a run of 200 tokens: its test and planted fault, then the mode loss as the guide says
bad=0; export BROKER_TEST_DATABASE_URL="${BROKER_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}" DISPATCH_TEST_DATABASE_URL="${DISPATCH_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}"
go -C packages/envoy test -count=1 -v -run 'TestTheReportTakes|TestEachIntervalSchedules|TestTheReportFails|TestALossRow' ./scripts/testdata/revocation-probe/ 2>&1 | grep -E '^(---|ok|FAIL)|_test.go' | cut -c1-300; rc=${PIPESTATUS[0]}; echo "SCHEDULE_TEST_EXIT $rc"; [ $rc = 0 ] || bad=1
bash packages/envoy/scripts/airlock-mutants.sh nats-loss-report-wants-a-part-of-a-validation 2>&1 | cut -c1-500; rc=${PIPESTATUS[0]}; echo "SCHEDULE_FAULT_EXIT $rc"; [ $rc = 0 ] || bad=1
bash wipcheck/people-lossmode2.sh 200; rc=$?; echo "SCHEDULE_LOSS_EXIT $rc"; [ $rc = 0 ] || bad=1
echo "SCHEDULE_EXIT $bad"; exit $bad
