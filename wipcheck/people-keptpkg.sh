#!/usr/bin/env bash
# people-keptpkg.sh: the packages of the kept connections and of the unread paths, whole, and those that ask the auth service with the same client
set -uo pipefail; ALL=0
go version; git log -1 --format='%H %T' 2>/dev/null
part() { n=$1; shift; echo "KEPTPKG_$n"; bash wipcheck/people-gotest.sh -count=1 -timeout 40m "$@"; r=$?; echo "KEPTPKG_${n}_EXIT $r"; [ $r = 0 ] || ALL=1; }
part changed ./internal/ciphertoken/... ./internal/cipher/sessionpath ./internal/cipher/sessionlist ./internal/cipher/oauth ./internal/cipher/natscallout ./internal/cipher/podperson ./internal/cipher/answer
part cipherd ./cmd/cipherd
part probe ./scripts/testdata/revocation-probe
part users ./internal/cipher/api ./internal/cipher/proxy ./internal/cipher/dispatchread ./internal/dispatch/api/core ./internal/dispatch/routes ./internal/dispatch/store/dpopreplay ./internal/dispatch/upkeep
part listener ./cmd/listener
part dispatch ./cmd/dispatch
bash wipcheck/why.sh nats-session-list-in-the-auth-services-database nats-session-list-no-hub-own-database 2>&1 | tail -12 | cut -c1-700; f=${PIPESTATUS[0]}; echo "KEPTPKG_FAULTS_EXIT $f"; [ "$f" = 0 ] || ALL=1
echo "KEPTPKG_EXIT $ALL"; exit $ALL
