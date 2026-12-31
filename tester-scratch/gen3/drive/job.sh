#!/usr/bin/env bash
# The servers of production's build roll to the checked-out release beside the listener of production's build, which stays. Then the same beside the release's own listener.
set -uo pipefail
cd "$RT_ROOT"; I=/work/tmp/mix; proof=/work/tester-proof; mkdir -p $proof /work/tmp/st /work/tmp/builds /work/tmp/bin; export TMPDIR=/work/tmp/st GOWORK=off; unset GOFLAGS
export LEGION_TEST_PG_DSN="${LEGION_TEST_PG_DSN:-$DISPATCH_TEST_DATABASE_URL}"
OLD=${OLD_BUILD:?} LISTENER=aa4eb952116edd592e90481a8c79e8a7d04e64ee NEW=$(git rev-parse HEAD) S=packages/envoy/scripts; bad=0; export OLD_COMMIT=$OLD NEW_COMMIT=$NEW CTL=/work/tmp/ctl
say() { printf 'tester: %s\n' "$*"; }
for c in $OLD $LISTENER; do git cat-file -e $c^{commit} 2>/dev/null || git fetch -q --no-tags origin $c; done
git worktree add -q --detach /work/tmp/old $OLD && git worktree add -q --detach /work/tmp/old-listener $LISTENER || exit 2
go -C /work/tmp/old/packages/envoy build -ldflags "-X main.buildCommit=$OLD" -o /work/tmp/builds/dispatch-old ./cmd/dispatch && go -C /work/tmp/old-listener/packages/envoy build -o /work/tmp/builds/listener-old ./cmd/listener &&
go -C packages/envoy build -ldflags "-X main.buildCommit=$NEW" -o /work/tmp/builds/dispatch-new ./cmd/dispatch && go -C packages/envoy build -o /work/tmp/builds/listener-new ./cmd/listener &&
cat > packages/envoy/internal/testnats/cmd/natsd/zz_tester.go <<'G'
package main

import "strings"

func withTester(config string) string {
	return strings.NewReplacer("  users = [\n", "  users = [\n    {user: tester, password: tester}\n", "auth_users: [ ", "auth_users: [ tester, ").Replace(config)
}
G
sed -i 's/\[\]byte(testnats.CalloutConfig(keys))/[]byte(withTester(testnats.CalloutConfig(keys)))/' packages/envoy/internal/testnats/cmd/natsd/main.go && grep -q withTester packages/envoy/internal/testnats/cmd/natsd/main.go &&
for e in broker=./cmd/cipherd dev-oidc-issuer=./cmd/dev-oidc-issuer agent-secrets=./cmd/cipher agent-secrets-helper=./cmd/cipher-helper natsd=./internal/testnats/cmd/natsd natsprobe=./cmd/natsprobe fixturebuckets=./internal/testnats/cmd/fixturebuckets; do go -C packages/envoy build -o /work/tmp/bin/${e%%=*} ${e#*=} || exit 3; done || { say "a build failed"; exit 2; }
D=packages/dispatch/web/dist; [ -e $D/index.html ] || { mkdir -p $D/assets; echo 'console.log("tester")' > $D/assets/index-tester01.js; printf '<!doctype html><html><head><script type="module" src="/assets/index-tester01.js"></script></head><body></body></html>' > $D/index.html; }
install -m755 $I/wrapper.sh /work/tmp/bin/dispatch
rights() { git worktree add -q --detach /work/tmp/g-$1 $2 2>/dev/null; mkdir -p /work/tmp/g-$1/packages/envoy/zzgrant; sed -e "s#NATSLAYOUT#$3#; s#WORDS#$4#g" $I/grants.go.txt > /work/tmp/g-$1/packages/envoy/zzgrant/main.go; (cd /work/tmp/g-$1/packages/envoy && go run ./zzgrant) > $proof/rights-$1.json; }
BROKER=a6f21ecaa85c703512e09d1cfa0f836143e8de73; git cat-file -e $BROKER^{commit} 2>/dev/null || git fetch -q --no-tags origin $BROKER; rights have $BROKER "" ""; rights want $NEW '"github.com/sjawhar/envoy/natslayout"' ', natslayout.StoreAccountWords()'; say "what the new release asks for, against what broker 64.9.0 gives:"; python3 $I/rights.py $proof/rights-want.json $proof/rights-have.json
rights old $OLD '"github.com/sjawhar/envoy/natslayout"' ', natslayout.StoreAccountWords()'; say "what ${OLD:0:12} asks for, against what broker 64.9.0 gives:"; python3 $I/rights.py $proof/rights-old.json $proof/rights-have.json; go -C /work/tmp/g-have/packages/envoy build -o /work/tmp/broker-64 ./cmd/cipherd || exit 2; go -C packages/envoy build -o /work/tmp/broker-new ./cmd/cipherd || exit 2
 say "built old ${OLD:0:12}, new ${NEW:0:12} and the listener of ${LISTENER:0:12}"
one() { # label listener mode
  local label=$1 log=$proof/$1-stack.log pid i; cp /work/tmp/builds/$2 /work/tmp/bin/listener; rm -rf $CTL; mkdir -p $CTL; printf %s "$TESTER_FORM" > $CTL/form; say "== $label"
  DEV_STACK_LOG_DIR=$proof/$label-logs bash $S/dev-stack.sh --callout --broker-bin ${BROKER_BIN:-/work/tmp/broker-64} --binaries /work/tmp/bin > $log 2>&1 & pid=$!
  for i in $(seq 1 600); do grep -q '^dev-stack: ready\.' $log && break; kill -0 $pid 2>/dev/null || break; sleep 1; done
  if ! grep -q '^dev-stack: ready\.' $log; then say "BAD $label: the stack did not get ready"; tail -45 $log | cut -c1-500 | sed 's/^/tester:   /'; bad=1; kill $pid 2>/dev/null; wait $pid; return; fi
  sleep 1; (
    eval "$(grep -E '^  export (DISPATCH_URL|NATS_URLS|DEV_STACK_DIR|ENVOY_URL|ENVOY_TOKEN)=' $log)"; export DISPATCH_URL NATS_URLS ENVOY_URL ENVOY_TOKEN; echo "${DISPATCH_URL##*:}" > $CTL/port
    TESTER_DSN=$(tr '\0' '\n' < $CTL/env | sed -n 's/^DATABASE_URL=//p'); export TESTER_DSN
    say "$label broker $(go version -m "$DEV_STACK_DIR/bin/broker" | grep -oE "vcs.revision=[0-9a-f]+")"; TESTER_MODE=$3 timeout 3000 python3 $I/mix.py $label; r=$?
    [ ! -e $CTL/died ] || { say "$label migrate's last lines:"; tail -5 $CTL/migrate.log | cut -c1-400 | sed 's/^/tester:   /'; say "$label Dispatch's last lines:"; tail -30 $proof/$label-logs/dispatch.log | cut -c1-500 | sed 's/^/tester:   /'; }
    [ ! -e $CTL/died ] || say "BAD $label: a build ended by itself: $(cat $CTL/died)"
    for p in dispatch listener; do say "$label $p warnings and errors:"; grep -hE 'level=(WARN|ERROR)|"level":"(WARN|ERROR)"|"severity":"(WARNING|ERROR)"' $proof/$label-logs/$p.log | sed -E 's/time=[^ ]+ //; s/"(ts|time)":"[^"]+",?//; s/[0-9a-f]{8}-[0-9a-f-]{27}/ID/g; s/mark-[0-9]+/mark/g; s/"(instance|machine_id)":"[^"]*",?//g; s/[0-9]{6,}/N/g' | cut -c1-300 | sort | uniq -c | sort -rn | head -22 | sed "s/^/tester:   $label $p /"; done
    grep -hE 'publisher hold' $proof/$label-logs/dispatch.log | sed "s/^/tester:   $label hold /" | cut -c1-300;  say "$label violations in the hub's own log: $(grep -ciE "violation" $proof/$label-logs/natsd.log)"; grep -hiE "violation" $proof/$label-logs/natsd.log | sed -E "s/^.*(Publish|Subscription|Subscribe) Violation/\1 Violation/I" | cut -c1-260 | sort | uniq -c | sort -rn | head -12 | sed "s/^/tester:   /"; say "$label sign-ins renewed (text form alone; from 70.0.0 on count name=... disconnected/reconnected in the JSON log): $(grep -c "authentication expired" $proof/$label-logs/dispatch.log) in Dispatch, $(grep -c "authentication expired" $proof/$label-logs/listener.log) in the listener"; say "$label refused by the hub: dispatch $(grep -ciE "permissions? violation" $proof/$label-logs/dispatch.log), listener $(grep -ciE "permissions? violation" $proof/$label-logs/listener.log)"; grep -hiE "permissions? violation" $proof/$label-logs/{dispatch,listener}.log | grep -oiE "violation for [^\\]*\"[^\\]*" | sort | uniq -c | sort -rn | head -12 | sed "s/^/tester:   /"; cp -r $CTL $proof/$label-ctl; rm -f $proof/$label-ctl/env; exit $r ) || bad=1
  kill $pid; wait $pid; say "$label stopped"
}
export TESTER_FORM=${TESTER_FORM:-}; one $PLAN ${LISTENER_BIN:-listener-old} $MODE
grep -rlE '_TOKEN=' $proof | xargs -r sed -i -E 's/(_TOKEN=).*/\1removed/'
say "MIXED DONE bad=$bad"; exit $bad
