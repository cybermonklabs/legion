export WHOAMI='{"login":"infra-10522-tester@example.invalid","kind":"user","event_head":"0","origins":[]}' PW_ROOT=$TMPDIR/base/packages/dispatch OUT=$TMPDIR/t2/prod/v96; mkdir -p $OUT
S=$(mktemp -d /tmp/pxXXXX); timeout ${2:-170} dispatch proxy --socket $S/s -- node $TMPDIR/t2/prod/$1; echo "exit $?"; rm -rf $S
