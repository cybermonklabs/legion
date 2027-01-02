set -u
mkdir -p /work/out/live
/work/bin/rt-npm-cache bun install --frozen-lockfile > /work/out/live/bun.log 2>&1 || { tail -5 /work/out/live/bun.log; exit 9; }
for t in tmux jj psql nats-server gh git bun go jq omp; do printf '%s=%s ' $t "$(command -v $t)"; done; echo
echo "NATS=${LEGION_TEST_NATS_URL:-unset} PG=$([ -n "${LEGION_TEST_PG_DSN:-}" ] && echo set || echo unset)"
export LEGION_OMP_PATH=${LEGION_TEST_OMP:-$(command -v omp)}
[ -n "${LEGION_TEST_PG_DSN:-}" ] || export LEGION_TEST_PG_DSN="${DISPATCH_TEST_DATABASE_URL:-}"
if [ -z "${LEGION_TEST_NATS_URL:-}" ]; then
  nats-server -js -a 127.0.0.1 -p 4333 -sd "$(mktemp -d)" > /work/out/live/nats.log 2>&1 &
  export LEGION_TEST_NATS_URL=nats://127.0.0.1:4333; sleep 2
fi
git config --global --add safe.directory '*'
mkdir -p /work/out/live/stop-many
s0=$SECONDS
STOP_WITH_MANY_AGENTS_EVIDENCE_DIR=/work/out/live/stop-many bash scripts/e2e/stop-with-many-agents.sh --stand-ins 30 < /dev/null > /work/out/live/stop-many.log 2>&1
s=$?
echo "RESULT stop-with-many-agents.sh exit=$s seconds=$((SECONDS-s0))"
tail -50 /work/out/live/stop-many.log | cut -c1-400
[ $s = 0 ] || find /work/out/live/stop-many -name proof.log -exec tail -60 {} \; | cut -c1-400
exit $s
