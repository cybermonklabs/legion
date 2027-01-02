#!/bin/bash
"$LEGION_REMOTE_TEST" --ref "$1" --omp --cpus 8 --cpu-request 4 --mem 24Gi --work-disk 64Gi --class build-nosandbox-spot --artifacts /work/out/live --deadline 10800 --sh "$(cat $TMPDIR/bin/goalcheck.sh)" --out "$TMPDIR/$2.log" > "$TMPDIR/$2.out" 2>&1
echo "exit $?"; grep -oE "gs://[^ ,]*artifacts.tar.gz" "$TMPDIR/$2.out" | head -1; sed -n '/the test command runs on/,$p' "$TMPDIR/$2.log" | grep -v '^legion-remote-test' | cut -c1-420 | tail -60
