#!/usr/bin/env bash
# people-lossout-go.sh: the three vets, the test three times, then under each planted fault
here=$(cd "$(dirname "$0")" && pwd)
T=TestDispatchRemovalAndHoldStopHTTPWithinTenSeconds
P=./internal/dispatch/access/losshttp
(cd packages/envoy && for tags in "" testhooks envoy_observation_test; do
  go vet -tags "$tags" $P ./internal/lossdispatchtest ./internal/cipher/ciphertest ./internal/cipher/oauth ./cmd/listener ./cmd/cipherd ./cmd/cipher ./scripts/testdata/revocation-probe; echo "VET_EXIT $? [$tags]"; done)
show() { grep -hE 'took its last request|took a request|last requests passed|_test\.go:[0-9]+: .*answers|^ *--- ' /tmp/gotest.log | cut -c1-300; }
run() { bash "$here/people-gotest.sh" "$@" -run "^$T\$" $P > /tmp/run.out 2>&1; local a=$?; [ -n "$QUIET" ] || grep -v '^[A-Za-z0-9+/=]*$' /tmp/run.out | cut -c1-600 | head -60; return $a; }
run -count=3; echo "GREEN_EXIT $?"; show
bash "$here/why.sh" nats-loss-eight-seconds-on-both-sides 2>&1 | tail -n 15; echo "MUTANT_EXIT ${PIPESTATUS[0]}"
p=$(find packages/envoy -path '*testdata/mutants*' -name nats-loss-note-is-only-counted.patch)
git apply "$p"; echo "PLANT_EXIT $? only-counted"; QUIET=1 run -count=1; echo "FAULT_EXIT $? only-counted"; show; git apply -R "$p"
plant() {
  python3 - "$2" "$3" "$4" <<'PY'
import sys
path, at, more = sys.argv[1:]
s = open(path).read(); assert s.count(at) == 1, s.count(at)
open(path, 'w').write(s.replace(at, at + more))
PY
  echo "PLANT_EXIT $? $1"; QUIET=1 run -count=1; echo "FAULT_EXIT $? $1"; show; git checkout -q -- "$2" 
}
plant every-token packages/envoy/internal/cipher/oauthstore/losses.go $'\tbatch.Queue(lossPlans)\n' $'\tbatch.Queue("update oauth_access_tokens set active = false")\n'
K='spend bool) (timedAnswer, time.Duration, error) {'$'\n'
plant listener-refuses-everybody packages/envoy/internal/ciphertoken/brokertoken.go "$K" $'\tif v.asksCurrentProjects {\n\t\treturn timedAnswer{}, 0, nil\n\t}\n'
plant dispatch-refuses-everybody packages/envoy/internal/ciphertoken/brokertoken.go "$K" $'\tif !v.asksCurrentProjects {\n\t\treturn timedAnswer{}, 0, nil\n\t}\n'
git status --short | head
