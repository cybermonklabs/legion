set -euo pipefail
export out=/work/out/rows W=$PWD/wip/editor-lists T=$PWD/packages PE=$PWD/packages/proof-editor; mkdir -p $out/dense $out/breaks
/work/bin/rt-npm-cache bun install --frozen-lockfile > $out/install.log 2>&1 || { tail -20 $out/install.log; exit 1; }
cp -r $PE/src $PE/src-before; cp $W/markdown-writer.before.ts $PE/src-before/markdown-writer.ts
seq 0 95 | xargs -P 30 -I{} python3 $W/dense.py {} 96 $out/dense/{}.json 2> /dev/null
date; echo "== each break in the tests"
python3 $W/mutate_all.py $T $W/mutate.py | cut -c1-300
date; echo "== the shortest text that shows each break"
export M=$(python3 $W/variants.py $PE/src $W/mutate.py | tr '\n' ' ')
seq 0 31 | xargs -P 30 -I{} bash -c 'KEEP= WRONG= BEFORE=1 bun $W/many.ts $T $out/dense/$(({} * 3)).json 0 $PE/src/lib-headless.ts $PE/src-before $M > $out/breaks/d{}.txt 2> $out/breaks/d{}.err || tail -3 $out/breaks/d{}.err'
cat $out/breaks/*.txt | python3 $W/summany.py | cut -c1-700
date
