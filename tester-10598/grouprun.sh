# grouprun.sh <head + baseline> <the same + group> <release> <name>
H=$TMPDIR/tester10598; b=$(gzip -9c $H/job/group.sh | base64 -w0)
"$LEGION_REMOTE_TEST" --ref $2 --postgres-cpus 4 --cpus 8 --artifacts /work/out --out $H/runs/$4.log --sh "mkdir -p /work/out && echo $b | base64 -d | gunzip > /work/out/group.sh && bash /work/out/group.sh x $1 $2 $3" > $H/runs/$4.out 2>&1; echo "exit $?"
grep -ao "run 2027[0-9TZ]*-[0-9a-f]*-[0-9a-f]*" $H/runs/$4.out | head -1; grep -a "^@@" $H/runs/$4.log | cut -c1-360
