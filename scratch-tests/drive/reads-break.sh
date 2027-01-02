# reads-break.sh <log> <ref> <base> <answer|pages>: break the new build on purpose; the read comparison has to fail
log=$1 ref=$2 base=$3 kind=$4
dir=packages/envoy/internal/dispatch/api/conversations
case $kind in
answer) file=$dir/post_history.go from='order := "edited_at desc, id desc"' to='order := "edited_at asc, id asc"' ;;
pages) file=$dir/item_blocks.go from='		where c.id = $1`,' to='		where c.id = $1 and (select count(*) from refs) >= 0`,' ;;
*) exit 2 ;;
esac
edit=$(printf 'import sys\np,a,b=sys.argv[1:]\ns=open(p).read()\nassert s.count(a)==1,s.count(a)\nopen(p,"w").write(s.replace(a,b))\n' | base64 -w0)
args=$(printf '%q %q %q' "$file" "$from" "$to")
"$LEGION_REMOTE_TEST" --ref "$ref" --owner engineering --project infra --deadline 3400 --out "$TMPDIR/t10504/$log" --sh "export TMPDIR=/work/tmp; mkdir -p \$TMPDIR; printf %s $edit | base64 -d >/work/tmp/edit.py && python3 -I /work/tmp/edit.py $args && git -c user.name=t -c user.email=t@example.com commit -qam 'broken on purpose: $kind' && git show --stat --format=%s HEAD && D=\"\$DISPATCH_TEST_DATABASE_URL\"; psql \"\$D\" -qAtc 'create extension if not exists vector'; /work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts >\$TMPDIR/bun.log 2>&1 || tail -5 \$TMPDIR/bun.log; DATABASE_URL=\"\$D\" bash scripts/e2e/dispatch-references-two-builds.sh --base-commit $base" 2>&1 | grep -E "^ok |^FAIL|broken on purpose|differ|more pages|PASS in|FAIL at|EXIT|Assertion|history|/blocks" | cut -c1-420 | head -40
