#!/usr/bin/env bash
# people-quiet-times.sh PATTERN: one run of the named test with the time of each output line, to see where its time goes
set -uo pipefail
cd packages/envoy
go test -tags testhooks -c -o /tmp/cipherd.test ./cmd/cipherd || exit 1
cd cmd/cipherd
/tmp/cipherd.test -test.v -test.timeout 5m -test.run "$1" 2>&1 | while IFS= read -r line; do printf '%s %s\n' "$(date +%T.%3N)" "$line"; done >/tmp/times.log
grep -nE 'served$|=== RUN|--- |sign-ins, ' /tmp/times.log | cut -c1-260
awk '{ split($1, t, ":"); now = t[1]*3600 + t[2]*60 + t[3]; if (NR > 1 && now - last > 1.5) printf "GAP %.1f s before line %d\n  %s\n  %s\n", now - last, NR, substr(prev, 1, 400), substr($0, 1, 400); last = now; prev = $0 }' /tmp/times.log
echo "== the last 60 lines"; tail -n 60 /tmp/times.log | cut -c1-420
