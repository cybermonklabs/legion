set -u
echo "$KINDS" | base64 -d | gzip -d > /tmp/kinds58.py; S=packages/envoy/internal/dispatch/store
build() { (cd packages/envoy && go test -c -tags testhooks -o /tmp/$1.test ./internal/dispatch/store) > /tmp/build.out 2>&1 || tail -8 /tmp/build.out; echo "=== built $1 $(date +%T)"; git checkout -qf .; }
python3 -I /tmp/kinds58.py; build kinds
sed -i 's/^\tif wanted \&\& !t.waiting() {$/\tif false {/' $S/turn_queue.go; git diff --stat -- $S/turn_queue.go | cat; python3 -I /tmp/kinds58.py; build no-wake
cd $S
run() { for n in $2; do (FROM=$((n * 20000)) timeout 40m /tmp/$1.test -test.v -test.timeout 39m -test.run '^TestEachTurnGoesInAnyOrderOfWritesAndSteps$' > /tmp/$1.$n.out 2>&1) & done; wait
echo "##### $1, 20,000 plays each of $2 $(date +%T)"; grep -hE 'KIND|^panic|^--- ' /tmp/$1.*.out | sed 's/^ *[a-z_]*_test.go:[0-9]*: //' | cut -c1-260; }
run no-wake 0; run kinds "0 1 2 3 4 5 6 7"
echo "=== all ran $(date +%T)"
