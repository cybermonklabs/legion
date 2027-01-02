D=$TMPDIR/ds
"$LEGION_REMOTE_TEST" --ref "$(cat $D/candidate.commit)" --out $D/quick.log --cpus 8 --mem 24Gi --class build-nosandbox-spot --keep-job --sh "$(cat $D/quick.sh)" > $D/quick.out 2>&1
echo "exit $?"; tail -5 $D/quick.out | cut -c1-300; grep -nE '^== |^--- |^ok|^FAIL|_test.go:|exit|changed files' $D/quick.log | cut -c1-420 | tail -50
