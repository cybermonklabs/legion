#!/usr/bin/env bash
root=$(cd "$(dirname "$0")/.." && pwd); cd "$root/packages/envoy" || exit 1
part() { local n=$1; shift; echo "=== BEGIN $n $(date -u +%T)"; go test -count=1 -v -timeout 60m "$@"; echo "=== END $n exit $? $(date -u +%T)"; }
part me8 -run '^(TestEveryWriteRouteAnswersAsWithEveryProjectPublicForEachCallerMe8|TestADirectThreadRefusesAHiddenParticipantAsAnUnknownOne)$' ./internal/dispatch/api/
part access ./internal/dispatch/access/
exit 0
