set -x
/work/bin/rt-npm-cache bun install --frozen-lockfile | tail -3
(cd packages/contracts && bun run gen:api) | tail -5
cd packages/dispatch
unset DATABASE_URL
export DISPATCH_E2E_STUB_ONLY=1
bun run e2e:stub --workers=6 --retries=0 --reporter=list; status=$?
echo "STUB exit $status"
exit $status
