#!/usr/bin/env bash
# run.sh <dir>: the short reads beside held loads in real servers on main and on the base.
set -uo pipefail
here=$1 root=$PWD; mkdir -p /work/out
servers() { # <name> <root>
  cp "$here/zz_t4_short_reads_test.go" "$2/packages/envoy/cmd/dispatch/"
  echo "START $1 $(git -C "$2" rev-parse HEAD) $(date -u +%TZ)"
  (cd "$2/packages/envoy" && go test $(scripts/nats-server-stamp.sh) -count=1 -v -tags 'multiprocess testhooks' -timeout 10m -run '^TestT4' ./cmd/dispatch) >"/work/out/$1.log" 2>&1
  local rc=$?
  grep -E '^ROW |^\s*--- |^(ok|FAIL|PASS|panic)|^#|\.go:[0-9]+:' "/work/out/$1.log" | cut -c1-500 | awk 'NR<=70'
  echo "END $1 exit=$rc $(date -u +%TZ)"; return $rc
}
servers main "$root"; a=$?
servers base "${RT_SECOND_ROOT:?}"; b=$?
echo "PARTS main=$a base=$b (the base is the control and must fail)"
[[ $a == 0 && $b != 0 ]]
