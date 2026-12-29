# shellcheck shell=bash
# shellcheck disable=SC2154

readonly fleet_flags=(--dispatch-replicas 3 --dispatch-cpu 9 --dispatch-memory 24Gi)

part_fleet_up() {

local api bad flags want
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-fleet-up
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" "${fleet_flags[@]}"
((RC == 0)) || fail "up of three servers exited $RC: $(cat "$tmp/out")"
jq -e '.layout == "all" and .deployments == [{name: "dispatch", roles: ["all"], replicas: 3, cpu: "9", memory: "24Gi", pools: {}}]' \
  "$LOADTEST_CLUSTER_ROOT"/lt-*/state.json >/dev/null || fail "state.json does not keep the three servers: $(jq -c '{layout, deployments}' "$LOADTEST_CLUSTER_ROOT"/lt-*/state.json)"
api=$(doc_of Deployment dispatch)
for want in '              cpu: "9"' '              memory: 24Gi'; do
  [ "$(grep -cxF -- "$want" <<<"$api")" = 2 ] || fail "the Deployment dispatch does not ask for and limit each server at '$want': $api"
done
! grep -q 'DISPATCH_ROLES' <<<"$api" || fail "three servers of every role are given a DISPATCH_ROLES"
selects "$(doc_of Service dispatch)" "$api" || fail "Service dispatch does not select the three servers"
grep -q -- 'scale deployment dispatch --replicas 3' "$fake/kubectl.log" || fail "up did not start three servers: $(grep 'scale deployment' "$fake/kubectl.log")"
run_cluster replay-prepare --namespace "$ns" --manifest "$seeded"
{ ((RC != 0)) && grep -qF 'has 3 Dispatch servers, and replay-prepare starts one' "$tmp/out"; } || fail "replay-prepare took a copy of three servers: $(cat "$tmp/out")"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after up of three servers exited $RC: $(cat "$tmp/out")"

for bad in "--dispatch-replicas 0|--dispatch-replicas '0' is not a whole number from 1 to 99" "--dispatch-cpu 0|--dispatch-cpu '0' is not whole cores" \
  "--layout split --dispatch-replicas 3|--dispatch-replicas is only for --layout all"; do
  reset_fake
  read -r -a flags <<<"${bad%%|*}"
  run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" "${flags[@]}"
  { ((RC != 0)) && grep -qF -- "${bad#*|}" "$tmp/out"; } || fail "up took ${bad%%|*}: $(cat "$tmp/out")"
  no_create || fail "up created something before refusing ${bad%%|*}"
done

pass "up --dispatch-replicas 3 --dispatch-cpu 9 --dispatch-memory 24Gi renders and starts three servers of every role behind Service dispatch, keeps them in state.json and gives none a role; replay-prepare refuses them; --layout split and a malformed count or size are refused before anything is made"
}
