#!/bin/bash
# runs in the pod: the plays of an old request on each host, then the whole files that carry out a person's request
H=$(pwd); O=$(mktemp -d)
/work/bin/rt-npm-cache bun install --frozen-lockfile > $O/install.log 2>&1 || { tail -20 $O/install.log; exit 1; }
one() { # dir file play
  local c=$1/$(dirname $2)/zz-play-$3.test.ts n l=$O/$3.log
  cat $1/$2 $DRV/$3.append.ts > $c
  n=$(grep -o 'describe("ENTRY[0-9A-Z]*' $DRV/$3.append.ts | head -1 | sed 's/describe("//')
  (cd $1 && timeout 600 bun test --timeout 60000 $(dirname $2)/zz-play-$3.test.ts -t "$n" > $l 2>&1); echo "== $3 exit $?"; rm -f $c
  grep -vE '^\(skip\)|^ *at |^$' $l | cut -c1-1500 | tail -80
}
F=0
file() { # dir file
  local l=$O/$(echo $2 | tr / _).log c
  (cd $1 && timeout 1500 bun test --timeout 60000 --preload @legion/test-fixtures/row-deadline $2 > $l 2>&1); c=$?; [ $c = 0 ] || F=1
  echo "== $1 $2 exit $c"; grep -E "^\(fail\)|^ *[0-9]+ (pass|fail)|^error" $l | cut -c1-330
}
echo "#### $(git rev-parse HEAD)"
one packages/pi-envoy src/host-records-unsubscribe.test.ts e10t
one packages/claude-envoy tests/claude-native-mail.test.ts e10u
file packages/envoy-client src/host/removals.test.ts
file packages/pi-envoy src/host-records-unsubscribe.test.ts
file packages/claude-envoy tests/claude-native-mail.test.ts
file packages/claude-envoy tests/harness-two-processes.test.ts
exit $F
