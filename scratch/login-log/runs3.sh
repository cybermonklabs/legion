#!/usr/bin/env bash
# runs3.sh red|full: part 8 step 3, the stubs (20) or the whole (21)
cd /legion/scratch/tmp/impl || exit 2
if [ "$1" = red ]; then
  n=20; bash login-log/run.sh 20 b2f705c1a4e0f44b66ca08e406061f8a82c7ca67 "--test-arg=-test.run=^(TestAnEndCountsOnlyOnceBothHalvesStand|TestTheTokenGoesToTheNamedAddressesAlone|TestNothingIsSentWithoutAToken|TestTheReportSaysWhatStandsAndWhatToDo|TestAnEndTakesItsFlags)$" //packages/envoy/internal/hubend:hubend_test //packages/envoy/cmd/envoy-admin:envoy-admin_test
else
  n=21; bash login-log/run.sh 21 b8a66f7e83f889387c654145b371adb97dfaec75 //packages/envoy/internal/hubend:hubend_test //packages/envoy/cmd/envoy-admin:envoy-admin_test //packages/envoy/internal/cipher/signinlog:signinlog_test //packages/envoy/scripts:airlock_mutants_apply_test //:gazelle_test //:changelog_fragments_test
fi
grep -hE "^//.* (PASSED|FAILED|TIMEOUT|NO STATUS)|^ERROR|\.go:[0-9]+:[0-9]+: |TEST_EXIT=" login-log/run-$n.console | sort -u | cut -c1-200
