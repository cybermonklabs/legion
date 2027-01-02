. $TMPDIR/mirror.env
c=$(cat $TMPDIR/pm/head.sha); D=$(cat $TMPDIR/pm/r2.dir); L=$D/first-${c:0:8}
for n in 1 2 3 4; do
"$LEGION_REMOTE_TEST" --ref $c --sh "$(cat $TMPDIR/pm/job/first.sh)" --cpus 4 --mem 12Gi --artifacts /work/rows --out $L.log > $L.out 2>&1
grep -q 'tests exit' $L.log && break; echo "start $n: $(tail -1 $L.out | cut -c1-200)"; done
grep '^BEGINDIFF' $L.log | cut -d' ' -f2 | base64 -d > $TMPDIR/pm/format.diff
sed -n '/^BEGINDIFF/,$p' $L.log | grep -v '^BEGINDIFF\|legion-remote' | cut -c1-400 | head -120; echo "format.diff $(wc -l < $TMPDIR/pm/format.diff)"; cat $TMPDIR/pm/format.diff
