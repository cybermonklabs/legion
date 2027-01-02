set -euo pipefail
out=/work/out/rows; mkdir -p $out/dense $out/nests $out/breaks
/work/bin/rt-npm-cache bun install --frozen-lockfile > $out/install.log 2>&1 || { tail -20 $out/install.log; exit 1; }
export W=$PWD/wip/editor-lists T=$PWD/packages out; export S=$T/proof-editor/src
variant() { cp "$2" $S/$3--$1.ts; }
cp $W/markdown-writer.before.ts $S/markdown-writer--before.ts
sed 's#\./markdown-writer\.js#./markdown-writer--before.js#' $S/lib-headless.ts > $S/lib-headless--before.ts
cp $W/quoted-list-spacing.simple.ts $S/quoted-list-spacing--simple.ts
sed 's#\./quoted-list-spacing\.js#./quoted-list-spacing--simple.js#' $S/markdown-writer.ts > $S/markdown-writer--simple.ts
sed 's#\./markdown-writer\.js#./markdown-writer--simple.js#' $S/lib-headless.ts > $S/lib-headless--simple.ts
seq 0 31 | xargs -P 30 -I{} python3 $W/dense.py {} 32 $out/dense/{}.json 2> /dev/null
export V="$S/lib-headless--before.ts $S/lib-headless.ts $S/lib-headless--simple.ts"
date; echo "== the dense grid: before, then now and the simple form"
seq 0 31 | xargs -P 30 -I{} bash -c 'bun $W/many.ts $T $out/dense/{}.json 0 $V > $out/dense/{}.txt 2> $out/dense/{}.err || tail -3 $out/dense/{}.err'
cat $out/dense/*.txt | python3 $W/summany.py | cut -c1-900
date; echo "== 300,000 nests of the seeds of the last run"
seq 1 30 | xargs -P 30 -I{} bash -c 'bun $W/many.ts $T 10{} 10000 $V > $out/nests/{}.txt 2> $out/nests/{}.err || tail -3 $out/nests/{}.err'
cat $out/nests/*.txt | python3 $W/summany.py | cut -c1-1500
date; echo "== the shortest text that shows each break"
export M=$(python3 $W/variants.py $S $W/mutate.py | tr '\n' ' ')
seq 0 31 | xargs -P 30 -I{} bash -c 'python3 $W/dense.py $(({} * 4)) 128 $out/breaks/{}.json 2> /dev/null; BEFORE=1 bun $W/many.ts $T $out/breaks/{}.json 0 $S/lib-headless.ts $S/lib-headless--before.ts $M > $out/breaks/d{}.txt 2> $out/breaks/d{}.err || tail -3 $out/breaks/d{}.err'
date
seq 1 30 | xargs -P 30 -I{} bash -c 'BEFORE=1 bun $W/many.ts $T 77{} 2000 $S/lib-headless.ts $S/lib-headless--before.ts $M > $out/breaks/n{}.txt 2> $out/breaks/n{}.err || tail -3 $out/breaks/n{}.err'
echo "-- breaks"; cat $out/breaks/*.txt | python3 $W/summany.py | cut -c1-700
date
