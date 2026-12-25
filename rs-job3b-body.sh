go -C packages/envoy test -tags natslive -count=1 -timeout 1500s -v -run '^(TestARestartBelowTheFirstSequenceSetsEachContextAtTheFirstRetainedSource|TestAStartBelowTheFirstSequenceCopiesNothingUntilItsHeadValuesLand|TestABucketRestoreReadsEveryHeadKeyBeforeACopy|TestABucketRestoreUnderAWriterHoldStopsALiveOwnersCopiesUntilItsHeadsLand|TestAThirdRowPairOfAConfirmedRegistrationIsWrittenAsItsWitness|TestEverySourceAnUnknownStateKeepsFromAContextIsCountedContextLost|TestARestartBelowTheFirstSequenceRoutesByEachContextsHeadKey)$' ./internal/fanout/scan/ ./internal/fanout/protocol/ ./internal/fanout/router/
echo "remote-go-test: exit-new-tests $?"
for c in owner-keeps-configured-epoch rebuild-complete-at-checkpoint boundary-without-landing-wait holds-copies-on-landing context-left-out moved-as-restore no-retention-after-owner-key resume-after-kept-through landing-wait-restarts-at-takeover sync-not-resent-after-refusal activation-commits-nothing-until-rebuild-ends boundary-in-memory-only checkpoint-past-waiting boundary-stored-at-next-commit landing-wait-no-gauge landing-wait-no-alert; do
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
