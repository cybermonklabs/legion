set -uo pipefail; cd packages/envoy; git rev-parse HEAD; W=/work/tmp/podjob; D=internal/roleservice
part() { echo "@@PART $1"; shift; "$@" 2>&1; echo "@@EXIT $?"; }
cp $W/zz_acts_test.go $W/zz_norecord_test.go $D/
part acts-built go test -count=1 -p 2 -run '^(TestZZAFaultAtEachCallOfTheOtherActs|TestZZALostMailboxAfterASendWithoutItsOutcome)$' -v ./$D
part acts-planted python3 $W/plant_acts.py; rm -f $D/zz_*.go; git status --short
cp $W/zz_tidy_test.go $D/
part tidy-built go test -count=1 -p 2 -run '^TestZZAFaultAtEachCallOfTheCleanUp$' -v ./$D
part tidy-planted python3 $W/plant_tidy.py; rm -f $D/zz_*.go; git status --short
cp $W/zz_allevents_test.go $D/
part allevents go test -count=1 -p 2 -run '^TestZZEveryKnownEvent' -v ./$D
rm -f $D/zz_*.go; echo "@@PART end"; git status --short
