i=$1; cd "$LEGION_WORKSPACE"; sleep $((i*4))
S=$(cat "$TMPDIR/ended-part$i.txt"); sed "s|@@SPECS@@|$S|" "$TMPDIR/r-ended.sh" > "$TMPDIR/r-ended$i.sh"
"$LEGION_REMOTE_TEST" --ref $(cat "$TMPDIR/wl-ended.txt") --browser --request-limits --cpus 16 --mem 48Gi --shm 4Gi --postgres-data-disk 30Gi --artifacts /work/out --out "$TMPDIR/r-ended$i.log" --sh "$(cat "$TMPDIR/r-ended$i.sh")" > "$TMPDIR/r-ended$i.out" 2>&1
grep -aE "^[A-Z0-9]+ exit [0-9]+$|✘|^ +[0-9]+ (passed|failed|flaky|skipped)|ENDED-FOR-THE-PAGE|LEGION_REMOTE_TEST_EXIT|refus" "$TMPDIR/r-ended$i.log" | cut -c1-240 | tail -90
