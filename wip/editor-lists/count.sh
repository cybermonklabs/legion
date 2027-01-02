set -euo pipefail
P=$(mktemp -d); tar -C $P -xzf $RT_INPUTS/sets
jobs=JOBS; out=/work/out/rows; w=$(mktemp -d -p /work); mkdir -p $out
/work/bin/rt-npm-cache bun install --frozen-lockfile > $out/install.log 2>&1 || { tail -20 $out/install.log; exit 1; }
pmdoc=$PWD/packages/envoy/internal/dispatch/pmdoc
jq -n --arg at "$pmdoc/zz_probe_test.go" --arg from "$P/zz_probe_test.go.txt" '{Replace: {($at): $from}}' > $w/overlay.json
(cd $pmdoc && GOWORK=off go test -tags testhooks -overlay $w/overlay.json -c -o $w/probe.test .)
part() {
  local d; d=$(mktemp -d -p $w)
  bun $P/write.ts $ROOT headless $1 $d/1
  grep "\"err\":" $d/1 > $1.err || true; grep -v "\"err\":" $d/1 > $d/1k || true
  python3 $P/uniq.py $d/1k $d/1 2> /dev/null
  (cd $pmdoc && ZZ_IN=$d/1 ZZ_OUT=$d/2 $w/probe.test -test.run '^TestZZProbe$' -test.timeout=0 > $d/log 2>&1) || { cat $d/log; exit 1; }
  bun $P/read-go-text.ts $ROOT $d/2 $1.out; rm -rf -- $d
}
export -f part; export P w pmdoc ROOT=$PWD
for s in $P/sets/*.jsonl; do
  n=$(basename $s .jsonl); mkdir $w/$n; split -l 250 -d -a 4 $s $w/$n/; done
ls -d $w/*/[0-9][0-9][0-9][0-9] | xargs -P $jobs -I{} bash -euo pipefail -c 'part {}'
for s in $P/sets/*.jsonl; do
  n=$(basename $s .jsonl); cat $w/$n/*.out | gzip > $out/$n.jsonl.gz; cat $w/$n/*.err | gzip > $out/$n.err.jsonl.gz
  echo "$n: $(wc -l < $s) documents, $(zcat $out/$n.jsonl.gz | wc -l) written, $(zcat $out/$n.err.jsonl.gz | wc -l) that the page refuses"; done
