#!/bin/bash
cd "$(cat "$TMPDIR/rev10502/mg.dir")/packages/envoy" || exit 1
L="$TMPDIR/rev10502/mg-final.log"; : > "$L"
run() { echo "== $*" >> "$L"; DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" GOFLAGS=-mod=mod GOMAXPROCS=3 go test -p 1 -parallel 2 -vet=off -tags testhooks -count=1 -timeout 15m -v -run "$1" "${@:2}" >> "$L" 2>&1; echo "EXIT $? : ${*:2}" >> "$L"; }
run . ./internal/dispatch/statements/... ./internal/dispatch/toolspec
run '^(TestEveryTableStatesWhatItHolds|TestOnlyATableWithRowsOfItsOwnHasAStatement|TestEveryNodeTypeSaysWhatItIs|TestEveryKindOfTheViewSaysWhatItIs|TestAKindLeftInACopyOfTheTemplateFailsItsTest|TestTheReadOfTheKindsTakesEveryTableThatHasOne)$' ./internal/dispatch/store
run '^TestAWriteMarksTheAskWhereverItChangesItsCount$' ./internal/dispatch/refs
run 'Moved|SourcePlan' ./internal/dispatch/issuetree
echo "ALL RUNS ENDED" >> "$L"
