set -uo pipefail
. /legion/scratch/tmp/mirror.env
c=$1; echo $c > $TMPDIR/pm/try.sha; echo "TRY $c"
D=$(cat $TMPDIR/pm/r2.dir); L=$D/first-${c:0:8}
for n in 1 2 3 4; do
"$LEGION_REMOTE_TEST" --ref $c --sh "$(cat $TMPDIR/pm/job/first.sh)" --cpus 4 --mem 12Gi --artifacts /work/rows --out $L.log > $L.out 2>&1
grep -q 'tests exit' $L.log && break; echo "start $n: $(tail -1 $L.out | cut -c1-200)"; done
grep '^BEGINDIFF' $L.log | cut -d' ' -f2 | base64 -d > $TMPDIR/pm/format.diff
sed -n '/^BEGINDIFF/,$p' $L.log | grep -v '^BEGINDIFF\|legion-remote' | cut -c1-400 | head -120; cat $TMPDIR/pm/format.diff
