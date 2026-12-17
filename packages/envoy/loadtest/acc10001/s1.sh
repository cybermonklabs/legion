set -uo pipefail
mkdir -p "$HOME/bin" && curl -fsSL -o "$HOME/bin/bazel" https://github.com/bazelbuild/bazelisk/releases/latest/download/bazelisk-linux-amd64 && chmod +x "$HOME/bin/bazel" || exit 70
export PATH="$HOME/bin:$PATH"
echo "common --spawn_strategy=processwrapper-sandbox,local" >> "$HOME/.bazelrc"
echo "==== REVISIONS head=$(git rev-parse HEAD) base=$(git -C "$RT_SECOND_ROOT" rev-parse HEAD)"
bazel --version
go version
date -u +%FT%TZ
echo "==== BAZEL TEST"
bazel test --config=ci --keep_going --build_tests_only --test_output=errors -- \
  //packages/envoy/cmd/listener:listener_test \
  //packages/envoy/internal/webhook:webhook_test \
  //packages/envoy/internal/bus:bus_test \
  //packages/envoy/internal/contracts:contracts_test \
  //packages/envoy/internal/topology:topology_test \
  //packages/envoy/internal/topology/realhub:realhub_test \
  //packages/envoy/topology:topology_test \
  //packages/envoy/natsgrant:natsgrant_test \
  //packages/envoy/infra/core:core_test \
  //packages/envoy/infra/topology:topology_test
rc=$?
echo "==== BAZEL TEST END rc=$rc"
date -u +%FT%TZ
echo "==== CI-LANE TESTS RUN IN listener_test (test.xml)"
x=$(bazel info bazel-testlogs 2>/dev/null)/packages/envoy/cmd/listener/listener_test/test.xml
for t in TestTheWebhookListenerStoresEachCompletedWorkflowJobOnceOnTheCILane TestACompletedWorkflowJobTheCILaneCannotStoreIsAnswered5xx TestAFullCILaneDropsItsOldestMessageAndKeepsOneCopyOfADelivery TestABodyPastTheHubsMaxPayloadIsStoredAsOneMarker TestAWebhookListenerUnderTheListenerGrantEndsItsStartNamingTheRefusal TestAListenerUsesADifferingCIStreamAsItIsAndLogsTheDifference TestAListenerWithTheCILaneUnsetPublishesWhatItPublishedBefore TestThePublishRouteRefusesDispatchAndGitHubLanes; do
  awk -v t="$t" 'index($0, "name=\"" t "\"") { print t ": " ($0 ~ /<failure|<skipped/ ? "NOT PASSED" : "listed"); found=1 } END { if (!found) print t ": ABSENT from test.xml" }' "$x"
done
echo "==== BASE RERUN: head's cmd/listener/ci_lane_test.go on the base tree"
cd "$RT_SECOND_ROOT" || exit 70
cp /work/src/packages/envoy/cmd/listener/ci_lane_test.go packages/envoy/cmd/listener/ci_lane_test.go
cd packages/envoy
go test -count=1 -timeout 25m -v -run '^TestTheWebhookListenerStoresEachCompletedWorkflowJobOnceOnTheCILane$' ./cmd/listener 2>&1 | awk '/^(=== RUN|--- |FAIL|ok |PASS)/ || /ci_lane_test.go:[0-9]+:/' | cut -c1-400
brc=${PIPESTATUS[0]}
echo "==== BASE RERUN END rc=$brc (nonzero expected at base)"
date -u +%FT%TZ
exit $rc
