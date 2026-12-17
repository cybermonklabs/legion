set -uo pipefail
mkdir -p "$HOME/bin" && curl -fsSL -o "$HOME/bin/bazel" https://github.com/bazelbuild/bazelisk/releases/latest/download/bazelisk-linux-amd64 && chmod +x "$HOME/bin/bazel" || exit 70
export PATH="$HOME/bin:$PATH"
echo "common --spawn_strategy=processwrapper-sandbox,local" >> "$HOME/.bazelrc"
echo "==== REVISIONS head=$(git rev-parse HEAD) "
bazel --version
date -u +%FT%TZ
echo "==== BAZEL TEST"
bazel test --config=ci --keep_going --build_tests_only --test_output=errors -- \
  //packages/envoy/cmd/listener:listener_test //packages/envoy/cmd/listener:listener_group1_test \
  //packages/envoy/internal/topology:topology_test \
  //packages/envoy/internal/topology/realhub:realhub_test \
  //packages/envoy/topology:topology_test \
  //packages/envoy/infra/topology:topology_test
rc=$?
echo "==== BAZEL TEST END rc=$rc"
date -u +%FT%TZ
logs=$(bazel info bazel-testlogs 2>/dev/null)
for t in TestTheWebhookListenerStoresEachWorkflowJobOnceOnTheCILane TestAWorkflowJobTheCILaneCannotStoreIsAnswered5xx TestAWebhookListenerUnderTheListenerGrantEndsItsStartNamingTheRefusal TestAListenerUsesADifferingCIStreamAsItIsAndLogsTheDifference TestAListenerWithTheCILaneUnsetPublishesWhatItPublishedBefore; do
  awk -v t="$t" 'index($0, "name=\"" t "\"") { print "listener_test " t ": " ($0 ~ /<failure|<skipped/ ? "NOT PASSED" : "listed"); f=1 } END { if (!f) print "listener_test " t ": ABSENT" }' "$logs/packages/envoy/cmd/listener/listener_test/test.xml"
done
echo "==== START TESTS (ci_lane_start_test.go, create_test.go) in test.xml"
for name in $(sed -n 's/^func \(Test[A-Za-z0-9_]*\)(.*/\1/p' packages/envoy/cmd/listener/ci_lane_start_test.go); do
  for x in "$logs"/packages/envoy/cmd/listener/listener_test/test.xml "$logs"/packages/envoy/cmd/listener/listener_group1_test/test.xml; do
    awk -v t="$name" -v x="$x" 'index($0, "name=\"" t "\"") { print x ": " t ": " ($0 ~ /<failure|<skipped/ ? "NOT PASSED" : "listed") }' "$x"
  done
done
for name in $(sed -n 's/^func \(Test[A-Za-z0-9_]*\)(.*/\1/p' packages/envoy/internal/topology/create_test.go); do
  awk -v t="$name" 'index($0, "name=\"" t "\"") { print "internal/topology " t ": " ($0 ~ /<failure|<skipped/ ? "NOT PASSED" : "listed"); f=1 } END { if (!f) print "internal/topology " t ": ABSENT" }' "$logs/packages/envoy/internal/topology/topology_test/test.xml"
done
exit $rc
