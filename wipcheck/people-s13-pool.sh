#!/usr/bin/env bash
# people-s13-pool.sh: the test of a waiting release on a machine with many CPUs and on two (pool of 4), then with its holders in the pool (red on two)
set -uo pipefail
R=packages/envoy/internal/cipher/requests/release_race_test.go; T='^TestAReleaseThatWaitsGivesAnEndedServiceNothing$'
named() { "${@:3}" bash wipcheck/people-ends-named.sh "$T" ./internal/cipher/requests; printf 'POOL_%s_EXIT %d (%s is right)\n' "$1" "$?" "$2"; }
echo "CPUs: $(nproc), with taskset $(taskset -c 0,1 nproc)"
named MANY 0 env
named TWO 0 taskset -c 0,1
python3 -I - "$R" <<'P' || exit 9
import sys
f=sys.argv[1]; t=open(f).read()
for a,b in (('pgx.ConnectConfig(ctx, m.Store.Pool.Config().ConnConfig)','m.Store.Pool.Acquire(ctx)'),('_ = conn.Close(context.Background())','conn.Release()')):
    assert t.count(a)==1,(t.count(a),a); t=t.replace(a,b)
open(f,'w').write(t)
P
named POOLED_TWO 1 taskset -c 0,1
git checkout -q -- "$R"
taskset -c 0,1 go -C packages/envoy test -tags testhooks -count=1 -timeout 20m ./internal/cipher/enroll ./internal/cipher/requests ./internal/cipher/oauthstore ./internal/cipher/store/serviceends 2>&1 | grep -vE ' INFO | WARN |^\s*$|^=== |^\s*--- PASS|^PASS$' | cut -c1-600; printf 'POOL_PACKAGES_TWO_EXIT %d\n' "${PIPESTATUS[0]}"
