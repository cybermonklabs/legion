cd "$LEGION_WORKSPACE"
for i in $(seq 1 300); do grep -q 'runs the test' $D/api.out 2>/dev/null && break; sleep 5; done
for try in 1 2 3; do
  "$LEGION_REMOTE_TEST" --ref $(cat $D/c3) --cpus 8 --mem 16Gi --out $D/web.log --tail 5 --sh 'set -e; /work/bin/rt-npm-cache bun install --frozen-lockfile 2>&1 | tail -1; cd packages/dispatch; bun run build:contracts 2>&1 | tail -2; bun run test:web web/src/features/issue-page/issue-tree.test.ts web/src/features/issue-page/useIssueTree.test.tsx' > $D/web.out 2>&1; rc=$?
  grep -q 'runs the \|runs on node' $D/web.out && break; echo "try $try never reached the cluster: $(tail -1 $D/web.out | cut -c1-160)"
done
echo "rc $rc"; grep -aE '^ *[0-9]+ (pass|fail)|^Ran |\(fail\)' $D/web.log | cut -c1-200 | tail -12; grep -aoE 'legion-rt-[a-z0-9]{5}' $D/web.out | sort -u | head -1
exit $rc
