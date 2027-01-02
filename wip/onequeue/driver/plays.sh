#!/bin/bash
# runs in the pod: puts each play behind its tree's own test file and prints its PLAY lines; then runs the named rows
H=$(pwd); O=$(mktemp -d)
for T in $H $RT_SECOND_ROOT; do (cd $T && /work/bin/rt-npm-cache bun install --frozen-lockfile > $O/install.log 2>&1) || { tail -20 $O/install.log; exit 1; }; done
one() { # tree name dir file play
  local c=$1/$3/$(dirname $4)/zz-play-$5.test.ts l=$O/$2-$5.log
  cat $1/$3/$4 $DRV/$5.append.ts > $c
  local n=$(grep -o 'describe("ENTRY[0-9A-Z]*' $DRV/$5.append.ts | head -1 | sed 's/describe("//')
  (cd $1/$3 && timeout 600 bun test --timeout 60000 $(dirname $4)/zz-play-$5.test.ts -t "$n" > $l 2>&1); echo "== $2 $5 exit $?"; rm -f $c
  grep -vE '^\(skip\)|^ *at |^$' $l | cut -c1-2500 | tail -120
}
rows() { # tree name dir file pattern
  local l=$O/$2-$(echo $4 | tr / _).log
  (cd $1/$3 && timeout 900 bun test --timeout 60000 --preload @legion/test-fixtures/row-deadline $4 -t "$5" > $l 2>&1); echo "== $2 $4 [$5] exit $?"
  grep -E "^\((pass|fail)\)|^ *[0-9]+ (pass|fail)|^error" $l | cut -c1-330
}
for T in $H:head ${RT_SECOND_ROOT:+$RT_SECOND_ROOT:main}; do
  t=${T%:*}; n=${T#*:}; echo "#### $n $(git -C $t rev-parse HEAD)"
  one $t $n packages/claude-envoy tests/harness-two-processes.test.ts e5
  one $t $n packages/claude-envoy tests/claude-native-mail.test.ts l3
  one $t $n packages/claude-envoy tests/claude-native-mail.test.ts e10c
  one $t $n packages/pi-envoy src/host-records-unsubscribe.test.ts e10
  one $t $n packages/pi-envoy extensions/harness-rows.test.ts e25
  rows $t $n packages/pi-envoy extensions/session-switch.test.ts "the topics of a running subagent"
  rows $t $n packages/pi-envoy extensions/envoy.test.ts "role-bound subscription of a topic|a topic a plugin's subscription is registering"
  rows $t $n packages/claude-envoy tests/harness-two-processes.test.ts "a topic that one process leaves and the other one is asked for"
  rows $t $n packages/claude-envoy tests/claude-native-mail.test.ts "an unsubscribe does not undo that another process followed"
done
