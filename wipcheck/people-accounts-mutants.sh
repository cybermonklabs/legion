#!/usr/bin/env bash
# people-accounts-mutants.sh FAULT...: check/why.sh on the server that people-accounts-server.sh chose. The fault runner builds
# with GOWORK=off, so the two modules of this throwaway checkout name that server themselves.
m=github.com/nats-io/nats-server/v2
at=$(cd packages/envoy && go list -m -f '{{.Replace.Path}}' "$m"); [ -d "$at" ] || { echo "no changed server"; exit 90; }
for d in packages/envoy packages/envoy/infra; do (cd $d && go mod edit -replace="$m=$at" && [ "$(GOWORK=off go list -m -f '{{.Replace.Path}}' "$m")" = "$at" ]) || { echo "$d does not take the server"; exit 90; }; done
bash wipcheck/why.sh "$@" > /tmp/mutants.log 2>&1; a=$?
grep -E '^(WHY|airlock-mutants|MUTANT|UNKNOWN|SURVIVED|CAUGHT|caught|survived|unknown|DEADLINE)' /tmp/mutants.log | cut -c1-420
tail -n 5 /tmp/mutants.log | cut -c1-400
echo FULL-BEGIN; gzip -9c /tmp/mutants.log | base64 -w 180; echo FULL-END
echo "mutants $a"; exit $a
