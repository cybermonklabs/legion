#!/usr/bin/env bash
# run.sh <folder> <name> <commit> <controls|small|window|vets|all>: one cluster run; logs in <folder>/<name>.log and .out
d=$1 n=$2 c=$3 what=$4
e=//packages/envoy/internal/dispatch
big=($e/store:store_test $e/mergewindow:mergewindow_test)
small=($e/mergewindow:mergewindow_check_states_test $e/mergebot/mergebotgithub:mergebotgithub_test $e/store/advisorystore:advisorystore_test)
store=()
for t in reads_rest_on table_classes generated_sql calibration migration_files one_source delivery_columns bm25_ranker autovacuum builtin_ranker issue_policy policy_rule_postgres17 down_files_{1..10}; do
  store+=($e/store:store_${t}_test)
done
case $what in
  controls) labels=("${big[@]}");;
  small) labels=("${store[@]}" //packages/envoy:go_vet_darwin);;
  window) labels=($e/mergewindow:mergewindow_test);;
  vets) labels=(//packages/envoy:go_vet_linux //packages/envoy:go_vet_darwin);;
  all) labels=("${big[@]}" "${small[@]}" "${store[@]}" //packages/envoy:go_vet_linux //packages/envoy:go_vet_darwin);;
  *) exit 64;;
esac
l=(); for t in "${labels[@]}"; do l+=(--bazel "$t"); done
cd /legion/workspaces/cybermonklabs/legion/infra-10507
LEGION_REMOTE_TEST_SRC_BUNDLE=off "$LEGION_REMOTE_TEST" --ref "$c" "${l[@]}" --cpus 32 --cpu-request 16 --mem 64Gi --work-disk 96Gi --out "$d/$n.log" > "$d/$n.out" 2>&1
echo "exit $? $(date -u +%H:%M:%SZ)"
LC_ALL=C grep -a -E -- '^ *--- FAIL|^//packages.*(PASSED|FAILED|TIMEOUT|NO STATUS)|^Executed|^ERROR|\.go:[0-9]+:[0-9]+: ' "$d/$n.log" | cut -c1-220 | head -90
tail -n 3 "$d/$n.out" | cut -c1-300
