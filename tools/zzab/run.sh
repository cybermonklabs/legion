#!/usr/bin/env bash
set -euo pipefail
rounds=$1 reads=$2
dsn="${DISPATCH_TEST_DATABASE_URL:?}"
admin=$(printf '%s' "$dsn" | sed -E 's#(postgres(ql)?://[^/]+)/[^?]*#\1/postgres#')
url() { printf '%s' "$dsn" | sed -E "s#(postgres(ql)?://[^/]+)/[^?]*#\\1/$1#"; }
work=$(mktemp -d /work/tmp/ab.XXXXXX)
pkg=packages/envoy/internal/dispatch/api/tests/zzab
mkdir -p "$RT_SECOND_ROOT/$pkg"; cp $pkg/zz_ab_test.go "$RT_SECOND_ROOT/$pkg/"
declare -A tree=([base]=$RT_SECOND_ROOT [head]=$PWD)
for side in base head; do
  (cd "${tree[$side]}/packages/envoy" && go test -c -tags testhooks -o "$work/$side.test" "./internal/dispatch/api/tests/zzab/") || { echo "SETUP: $side does not compile"; exit 9; }
  echo "built $side $(date -u +%T)"
done
psql "$admin" -qc 'create database zzab'
(cd packages/envoy && go run ./cmd/dispatch-seed --database-url "$(url zzab)" --scale 0.005) > "$work/seed.log" 2>&1 || { tail -5 "$work/seed.log"; exit 9; }
psql "$(url zzab)" -v ON_ERROR_STOP=1 -At -f tools/zzab/links_seed.sql -f tools/zzab/issues_seed.sql | tail -12
echo "seeded $(date -u +%T)"
export ZZ_DSN="$(url zzab)" ZZ_READS=$reads
read_side() {
  (cd "${tree[$1]}/$pkg" && "$work/$1.test" -test.run '^TestZZRead$' -test.v -test.timeout 30m -- "${@:3}") > "$work/$1-$2.log" 2>&1 || { grep -v INFO "$work/$1-$2.log" | tail -20; exit 9; }
  grep -o 'ZZ .*' "$work/$1-$2.log" | sed "s/^ZZ/round $2 $1/"
}
for round in $(seq 1 "$rounds"); do
  order="base head"; if ((round % 2 == 0)); then order="head base"; fi
  for side in $order; do read_side $side "$round" /api/v1/issues/HUB-1/references; done
done
read_side head short /api/v2/issues/HUB-1/reference-summary '/api/v2/issues/HUB-1/references?relation=mentions_in' '/api/v2/issues/HUB-1/references?relation=mentions_out&offset=1000' '/api/v2/issues/HUB-1/references?relation=linked_from'
