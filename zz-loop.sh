set -u
cd packages/envoy
t() { o=/tmp/o-$1.txt; shift; go test -tags testhooks -count 1 -timeout 60m "$@" > $o 2>&1; echo "exit $?"; grep -E '^ *(ok|FAIL|--- FAIL|panic)' $o | cut -c1-230; echo DETAIL; awk '/^=== (RUN|CONT|NAME|PAUSE)/{next} /^ *--- FAIL/{f=14} f>0{print; f--}' $o | cut -c1-420 | head -260; }
echo "######## c"; t c -p 3 $(go list -tags testhooks ./internal/dispatch/api/...)
