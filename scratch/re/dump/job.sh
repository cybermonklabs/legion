# dump/job.sh <name>: the overlay compared with Go's dump, in a Job
export LEGION_REMOTE_TEST_MIRROR=$TMPDIR/re/mirror.git; cd $TMPDIR/re; name=$1
gzip -9 -c dump/go.jsonl > dump/go.jsonl.gz
c=$(BARE=1 EXTRA="$PWD/dump/cmp.ts $PWD/dump/merge.ts $PWD/dump/given.json $PWD/dump/go.jsonl.gz" ./wipw.sh "$(cat m/m3)") || exit 1; echo "commit $c"
cmd="/work/bin/rt-npm-cache bun install --frozen-lockfile >/dev/null 2>&1; S=\$PWD/packages/proof-editor/tests/scratch; mkdir -p \$S/dump; cp \$S/given.json \$S/dump/; gunzip -c \$S/go.jsonl.gz > \$S/dump/go.jsonl; export PKGS=\$PWD/packages CMP=\$S; cd packages/proof-editor; bun run typecheck 2>&1 | grep 'error TS' | grep -v scratch | head -30; for p in 0 1 2 3 4 5 6 7; do OUT=\$S/out\$p.json PART=\$p/8 SHOW=0 bun tests/scratch/cmp.ts > \$S/log\$p 2>&1 & done; wait; tail -q -n 2 \$S/log*; echo CAUSES; bun tests/scratch/merge.ts \$S/out?.json"
timeout 2400 "$LEGION_REMOTE_TEST" --ref "$c" --out "$TMPDIR/re/dump/$name.log" --tail 5 --cpus 8 --mem 16Gi --title "INFRA-8402 the editor's reading beside Go's" --sh "$cmd" > dump/$name.run 2>&1; echo "exit $?"
sed 's/\x1b\[[0-9;]*m//g' dump/$name.log > dump/$name.txt; sed -n '/error TS/p;/^CAUSES/,$p' dump/$name.txt | grep "error TS\|^ *[0-9][0-9]* [a-z]" | cut -c1-200 | head -90
