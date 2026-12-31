# shellcheck shell=bash
# shellcheck disable=SC2154

part_one_source() {

local list=$tmp/public.json order=$tmp/order.json got
export LOADTEST_CLUSTER_ROOT=$tmp/root-one-source
printf '%s\n' '#!/usr/bin/env bash' 'printf "%s\n" "$@"' >"$tmp/loadgen-says"
chmod +x "$tmp/loadgen-says"
export LOADTEST_CLUSTER_LOADGEN=$tmp/loadgen-says
echo '{}' >"$list"
echo '{"start": ["start", "--public-projects", "{file:public-projects}"], "load": {"mix": "at {file:cluster-file}"}, "work": "/work/{run}"}' >"$order"
run_cluster one-source-lists --cluster-file "$order" --public-projects "$list" -- -runs 3 -masked
((RC == 0)) || fail "one-source-lists exited $RC: $(cat "$tmp/out")"
got=$(tail -n 7 "$tmp/out")
[ "$got" = "$(printf '%s\n' one-source-lists -cluster-file "$tmp/root-one-source/one-source-lists/cluster.json" -dir "$tmp/root-one-source/one-source-lists" -runs 3 -masked | tail -n 7)" ] ||
  fail "one-source-lists starts loadgen with: $got"
jq -e --arg list "$list" --arg order "$order" '. == {start: ["start", "--public-projects", $list], load: {mix: "at \($order)"}, work: "/work/{run}"}' "$tmp/root-one-source/one-source-lists/cluster.json" >/dev/null ||
  fail "the words for the carried files stand in cluster.json: $(cat "$tmp/root-one-source/one-source-lists/cluster.json")"
run_cluster one-source-lists --cluster-file "$order" --
{ ((RC != 0)) && grep -qF 'names a file that no flag gives: {file:public-projects}' "$tmp/out"; } || fail "one-source-lists starts without a file that its order names: $(cat "$tmp/out")"
run_cluster one-source-lists --public-projects "$list" --
{ ((RC != 0)) && grep -qF -- '--cluster-file FILE is required' "$tmp/out"; } || fail "one-source-lists starts without its order: $(cat "$tmp/out")"
pass "one-source-lists hands its order to loadgen with the paths that the carried files have, and refuses an order that names a file it was not given"
}
