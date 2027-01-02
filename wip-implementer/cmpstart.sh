#!/bin/bash
cd "$(dirname "$0")"
(flock 9; GOTOOLCHAIN=auto go -C cmp/packages/envoy vet -tags testhooks ./internal/dispatch/api/tests/closeprobe/) 9>build.lock || { echo PROBE-RED; exit 1; }
echo PROBE-OK
git -C cmp add -A packages scratch-compare && git -C cmp commit -q -m 'test: scratch, the comparison of closes copies the old events and judges its rows; never to merge (INFRA-10403)' -m 'Omp-Session: 01a2d0e3-087c-73f5-b1e0-4a01cf1bb545
Legion-Role: implementer' || exit 1
C=$(git -C cmp rev-parse HEAD); echo "$C" > heads.cmp
git -C cmp push -f origin HEAD:refs/heads/legion/INFRA-10403-order-compare 2>&1 | tail -1
"$LEGION_REMOTE_TEST" --ref $C $(cat inputs.cmp) --sh 'bash scratch-compare/run.sh' --request-limits --class build-timing-n4d --cpus 6 --mem 24Gi --postgres-cpus 4 --postgres-mem 15Gi --postgres-data-disk 60Gi --postgres-setting fsync=on --postgres-setting full_page_writes=on --postgres-setting synchronous_commit=on --postgres-setting shared_buffers=4GB --artifacts /work/compare --deadline 9000 --expect-secs 5400 --tail 200 --out $PWD/rt-compare-6.log > rt-compare-6.client 2>&1
echo "compare exit $? at $C"; tr -d '\026' < rt-compare-6.client | tail -5 | cut -c1-250; tail -60 rt-compare-6.log | cut -c1-250
