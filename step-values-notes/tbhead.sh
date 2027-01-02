export D=$TMPDIR/impl10507 COMMIT=f4ae16b636704341f896794835b859e792ee59fd SIZE='--cpus 32 --mem 96Gi --work-disk 96Gi --deadline 5400'
for i in $(seq 1 500); do grep -q 'runs the test\|^rc ' $D/post.out 2>/dev/null && break; sleep 5; done
bash $D/runc.sh tbhead //packages/envoy/cmd/dispatch:dispatch_twobuild_previous_test
grep -hE 'took .* s of its own; cap|PASS: TestAgreementsOfTwoBuildsStand' $D/tbhead.txt | cut -c1-260
