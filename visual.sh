set -u
mkdir -p /work/vis /work/cache/bz /work/cache/bt || exit 70
/work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts > /work/vis/install.txt 2>&1 || { tail -5 /work/vis/install.txt; exit 70; }
curl -fsSL -o /work/cache/bt/bazel https://github.com/bazelbuild/bazel/releases/download/8.9.0/bazel-8.9.0-linux-x86_64 || exit 70
echo "bc4b5efbaf8b1d85913fb0e6873e40e4d9b33244d30cbbbbcd1b7835d940f8fa  /work/cache/bt/bazel" | sha256sum -c || exit 70
chmod +x /work/cache/bt/bazel
B="/work/cache/bt/bazel --output_user_root=/work/cache/bz"
$B test --config=ci --jobs=8 --local_resources=cpu=7 --local_resources=memory=12000 --spawn_strategy=processwrapper-sandbox,local --nocache_test_results --noexperimental_split_coverage_postprocessing --test_output=errors //packages/dispatch:e2e_visual
rc=$?
T=$($B info bazel-testlogs 2>/dev/null)/packages/dispatch/e2e_visual
cp -rL "$T" /work/vis/ ; find /work/vis -name '*.png' | wc -l
exit $rc
