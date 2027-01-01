#!/usr/bin/env bash
# people-rightslist.sh: writes the list of what each kind of login is answered on today's servers from the code of this tree, and prints it
set -uo pipefail; export GOMAXPROCS=12; cd packages/envoy; F=internal/cipher/natscallout/testdata/todays-rights.txt
cp $F /tmp/before.txt; rm -f $F
go test -tags testhooks -count=1 -run '^TestTodaysServersGiveEachKindItsAccountAndRight$' ./internal/cipher/natscallout -update-todays-rights >/tmp/r.log 2>&1; echo "RIGHTS_WRITE_EXIT $?"; tail -5 /tmp/r.log | cut -c1-300
[ -s $F ] || { echo "RIGHTS: no list was written"; exit 1; }
go test -tags testhooks -count=1 -v -run '^TestTodaysServersGiveEachKindItsAccountAndRight$' ./internal/cipher/natscallout >/tmp/r2.log 2>&1; echo "RIGHTS_READ_EXIT $?"; grep -aE '^(---|ok|FAIL)' /tmp/r2.log | head -3
echo "RIGHTS_SHA $(sha256sum <$F | cut -c1-64) lines $(wc -l <$F)"; diff /tmp/before.txt $F | sed 's/^/RIGHTS_DIFF /' | cut -c1-900; sed 's/^/RIGHTS_ROW /' $F
