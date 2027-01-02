set -u
mkdir -p /work/out/live
/work/bin/rt-npm-cache bun install --frozen-lockfile > /work/out/live/bun.log 2>&1 || { tail -5 /work/out/live/bun.log; exit 9; }
export LEGION_OMP_PATH=${LEGION_TEST_OMP:-$(command -v omp)}
[ -n "${LEGION_TEST_PG_DSN:-}" ] || export LEGION_TEST_PG_DSN="${DISPATCH_TEST_DATABASE_URL:-}"
git config --global --add safe.directory '*'
set -e
repo=$PWD
scratch=$(mktemp -d "$TMPDIR/plan-task-size-build.XXXXXXXX")
git fetch --depth=1 origin 6cece6d2631cdcae657df24b08c873a9acc6e08d
git worktree add --detach "$scratch/v16" 6cece6d2631cdcae657df24b08c873a9acc6e08d
go -C "$scratch/v16/packages/envoy" build -tags testhooks -o "$scratch/v16-dispatch" ./cmd/dispatch
git worktree remove --force "$scratch/v16"
sed -n '/^manifest=/,/^done/p' scripts/e2e/docs/plan-task-size.md > "$scratch/builds.sh"
python3 - "$scratch/builds.sh" <<'PY'
import sys
p=sys.argv[1]; s=open(p).read()
old="    | .nodes |= map(select((.since // 1) <= $version))\n"
new=("    | .nodes |= map(\n"
     "        select((.since // 1) <= $version)\n"
     "        | if .attribute_versions then .attribute_versions |= with_entries(select((.value.since // 1) <= $version)) else . end)\n")
assert s.count(old)==1, s
open(p,'w').write(s.replace(old,new))
PY
cat "$scratch/builds.sh"
. "$scratch/builds.sh"
go -C packages/daemon test -c $(packages/envoy/scripts/nats-server-stamp.sh) -tags e2e -o "$scratch/size.test" ./internal/daemon
ls -la "$scratch"
export LEGION_E2E_SIZE_V16_BINARY="$scratch/v16-dispatch" LEGION_E2E_SIZE_READER_BINARY="$scratch/dispatch-18" LEGION_E2E_SIZE_WRITER_BINARY="$scratch/dispatch-19" LEGION_E2E_SIZE_DRIVER="$scratch/size.test"
export PLAN_TASK_SIZE_EVIDENCE_DIR=/work/out/live/size; mkdir -p "$PLAN_TASK_SIZE_EVIDENCE_DIR"
set +e
timeout 1500 bash scripts/e2e/plan-task-size.sh < /dev/null > /work/out/live/size.log 2>&1
s=$?
echo "RESULT plan-task-size exit=$s"
tail -40 /work/out/live/size.log | cut -c1-500
exit $s
