set -uo pipefail
mkdir -p "$HOME/bin" && curl -fsSL -o "$HOME/bin/bazel" https://github.com/bazelbuild/bazelisk/releases/latest/download/bazelisk-linux-amd64 && chmod +x "$HOME/bin/bazel" || exit 70
export PATH="$HOME/bin:$PATH"
echo "common --spawn_strategy=processwrapper-sandbox,local" >> "$HOME/.bazelrc"
echo "==== REVISIONS head=$(git rev-parse HEAD)"
bazel --version
date -u +%FT%TZ
echo "==== BAZEL TEST"
bazel test --config=ci --keep_going --build_tests_only --test_output=errors -- //packages/envoy/cmd/listener:listener_group1_test
rc=$?
echo "==== BAZEL TEST END rc=$rc"
x=$(bazel info bazel-testlogs 2>/dev/null)/packages/envoy/cmd/listener/listener_group1_test/test.xml
for t in TestThePublishRouteRefusesDispatchAndGitHubLanes; do
  awk -v t="$t" 'index($0, "name=\"" t "\"") { print t ": " ($0 ~ /<failure|<skipped/ ? "NOT PASSED" : "listed"); found=1 } END { if (!found) print t ": ABSENT from test.xml" }' "$x"
done
date -u +%FT%TZ
exit $rc
