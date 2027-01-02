#!/bin/bash
# usage: later2.sh <pushed commit> <tag> [group...]: the labels of the last branch at one commit, three Jobs at a time.
# The shards are read from nw's BUILD files. A Job that the cluster refuses, or that ran no test, is sent once more.
cd "$(dirname "$0")"; C=$1 tag=$2; shift 2
E=packages/envoy/internal/dispatch A=packages/envoy/internal/dispatch/api/tests
labels() {
  python3 -I - "$C" "$@" <<'EOF'
import re, subprocess, sys
commit = sys.argv[1]
for arg in sys.argv[2:]:
    label, _, part = arg.partition('@')
    package, name = label.split(':')
    text = subprocess.run(['git', '-C', 'neworders', 'show', f'{commit}:{package}/BUILD.bazel'], check=True, capture_output=True, text=True).stdout
    rules = [r for r in re.findall(r'^\w+\(\n.*?^\)', text, re.S | re.M) if re.search(rf'name = "{name}"', r)]
    shards = re.search(r'shards = (\d+)', rules[0]) if rules else None
    count = int(shards.group(1)) if shards else 1
    if count == 1:
        print(f'//{label}')
        continue
    numbers = list(range(1, count + 1))
    if part:
        at, of = map(int, part.split('/'))
        numbers = numbers[at - 1::of]
    print('\n'.join(f'//{label}_shard_{n}' for n in numbers))
EOF
}
declare -A G=(
  [1]="$A/delivery:delivery_test $A/projects:projects_test $A/dependencies:dependencies_test"
  [2]="$A/issuestate:issuestate_test $A/closes:closes_test"
  [3]="$A/legion:legion_test"
  [4]="$A/rest:rest_test $E/deliveryrank:deliveryrank_test $E/deliveryrank/integration:integration_test $E/events:events_test"
  [5]="$E/outbox:outbox_test $E/outbox:outbox_alone_test packages/envoy/cmd/dispatch:dispatch_multiprocess_test packages/daemon/internal/intake:intake_test"
  [7]="$E/docs:docs_test@1/3"
  [8]="$E/docs:docs_test@2/3"
  [11]="$E/docs:docs_test@3/3"
  [9]="$E/docs:docs_norace_test $E/refs:refs_test $E/asks:asks_test $E/asks:asks_answer_test $E/versions:versions_test $A/asks:asks_test"
  [12]="$A/documents:documents_test $A/checks:checks_test"
  [10]="$A/issues:issues_test $A/writes:writes_test $E/api/issues/issuekit:issuekit_test $E/api/issues:issues_test $E/treelocks:treelocks_test $E/boardrank:boardrank_test"
  [13]="$A/routes:routes_test $A/requests:requests_test"
  [18]="$A/sight:sight_test $A/roundtrips:roundtrips_test $A/workflow:workflow_test"
  [14]="$E/store:store_test@1/3 $E/store:store_one_source_test $E/store:store_table_classes_test"
  [15]="$E/store:store_test@2/3 $E/store:store_reads_rest_on_test"
  [16]="$E/store:store_test@3/3"
  [17]="$E/store/storetest:storetest_test"
)
one() {
  local i=$1 f=rt-later-$tag-$1 run=./rt.sh l
  if [ "$i" = 6 ]; then run=./rtplain.sh; l="//scripts:delivery_rank_admission_test //scripts:delivery_rank_cross_project_test"; else l=$(labels ${G[$i]}); fi
  [ -n "$l" ] || { echo "== group $i has no label"; return; }
  for try in 1 2; do
    LINES_MAX=80 $run $C $f.log - $l > $f.sum 2>&1
    grep -qE '^exit (0|3)' $f.sum && break
    sleep 60
  done
  echo "== group $i $(grep -oE '^exit [0-9]+' $f.sum | head -1), passed $(tr -d '\026' < $f.log | grep -acE 'PASSED in') of $(wc -w <<<"$l")"
  tr -d '\026' < $f.log | grep -aE '^ *--- FAIL|FAILED in|TIMEOUT in|^ERROR|cap [0-9]+ s' | cut -c1-240 | sort -u | head -20
}
n=0
for i in ${@:-4 10 1 13 9 12 14 15 16 17 2 3 7 8 11 5 6}; do
  one $i &
  n=$((n + 1)); [ $n -ge 3 ] && { wait -n; n=$((n - 1)); } || sleep 45
done
wait
