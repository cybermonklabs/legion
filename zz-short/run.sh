#!/usr/bin/env bash
set -uo pipefail
root=$(git rev-parse --show-toplevel); cd "$root"
out=/work/out/short; bin=$(mktemp -d); mkdir -p "$out"; bad=0
grep -m1 'model name' /proc/cpuinfo
build() { test -z "$(gofmt -l packages/envoy/internal/dispatch/refs)" || echo "BAD: gofmt $1"; (cd packages/envoy && go vet -tags testhooks ./internal/dispatch/refs && go test -c -tags testhooks -o "$bin/$1" ./internal/dispatch/refs) || { echo "BAD: $1 does not build"; exit 1; }; }
build ours
git apply zz-short/main.patch || { echo "BAD: main.patch does not apply"; exit 1; }
build main
for round in 1 2 3; do
  for stats in yes no; do
    for links in 1 3 10; do
      for tree in $([[ $round == 2 ]] && echo main ours || echo ours main); do
        log="$out/$round-$tree-$stats-$links.log"
        (cd packages/envoy/internal/dispatch/refs && ZZ_TREE=$tree ZZ_LINKS=$links ZZ_STATS=$stats "$bin/$tree" -test.v -test.timeout 15m -test.run '^TestZZShortWrite$' </dev/null) >"$log" 2>&1 || { echo "BAD: $log"; bad=1; grep -avE '^(SHORT|PLAN)' "$log" | tail -n 12 | cut -c1-400; }
        grep -aE '^(SHORT-SUM|ITEM)' "$log" | sed "s/^/R$round /"
        [[ $round != 3 ]] || grep -aE '^SHORT ' "$log"
      done
    done
  done
done
for tree in ours main; do for stats in yes no; do grep -aE -A16 '^PLAN ' "$out/1-$tree-$stats-3.log" | grep -avE '^(--|SHORT|ITEM|=== )' | cut -c1-170; done; done
echo "SHORT done, bad=$bad"; exit $bad
