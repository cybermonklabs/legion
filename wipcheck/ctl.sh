#!/usr/bin/env bash
# ctl.sh: the two controls of V5 with the TypeScript client, and the control of the restored switch case
exec 2>&1; S=packages/envoy-client/src; K=$(mktemp -d); cp $S/nats-connection.ts $S/nats-credential.ts $K/
export BROKER_TEST_DATABASE_URL="${BROKER_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}" DISPATCH_TEST_DATABASE_URL="${DISPATCH_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}"
bun install --frozen-lockfile 2>&1 | tail -1
U() { (cd packages/envoy-client; env -u AGENT -u CLAUDECODE bun test --timeout 20000 --preload @legion/test-fixtures/row-deadline src/__tests__/nats-credential-refusals.test.ts src/__tests__/nats-credential-switch.test.ts src/__tests__/nats-redial.test.ts src/__tests__/nats-refusals-shared.test.ts 2>&1 | grep -E '^\(fail|^ *[0-9]+ (pass|fail)' | sort -u | cut -c1-260); }
L() { (cd packages/envoy/cmd/cipherd; timeout 400 $K/ctl.test -test.v -test.count=1 -test.run 'TestATypeScriptHostWithAnotherList' 2>&1 | grep -E '_test\.go:[0-9]+: [^>]|^(---|PASS|FAIL|panic)' | cut -c1-300); }
back() { cp $K/nats-connection.ts $K/nats-credential.ts $S/; }
mut() { python3 - "$@" <<'PY'
import sys
p,a,b=sys.argv[1:]; s=open(p).read(); assert s.count(a)==1,(s.count(a),a); open(p,'w').write(s.replace(a,b))
PY
}
(cd packages/envoy && go test -c -o $K/ctl.test ./cmd/cipherd) || exit 1
echo "== as written"; U; L
echo "== stop dialling at the problem"; mut $S/nats-connection.ts '      failed = error;
' '      failed = error;
      if (refusal?.listHeld !== undefined) throw error;
'; U; L; back
echo "== connect anew before looking at the problem"; mut $S/nats-credential.ts 'credential.needsReconnect() && !credential.refusedNow();' 'credential.needsReconnect();'; U; L; back
echo "== a reconnect owed whatever token landed since"; mut $S/nats-credential.ts 'isWanted() && (credential.tokenGeneration() === generation || isLeftByRenewal())' 'isWanted() && (credential.tokenGeneration() >= generation || isLeftByRenewal())'; U; back
git diff --quiet -- $S && echo restored; echo ctl-done
