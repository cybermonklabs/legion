# wayback.sh <commit> <name> : production's rows, the upgrade and the way back, with its controls, on a build machine
H=$TMPDIR/tester10598; O=856ecea9a76bc10b38b7d02483672c22f0bb335d
r=$(xz -9e -c $H/rows/prod/production-migration-records-856ecea9a76b-20270102/recorded.tsv | base64 -w0)
"$LEGION_REMOTE_TEST" --ref $1 --postgres-cpus 4 --cpus 8 --mem 24Gi --artifacts /work/out --out $H/runs/$2.log --sh "mkdir -p /work/out && echo $r | base64 -d | xz -d > /work/out/recorded.tsv && wc -l /work/out/recorded.tsv && sha256sum /work/out/recorded.tsv && git fetch -q origin $O; export LEGION_TEST_PG_DSN=\$DISPATCH_TEST_DATABASE_URL WAY_BACK_OUT=/work/tmp/wayback; bash scripts/scratch/upgrade-and-back.sh /work/out/recorded.tsv $O $O --controls; c=\$?; cp /work/tmp/wayback/*.log /work/out/; exit \$c" > $H/runs/$2.out 2>&1; echo "exit $?"
grep -ao "run 2027[0-9TZ]*-[0-9a-f]*-[0-9a-f]*" $H/runs/$2.out | head -1
grep -aE "^(== |STEP|ROWS|FAIL|PASS|ok control|  *5a120)|STEP [123]|recorded.tsv$|No such|not found|error:" $H/runs/$2.log | cut -c1-420 | head -50
