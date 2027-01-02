#!/usr/bin/env bash
# chain.sh: the four runs at the final head, each client started once the one before has staged its source
cd /legion/scratch/tmp/el; N=$(cat cl/head5.txt); B=11f6c6798055d101ab95c5355c7d5caf414ee813; GEN=1798899424382966
staged() { while ! grep -q 'source bundle: staged\|runs the test\|exit [0-9]' "$1" && kill -0 "$2" 2>/dev/null; do sleep 5; done; }
./cl/remote-count.sh $N now-clean 24 $GEN > cl/now-clean.client 2>&1 & p1=$!; staged cl/now-clean.client $p1
"$LEGION_REMOTE_TEST" --ref $N --cpus 32 --mem 96Gi --bazel //packages/proof-editor:bun_test --bazel //packages/proof-editor:typecheck --bazel //packages/envoy/internal/dispatch/pmdoc/gen:check --bazel //packages/envoy/internal/dispatch/pmdoc:pmdoc_test --bazel //packages/dispatch:bun_test_web_main --bazel //packages/dispatch:route_budget_test --title "INFRA-10563 editor-lists: the tests that the lists reach" --out cl/labels-final.log --tail 40 > cl/labels-final.client 2>&1 & p2=$!; staged cl/labels-final.client $p2
"$LEGION_REMOTE_TEST" --ref $N --sh "$(cat cl/last.sh)" --cpus 8 --mem 16Gi --title "INFRA-10563 editor-lists: lint, mark-neighbours and broken conditions" --out cl/last-final.log --tail 60 > cl/last-final.client 2>&1 & p3=$!; staged cl/last-final.client $p3
./cl/remote-count.sh $B before-clean 24 $GEN > cl/before-clean.client 2>&1 & p4=$!
for p in $p1 $p2 $p3 $p4; do wait $p; echo "client $p ended $?"; done
for c in now-clean before-clean labels-final last-final; do echo "== $c"; grep -E '^legion-remote-test: exit|stored as' cl/$c.client | cut -c1-230; done
