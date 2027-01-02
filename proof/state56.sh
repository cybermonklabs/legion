set -u
echo "$STATE" | base64 -d | gzip -d > /tmp/state56.py; echo "$PATCH" | base64 -d | gzip -d > /tmp/kinds54.py; echo "$MODEL" | base64 -d | gzip -d > /tmp/model_test.go
S=packages/envoy/internal/dispatch/store; T='^TestEachTurnGoesInAnyOrderOfWritesAndSteps$'
cp /tmp/model_test.go $S/turn_order_test.go; python3 -I /tmp/state56.py
(cd packages/envoy && go test -c -tags testhooks -o /tmp/state.test ./internal/dispatch/store) > /tmp/build.out 2>&1 || tail -5 /tmp/build.out
git checkout -qf .; echo "=== built state $(date +%T)"
(cd $S && timeout 10m /tmp/state.test -test.v -test.run "$T" > /tmp/state.out 2>&1); echo "=== state exit $?"
for seed in 14433 5985 7235; do echo "##### seed $seed"; awk -v s="=== RUN   TestEachTurnGoesInAnyOrderOfWritesAndSteps/$seed" '$0==s{p=1;next} /^=== RUN/{p=0} p' /tmp/state.out | tail -n 62 | sed 's/^ *tick/tick/' | cut -c1-330; done
for seed in 4798 3468 9115; do echo "##### seed $seed"; awk -v s="=== RUN   TestEachTurnGoesInAnyOrderOfWritesAndSteps/$seed" '$0==s{p=1;next} /^=== RUN/{p=0} p' /tmp/state.out > /tmp/p.out; grep -m1 -E 'want' /tmp/p.out | cut -c1-300; grep -vE '^ *tick [0-9]+:  ' /tmp/p.out | cut -c1-120 | head -150; done
git fetch -q --depth 1 https://github.com/cybermonklabs/legion "$MAINC" && git checkout -qf "$MAINC" && python3 -I /tmp/kinds54.py
(cd packages/envoy && go test -c -tags testhooks -o /tmp/main.test ./internal/dispatch/store) > /tmp/build.out 2>&1 || tail -5 /tmp/build.out; git checkout -qf .
(cd $S && timeout 40m /tmp/main.test -test.v -test.timeout 39m -test.run "$T" > /tmp/main.out 2>&1); echo "##### main exit $? $(date +%T)"; grep -hE 'KIND|^panic|^--- |PLAY' /tmp/main.out | sed 's/^ *[a-z_]*_test.go:[0-9]*: //' | cut -c1-230 | head -70
echo "=== all ran $(date +%T)"
