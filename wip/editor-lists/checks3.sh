set -euo pipefail
export out=/work/out/rows W=$PWD/wip/editor-lists T=$PWD/packages PE=$PWD/packages/proof-editor; mkdir -p $out/dense $out/nests $out/breaks
/work/bin/rt-npm-cache bun install --frozen-lockfile > $out/install.log 2>&1 || { tail -20 $out/install.log; exit 1; }
cp -r $PE/src $PE/src-before; cp $W/markdown-writer.before.ts $PE/src-before/markdown-writer.ts
bash $W/joint.sh $PE src
seq 0 95 | xargs -P 30 -I{} python3 $W/dense.py {} 96 $out/dense/{}.json 2> /dev/null
pair() { bun $W/many.ts $T $2 $3 $PE/$4 $PE/$5 > $out/$1.txt 2> $out/$1.err || tail -3 $out/$1.err; }; export -f pair; export KEEP=1 WRONG=1
date; echo "== dense grid: before and now"
seq 0 95 | xargs -P 30 -I{} bash -c 'pair dense/{}.a $out/dense/{}.json 0 src-before src'; cat $out/dense/*.a.txt | python3 $W/summany.py | cut -c1-900
date; echo "== dense grid: #22544 and #22544 with this change"
seq 0 95 | xargs -P 30 -I{} bash -c 'pair dense/{}.b $out/dense/{}.json 0 src-j22544 src-jboth'; cat $out/dense/*.b.txt | python3 $W/summany.py | cut -c1-900
date; echo "== 300,000 nests: before and now"
seq 1 30 | xargs -P 30 -I{} bash -c 'pair nests/{}.a 10{} 10000 src-before src'; cat $out/nests/*.a.txt | python3 $W/summany.py | cut -c1-1500
date; echo "== 300,000 nests: #22544 and #22544 with this change"
seq 1 30 | xargs -P 30 -I{} bash -c 'pair nests/{}.b 20{} 10000 src-j22544 src-jboth'; cat $out/nests/*.b.txt | python3 $W/summany.py | cut -c1-1500
echo "-- right texts that change: now, and joined"; cat $out/dense/*.a.txt $out/nests/*.a.txt | grep -c ^KEEP || true; cat $out/dense/*.b.txt $out/nests/*.b.txt | grep -c ^KEEP || true
cat $out/dense/*.txt $out/nests/*.txt | grep ^KEEP | awk '{print length, $0}' | sort -n | cut -d' ' -f2- | head -30 | cut -c1-500 || true
date; echo "-- what stays wrong, joined: dense"; python3 $W/wrongs.py "$out/dense/*.b.txt" 3 | cut -c1-500 | head -150
echo "-- what stays wrong, joined: nests"; python3 $W/wrongs.py "$out/nests/*.b.txt" 3 | cut -c1-900 | head -150
date; echo "== each break in the tests"
python3 $W/mutate_all.py $T $W/mutate.py | cut -c1-300
date; echo "== the shortest text that shows each break"
export M=$(python3 $W/variants.py $PE/src $W/mutate.py | tr '\n' ' ')
seq 0 31 | xargs -P 30 -I{} bash -c 'KEEP= WRONG= BEFORE=1 bun $W/many.ts $T $out/dense/$(({} * 3)).json 0 $PE/src/lib-headless.ts $PE/src-before $M > $out/breaks/d{}.txt 2> $out/breaks/d{}.err || tail -3 $out/breaks/d{}.err'
cat $out/breaks/*.txt | python3 $W/summany.py | cut -c1-700
date
