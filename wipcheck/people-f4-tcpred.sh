#!/usr/bin/env bash
set -uo pipefail
export GOMAXPROCS=8
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
root=$PWD
. scripts/e2e/lib/target-go.sh
target_go_dir=$work/target-go
target_go_materialize "$root" scripts/e2e/lib/login-dispatch-driver.go.txt "$work/driver_test.go" scripts/e2e/lib/login-dispatch-measure.go.txt "$work/measure_test.go" scripts/e2e/lib/login-dispatch-network.go.txt "$work/network_test.go"
python3 - "$root" "$work" <<'PY'
import json
import pathlib
import sys
root, work = map(pathlib.Path, sys.argv[1:])
(work / 'direct.go').write_text('package testnats\nfunc (s *Server) DirectAddress() (string, error) { return s.address() }\n')
files = {str(root / ('packages/envoy/cmd/cipherd/zz_follower_' + name + '_test.go')): str(work / (name + '_test.go')) for name in ('driver', 'measure', 'network')}
files[str(root / 'packages/envoy/internal/testnats/zz_follower_direct.go')] = str(work / 'direct.go')
(work / 'overlay.json').write_text(json.dumps({'Replace': files}))
PY
python3 -m unittest discover -s scripts/e2e/lib -p login_dispatch_judge_test.py
judged=$?
printf 'F4_DIAL_JUDGE_EXIT %d\n' "$judged"
go -C packages/envoy test -tags testhooks -overlay "$work/overlay.json" -count=1 -v -run '^TestFollower(TCPStat|Dials)$' ./cmd/cipherd
rc=$?
printf 'F4_DIAL_GATE_EXIT %d\n' "$rc"
[ "$judged" = 0 ] && [ "$rc" = 0 ]
