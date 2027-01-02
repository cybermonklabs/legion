#!/usr/bin/env bash
# both.sh <sample|all> <parts at one time>: rows of both checkouts, judged part by part
set -euo pipefail
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
texts=$1 jobs=$2 head=$PWD base=${RT_SECOND_ROOT:?}
out=${PROBE_OUT:-/work/out/rows}; mkdir -p "$out/base" "$out/head" "$out/in" "$out/judged"
if [[ -z ${PROBE_BUILT:-} ]]; then
for side in "$head" "$base"; do (cd "$side" && /work/bin/rt-npm-cache bun install --frozen-lockfile > "$out/install.log" 2>&1) || { tail -20 "$out/install.log"; exit 1; }; done
pmdoc=packages/envoy/internal/dispatch/pmdoc
for side in head base; do
  checkout=${!side}
  jq -n --arg at "$checkout/$pmdoc/zz_probe_test.go" --arg from "$here/zz_probe_test.go.txt" '{Replace: {($at): $from}}' > "$out/$side.overlay.json"
  (cd "$checkout/$pmdoc" && GOWORK=off go test -tags testhooks -overlay "$out/$side.overlay.json" -c -o "$out/$side.test" .)
done
fi
cat "$here/$texts.jsonl" "$here/causes.jsonl" > "$out/texts.jsonl"
split -n "r/$((jobs * 4))" -d -a 3 "$out/texts.jsonl" "$out/in/"
wc -l "$out/texts.jsonl"
part() {
  side=$1 checkout=$2 name=$3
  PROBE_BINARY=$out/$side.test bash "$here/run.sh" "$checkout" page "$out/in/$name" "$out/$side/$name"
}
export -f part; export out here
for side in base head; do
  date; ls "$out/in" | xargs -P "$jobs" -I{} bash -euo pipefail -c "part $side ${!side} {}"
done
date
ls "$out/in" | xargs -P 4 -I{} bash -euo pipefail -c "python3 $here/judge.py $out/head/{} $out/base/{} > $out/judged/{}; python3 $here/judge.py $out/base/{} > $out/judged/{}.base"
echo "== base"; cat "$out"/judged/*.base | python3 "$here/sum.py"
echo "== head"; cat "$out"/judged/??? | python3 "$here/sum.py"
rm -f "$out"/*.test
