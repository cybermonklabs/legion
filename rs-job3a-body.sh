go -C packages/envoy test -tags natslive -count=1 -timeout 1500s -v -run '^(TestARestartBelowTheFirstSequenceSetsEachContextAtTheFirstRetainedSource|TestAStartBelowTheFirstSequenceCopiesNothingUntilItsHeadValuesLand|TestABucketRestoreReadsEveryHeadKeyBeforeACopy|TestABucketRestoreUnderAWriterHoldStopsALiveOwnersCopiesUntilItsHeadsLand|TestAThirdRowPairOfAConfirmedRegistrationIsWrittenAsItsWitness|TestEverySourceAnUnknownStateKeepsFromAContextIsCountedContextLost|TestARestartBelowTheFirstSequenceRoutesByEachContextsHeadKey)$' ./internal/fanout/scan/ ./internal/fanout/protocol/ ./internal/fanout/router/
echo "remote-go-test: exit-new-tests $?"
for c in start-reads-no-head-key head-in-force-before-its-record unknown-until-ignores-its-record unknown-state-not-counted start-copies-before-landing start-wait-restarts-at-takeover bucket-restore-reads-no-head-key bucket-restore-not-read-after-hold witness-not-written router-view-not-set-at-start landed-without-sync retention-from-no-message stale-loss-as-kept family-by-follow sender-notice-bypass-current sender-notice-holds-source router-keeps-checkpoint-below-first; do
	p=packages/envoy/internal/fanout/controls/$c.patch
	cmd=$(grep -m1 -E '^  (GOWORK=off )?go -C' "$p" | sed 's/^  //')
	echo "remote-go-test: control $c: $cmd"
	if ! git apply "$p"; then
		echo "remote-go-test: control $c does not apply"
		continue
	fi
	bash -c "$cmd" >/tmp/ctl.log 2>&1
	st=$?
	grep -E '^\s*--- (FAIL|PASS)|^(ok|FAIL)|panic:|_test\.go:[0-9]+:|timed out' /tmp/ctl.log | head -25
	echo "remote-go-test: control $c exit $st"
	git apply -R "$p"
done
