set -euo pipefail
out=/work/out/rows; mkdir -p $out
/work/bin/rt-npm-cache bun install --frozen-lockfile > $out/install.log 2>&1 || { tail -20 $out/install.log; exit 1; }
W=$PWD/wip/editor-lists T=$PWD/packages
B=$(mktemp -d)/packages; mkdir -p $B/envoy; cp -r $T/proof-editor $B/proof-editor; rm -rf $B/proof-editor/src $B/proof-editor/node_modules
tar -C $B/proof-editor -xzf wip/editor-lists/base-src.tar.gz
ln -s $T/proof-editor/node_modules $B/proof-editor/node_modules; for d in contracts design; do ln -s $T/$d $B/$d; done
mkdir -p $B/envoy/internal/dispatch/pmdoc; cp -r $T/envoy/internal/dispatch/pmdoc/schema $B/envoy/internal/dispatch/pmdoc/
date; echo "== the grid, a lead word in each item and footnote"
seq 0 29 | xargs -P 30 -I{} bash -c "bun $W/grid3.ts $B $T {}/30 '' qmpj > $out/gq{} 2> $out/gq{}.err || tail -3 $out/gq{}.err"
cat $out/gq?.err $out/gq??.err | python3 $W/addup.py
cat $out/gq? $out/gq?? > $out/grid-lead; python3 $W/sum3.py $out/grid-lead 80 | cut -c1-500
date; echo "== the grid, without"
seq 0 29 | xargs -P 30 -I{} bash -c "bun $W/grid3.ts $B $T {}/30 '' qnpi > $out/gn{} 2> $out/gn{}.err || tail -3 $out/gn{}.err"
cat $out/gn?.err $out/gn??.err | python3 $W/addup.py
cat $out/gn? $out/gn?? > $out/grid-bare; python3 $W/sum3.py $out/grid-bare 30 | cut -c1-400
date; echo "== 300,000 random nests"
seq 1 30 | xargs -P 30 -I{} bash -c "bun $W/rand.ts $B $T 10{} 10000 > $out/rand{} 2> $out/rand{}.err || tail -3 $out/rand{}.err"
cat $out/rand?.err $out/rand??.err | python3 $W/addup.py
cat $out/rand? $out/rand?? | python3 $W/randhurt.py
date; echo "== each part broken on purpose"
cat packages/envoy/internal/dispatch/pmdoc/gen/package.json > /dev/null
python3 $W/mutate_all.py $T $W/mutate.py
date
