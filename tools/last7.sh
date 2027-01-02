#!/usr/bin/env bash
# last7.sh <folder>: the App id change, and after it the whole run of the deletion on top of it.
d=$1 e=//packages/envoy/internal/dispatch
run() { # run <name> <commit file> <label>...
  local name=$1 commit; commit=$(cat "$d/$2"); shift 2
  local labels=(); for l in "$@"; do labels+=(--bazel "$l"); done
  echo "$name: $commit starts at $(date -u +%H:%MZ)"
  "$LEGION_REMOTE_TEST" --ref "$commit" "${labels[@]}" --out "$d/$name.log" > "$d/$name.out" 2>&1
  echo "$name: exit $? at $(date -u +%H:%MZ)"
  grep -E '^//packages.*(FAILED|TIMEOUT|NO STATUS)|^Executed' "$d/$name.log" | cut -c1-160
  grep -o 'run [0-9TZ]*-[0-9a-f]*-[0-9a-f]*' "$d/$name.out" | head -1
}
case $2 in
app) run app app2.commit //packages/envoy:go_vet_linux $e/mergewindow:mergewindow_test $e/mergewindow:mergewindow_check_states_test $e/mergebot/mergebotgithub:mergebotgithub_test ;;
deletion) run w5 w5.commit //packages/envoy:go_vet_linux $e/mergewindow:mergewindow_test $e/mergewindow:mergewindow_check_states_test $e/mergebot/mergebotgithub:mergebotgithub_test \
  $e/store/advisorystore:advisorystore_test $e/store:store_test ;;
control) run app3 app3.commit $e/mergewindow:mergewindow_test ;;
esac
