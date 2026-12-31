#!/usr/bin/env bash
# newhead.sh <head> prepares everything for a head: source, patches, cases, parts. Read what it prints before goall.sh: a patch that no longer fits, a test that is gone.
set -uo pipefail
G=$(cd "$(dirname "$0")" && pwd); T=/legion/scratch/tmp/infra9586-tester-next-XAoNBp/trial; H=$1
git -C $T fetch -q --no-tags https://github.com/cybermonklabs/legion.git "+${2:-refs/heads/legion/INFRA-9586}:refs/tester/gen3" +refs/heads/main:refs/tester/main
[ "$(git -C $T rev-parse refs/tester/gen3)" = "$H" ] || echo "BAD the branch is at $(git -C $T rev-parse refs/tester/gen3)"
B=$(git -C $T merge-base $H refs/tester/main); cp $G/head $G/head.before 2>/dev/null; echo "$H $B" > $G/head; echo "head ${H:0:10} base ${B:0:10} tree $(git -C $T rev-parse "$H^{tree}" | cut -c1-10)"
git -C $G/src checkout -q -f --detach $H && git -C $G/src rev-parse --short=8 HEAD
python3 $G/mkcases.py $G/../merged-2626350e/map.json $H $B; python3 $G/mkctl.py; python3 $G/mkhis.py; python3 $G/mklate.py
for p in "cmd cmd/dispatch" "bus internal/bus"; do set -- $p; awk -F'\t' -v p=$2 '$3==p' $G/plan.tsv > $G/parts/$1.tsv; done
awk -F'\t' '$3=="internal/dispatch/outbox"' $G/plan.tsv | awk 'NR%2==1' > $G/parts/ob1.tsv; awk -F'\t' '$3=="internal/dispatch/outbox"' $G/plan.tsv | awk 'NR%2==0' > $G/parts/ob2.tsv
T1=$(grep -hoE '^func (Test\w+)\(' $G/src/packages/envoy/internal/bus/stream_batched_test.go | sed -E 's/func (\w+)\(/\1/' | paste -sd'|')
S1='TestAClientThatHasNotConnectedRefusesNoMessageForItsSize|TestAConnectedEventReportsStateWhileThePayloadReadIsHeld|TestTheMaxPayloadDiagnosticFollowsTheInstalledConnection'
printf 'internal-bus-stream-race-00\tinternal/bus\ttesthooks\trace\t^(%s)$\ninternal-bus-sizes-race-00\tinternal/bus\ttesthooks\trace\t^(%s)$\n' "$T1" "$S1" > $G/pos/extra.tsv
sed -i '/^infra-core/d' $G/pos/rest.tsv
for f in $G/parts/{bus,cmd,ob1,ob2,his1,his2}.tsv; do for l in $(cut -f1 $f); do [ -s $G/ctl/$l.patch ] || echo "NO PATCH $l"; done; done; wc -l $G/parts/{bus,cmd,ob1,ob2,his1,his2}.tsv | tail -1
python3 - $G/src/packages/envoy/internal/dispatch/outbox/batch.go $G/roll/driver.py <<'P'
import sys
s=open(sys.argv[1]).read(); code=open(sys.argv[2]).read(); a=code.index('mutated=old'); b=code.index("changed=proof/'c27-batch.go'"); exec(code[a:b],{'old':s,'sys':sys}); print('fault 27 fits')
P
