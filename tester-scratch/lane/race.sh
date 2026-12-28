#!/usr/bin/env bash
# race.sh <count>: gcp_natslive_test <count> times over at our head and at the main it holds, side by side.
W=$(cat /legion/scratch/tmp/infra9586-tester-current); export LEGION_REMOTE_TEST_SRC_BUNDLE=off; R=$W/lane/race; mkdir -p $R
r() { "$LEGION_REMOTE_TEST" --ref $2 --class build-nosandbox-spot --cpus 8 --mem 24Gi --work-disk 64Gi --test-disk 12Gi --title "INFRA-9586 gcp_natslive_test repeated at $1" --out $R/$1.log --tail 20 --test-arg "-test.count=$3" --bazel //packages/envoy/infra/gcp:gcp_natslive_test > $R/$1.launch 2>&1; echo "exit $?" >> $R/$1.launch; }
r head a504ad61206ff6c8e1d67ac7d079a2bfba68e7d7 $1 & sleep 25; r main 62f7df400508bf675c3cc24b167e58d3fe59366a $1 & wait
for x in head main; do echo "== $x: $(tail -1 $R/$x.launch) | $(grep -oE '[0-9]{8}T[0-9]{6}Z-[0-9a-f]{12}-[0-9a-f]{4}' $R/$x.launch $R/$x.log -h | head -1)"; tr -d '\026' < $R/$x.log > $R/$x.txt; grep -aoE -- '--- (PASS|FAIL): TestClusteredNatsHubWebsocketReconnectViaConfiguredName ' $R/$x.txt | sort | uniq -c; grep -aE -- '--- FAIL: Test[A-Za-z]+ ' $R/$x.txt | awk '{print $3}' | sort | uniq -c; grep -aoE '^//[^ ]+ +(PASSED|FAILED|TIMEOUT).*' $R/$x.txt | head -2; done
