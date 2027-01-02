# atpush.sh <head> : my sets at the pushed head, as three jobs; each ends in runs/zz-push-<n>.sum
cd $TMPDIR/tester10598
bash zzround1.sh $1 zz-push-1 '^TestZZ(Comments|Carried|Clocks|ServerZone|StoodAlone|Interrupt|NextFile|TypesAndSchemas|Reader|ReaderRights|Forms|Final)$' > runs/zz-push-1.sum 2>&1 &
bash zzround1.sh $1 zz-push-2 '^TestZZ(Revokes|ArgumentForms|ArgumentFormsGone|CommentGaps)$' > runs/zz-push-2.sum 2>&1 &
bash zzround1.sh $1 zz-push-3 '^TestZZ(Rounded|Timeout)$' wait > runs/zz-push-3.sum 2>&1 &
wait; for i in 1 2 3; do echo "== $i"; cat runs/zz-push-$i.sum; done
