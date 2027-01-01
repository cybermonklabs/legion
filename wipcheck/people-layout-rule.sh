#!/usr/bin/env bash
# people-layout-rule.sh: the verifier's package and its callers, and the planted faults of the verifier at native
bad=0; (cd packages/envoy && go vet -tags testhooks ./natslayout/... && go test -count=1 -tags testhooks ./natslayout/... ./infra/core/... ./infra/staticcensus/... 2>&1 | grep -aE '^(--- |ok|FAIL|panic|#)|^ +--- |\.go:[0-9]+:' | cut -c1-500 | head -60; exit "${PIPESTATUS[0]}") || bad=1; echo "GO_EXIT $bad"
bash "$(dirname "$0")/people-again.sh" $(ls packages/envoy/natslayout/testdata/mutants | grep -E '^nats-native-verifier' | sed 's/\.patch$//') || bad=1; echo "RULE_EXIT $bad"; exit $bad
