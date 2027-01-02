set -euo pipefail
P=$(mktemp -d); tar -C $P -xzf $RT_INPUTS/bundle
texts=TEXTS jobs=JOBS
out=/work/out/rows; mkdir -p $out/head $out/in $out/judged
/work/bin/rt-npm-cache bun install --frozen-lockfile > $out/install.log 2>&1 || { tail -20 $out/install.log; exit 1; }
pmdoc=$PWD/packages/envoy/internal/dispatch/pmdoc
jq -n --arg at "$pmdoc/zz_probe_test.go" --arg from "$P/zz_probe_test.go.txt" '{Replace: {($at): $from}}' > $out/overlay.json
(cd $pmdoc && GOWORK=off go test -tags testhooks -overlay $out/overlay.json -c -o $out/head.test .)
cat $P/$texts.jsonl $P/causes.jsonl > $out/texts.jsonl
split -n r/$((jobs * 4)) -d -a 3 $out/texts.jsonl $out/in/
wc -l $out/texts.jsonl
export out P ROOT=$PWD PROBE_BINARY=$out/head.test
date; ls $out/in | xargs -P $jobs -I{} bash -euo pipefail -c 'bash $P/run.sh $ROOT page $out/in/{} $out/head/{}'
date; ls $out/in | xargs -P 4 -I{} bash -euo pipefail -c 'python3 $P/judge.py $out/head/{} > $out/judged/{}'
echo "== head"; cat $out/judged/??? | python3 $P/sum.py
rm -f $out/*.test
