#!/usr/bin/env bash
# people-air-probe.sh: vet and unit tests of the live revocation probe, and the build of its watch-16s control
set -uo pipefail
export GOMAXPROCS=8
printf 'AIR_PROBE_HEAD %s\n' "$(git rev-parse HEAD)"
bad=0
report() { printf 'AIR_PROBE_%s_EXIT %d\n' "$1" "$2"; [ "$2" = 0 ] || bad=1; }
go -C packages/envoy vet ./scripts/testdata/revocation-probe; report VET $?
go -C packages/envoy test -count=1 ./scripts/testdata/revocation-probe; report TEST $?
patch -p1 -s --no-backup-if-mismatch <packages/envoy/scripts/testdata/revocation-probe/controls/watch-16s.patch; report CONTROL_APPLIES $?
go -C packages/envoy build -o /dev/null ./cmd/cipherd; report CONTROL_BUILDS $?
exit "$bad"
