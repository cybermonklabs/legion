cd /legion/scratch/tmp/impl/roleend/wt; S=packages/envoy-client/src/host/saved-follows.ts
run() { echo "== $1"; (cd packages/claude-envoy; bun test --timeout=60000 tests/harness-two-processes.test.ts -t "a start after envoy-agent, which saves" > ../../../log/f2-n-$1.log 2>&1); grep -E "^\(fail|^ *[0-9]+ (pass|fail)" ../log/f2-n-$1.log | sed 's/a start after envoy-agent, which saves its whole new list while another process follows a topic > //' | cut -c1-300; }
cp ../sf-good.ts $S; run whole
for m in ${MS:-read-time since-left since-owed since-row may}; do cp ../sf-good.ts $S; python3 -I ../f2mut.py $m && run $m; done
cp ../sf-good.ts $S; cmp ../sf-good.ts $S && echo restored
