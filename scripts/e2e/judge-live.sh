#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/../.."
export HOME=/work/home TMPDIR=/work/t GOCACHE=/work/tmp/go-build GOMODCACHE=/work/tmp/go-mod GOTOOLCHAIN=auto
mkdir -p "$HOME" "$TMPDIR" /work/out/case/evidence
version=$(sed -n 's/^toolchain go//p;s/^go //p' packages/daemon/go.mod | sort -V | sed -n '$p')
curl -fsSL --retry 5 "https://go.dev/dl/go$version.linux-amd64.tar.gz" | tar -xz -C /work
export PATH=/work/go/bin:$PATH
go version
pg=/usr/lib/postgresql/18/bin
"$pg/initdb" --pgdata /work/pg --no-sync --username=postgres --auth=trust --encoding=UTF8 --locale=en_US.UTF-8 >/dev/null
"$pg/postgres" -D /work/pg -c port=5433 -c listen_addresses=127.0.0.1 -c unix_socket_directories=/work/t -c fsync=off \
  -c max_connections=600 -c max_prepared_transactions=10 -c shared_preload_libraries=pg_textsearch -c huge_pages=off \
  -c dynamic_shared_memory_type=mmap -c jit=off >/work/out/case/postgres.log 2>&1 &
postgres=$!
trap 'kill "$postgres" || true' EXIT
export LEGION_TEST_PG_DSN='postgres://postgres@127.0.0.1:5433/postgres?sslmode=disable'
for _ in $(seq 60); do
  psql "$LEGION_TEST_PG_DSN" -Atc 'select 1' >/dev/null 2>&1 && break
  sleep 1
done
psql "$LEGION_TEST_PG_DSN" -Atc 'select version()'
export LEGION_OMP_PATH=/opt/omp/bin/omp
"$LEGION_OMP_PATH" --version
for native in /usr/local/libexec/gh-real; do
  if [[ -x $native && $(od -An -c -N4 "$native") == *'E   L   F'* ]]; then
    export LEGION_E2E_GH_HELP_PATH=$native
  fi
done
echo "native gh: ${LEGION_E2E_GH_HELP_PATH:-none}"
if [[ -z ${LEGION_E2E_GH_HELP_PATH:-} ]]; then
  echo 'UNKNOWN: the image has no native gh at a known path'
  exit 2
fi
export LEGION_E2E_MODEL_BASE_URL=${CASE_GATEWAY:?} LEGION_E2E_MODEL_KEY_COMMAND=/work/bin/model-token
export GOAL_CHECK_EVIDENCE_DIR=/work/out/case/evidence
status=0
bash scripts/e2e/goal-check-live.sh --part "${JUDGE_PART:-faulty}" || status=$?
if [[ $status == 0 ]]; then echo "PASS: goal-check-live.sh --part ${JUDGE_PART:-faulty}"; else echo "FAIL: goal-check-live.sh exited $status"; fi
exit "$status"
