set -u
OLD_FULL=c53f728e1e21a4b3c9f3cb9f3ad7acf7b8bc2ec1
mkdir -p /work/out/live
/work/bin/rt-npm-cache bun install --frozen-lockfile > /work/out/live/bun.log 2>&1 || { tail -5 /work/out/live/bun.log; exit 9; }
export LEGION_OMP_PATH=${LEGION_TEST_OMP:-$(command -v omp)}
export LEGION_E2E_REPO_ROOT=$PWD LEGION_E2E_NATS_URL=${LEGION_TEST_NATS_URL:-nats://127.0.0.1:4222} LEGION_E2E_COMPOSED_EVIDENCE=/work/out/live
git config --global --add safe.directory '*'
old=$(git rev-parse --verify -q 'c53f728e1e^{commit}') || { git fetch -q origin "$OLD_FULL" && old=$OLD_FULL; }
git fetch -q --depth=1 origin "$old" 2>/dev/null
git worktree add -q --detach "$TMPDIR/qrefs-old" "$old" || exit 7
go -C "$TMPDIR/qrefs-old/packages/envoy" build -tags testhooks -o "$TMPDIR/qrefs-old-dispatch" ./cmd/dispatch || exit 7
export LEGION_E2E_QREFS_OLD_DISPATCH="$TMPDIR/qrefs-old-dispatch" LEGION_E2E_QREFS_OLD_ROOT="$TMPDIR/qrefs-old"
go -C packages/daemon test -tags e2e -v -count=1 -timeout 50m -run '^(TestQualifiedReferencesAcrossTwoDispatchBuilds|TestScratchMapAtBothAddresses)$' ./internal/daemon > /work/out/live/qrefs.log 2>&1
s=$?
grep -E '^\s*--- (PASS|FAIL|SKIP)|^FAIL|^ok|QREFS-READ|QREFS-STEP.* (pass|fail) |SCRATCH-MAP' /work/out/live/qrefs.log | cut -c1-200
[ $s = 0 ] || grep -nE '_test.go:[0-9]+:' /work/out/live/qrefs.log | grep -v 'QREFS-' | cut -c1-500 | tail -40
echo "QREFS exit=$s"
exit $s
