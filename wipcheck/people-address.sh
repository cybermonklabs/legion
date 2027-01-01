#!/usr/bin/env bash
# people-address.sh: which spelling of a person's domain counts: red on the code before, green on this one, the planted faults
set -uo pipefail
export GOMAXPROCS=8
f=packages/envoy/internal/cipher/projectaccess/member.go t='^TestMemberClassificationUsesDispatchAndExactWorkspaceDomains$'
cp "$f" /tmp/new.go; git fetch -q --depth=2 origin "$(git rev-parse HEAD)" 2>/dev/null
git show "$(git rev-parse HEAD^1)":"$f" >"$f"
go -C packages/envoy test -tags testhooks -count=1 -run "$t" ./internal/cipher/projectaccess/ 2>&1 | grep -E '^ *--- |^(ok|FAIL)|_test\.go' | cut -c1-240; echo "ADDRESS_OLD_EXIT ${PIPESTATUS[0]}"
cp /tmp/new.go "$f"; git diff --quiet HEAD -- "$f"; echo "ADDRESS_RESTORED $?"
for tags in '' testhooks; do go -C packages/envoy vet -tags "$tags" ./internal/oidc/ ./internal/fold/ ./internal/cipher/projectaccess/ ./internal/cipher/config/ ./internal/cipher/natscallout/ ./internal/cipher/oauth/ ./cmd/cipherd/ 2>&1 | grep -v '^go: downloading' | cut -c1-300; echo "ADDRESS_VET_${tags:-none}_EXIT ${PIPESTATUS[0]}"; done
go -C packages/envoy test -tags testhooks -count=1 ./internal/oidc/ ./internal/fold/ ./internal/cipher/projectaccess/ ./internal/cipher/config/ ./internal/cipher/natscallout/ 2>&1 | grep -E '^ *--- FAIL|^(ok|FAIL|panic)|_test\.go:[0-9]+: ' | cut -c1-300 | tail -40; echo "ADDRESS_GO_EXIT ${PIPESTATUS[0]}"
mapfile -t M < <(git ls-files 'packages/envoy/internal/cipher/projectaccess/testdata/mutants/nats-people-*.patch' | xargs -n1 basename)
bash packages/envoy/scripts/airlock-mutants.sh "${M[@]}" 2>&1 | grep -E '^(PASS|FAIL|UNKNOWN|SKIPPED|[A-Z ]+:)' | cut -c1-260; echo "ADDRESS_FAULTS_EXIT ${PIPESTATUS[0]} of ${#M[@]}"
