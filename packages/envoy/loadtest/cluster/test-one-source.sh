# shellcheck shell=bash
# shellcheck disable=SC2154

part_one_source() {

local list=$tmp/public.json order=$tmp/order.json got log_run=$LOADTEST_LOG_RUN
export LOADTEST_CLUSTER_ROOT=$tmp/root-one-source
printf '%s\n' '#!/usr/bin/env bash' 'printf "%s\n" "${LOADTEST_LOG_RUN:-no run}" "$@"' >"$tmp/loadgen-says"
chmod +x "$tmp/loadgen-says"
export LOADTEST_CLUSTER_LOADGEN=$tmp/loadgen-says
echo '{}' >"$list"
echo '{"start": ["start", "--public-projects", "{file:public-projects}"], "load": {"mix": "at {file:cluster-file}"}, "work": "/work/{run}"}' >"$order"
unset LOADTEST_LOG_RUN
run_cluster one-source-lists --cluster-file "$order" --public-projects "$list" -- -runs 3 -masked --log-run i0042-3
export LOADTEST_LOG_RUN=$log_run
((RC == 0)) || fail "one-source-lists exited $RC: $(cat "$tmp/out")"
got=$(tail -n 9 "$tmp/out")
[ "$got" = "$(printf '%s\n' i0042-3 one-source-lists -cluster-file "$tmp/root-one-source/one-source-lists/cluster.json" -dir "$tmp/root-one-source/one-source-lists" -runs 3 -masked)" ] ||
  fail "one-source-lists starts loadgen with: $got"
jq -e --arg list "$list" --arg order "$order" '. == {start: ["start", "--public-projects", $list], load: {mix: "at \($order)"}, work: "/work/{run}"}' "$tmp/root-one-source/one-source-lists/cluster.json" >/dev/null ||
  fail "the words for the carried files stand in cluster.json: $(cat "$tmp/root-one-source/one-source-lists/cluster.json")"
run_cluster one-source-lists --cluster-file "$order" --
{ ((RC != 0)) && grep -qF 'names a file that no flag gives: {file:public-projects}' "$tmp/out"; } || fail "one-source-lists starts without a file that its order names: $(cat "$tmp/out")"
run_cluster one-source-lists --public-projects "$list" --
{ ((RC != 0)) && grep -qF -- '--cluster-file FILE is required' "$tmp/out"; } || fail "one-source-lists starts without its order: $(cat "$tmp/out")"
pass "one-source-lists hands its order to loadgen with the run's number and the paths that the carried files have, and refuses an order that names a file it was not given"
}
