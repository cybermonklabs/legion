#!/usr/bin/env bash
set -u
R=$TMPDIR/remote
"$LEGION_REMOTE_TEST" ${RT_FLAGS:-} --ref "$1" --title "$4" --out "$R/$2.log" --sh "$(cat "$R/$3")" > "$R/$2.out" 2>&1; echo "$2 exit $?"
sed -n '/the test command runs on CPUs/,$p' "$R/$2.log" | grep -vE "^legion-remote-test: .*(cache|disk|usage|WARNING)" | cut -c1-300 | head -120
