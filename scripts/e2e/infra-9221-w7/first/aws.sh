set -euo pipefail
umask 077
out=/work/w7
mkdir -p "$out"
[[ $(git rev-parse HEAD) == 5aceb73bc8d377b0256ef7cd1bc32d6431463f4e ]]
[[ $(git rev-parse HEAD^{tree}) == bd34eabe399e4788da810be65687da1e46f02be6 ]]
git diff --exit-code HEAD
printf 'Access parent %s\n' "$(git rev-parse HEAD)" | tee "$out/source.txt"
git apply --index --binary "$RT_INPUTS/w7.patch"
[[ $(git write-tree) == cc0fecd0582a4ba57b24b1906e174040cc1779df ]]
printf 'W7 tree %s\n' "$(git write-tree)" | tee -a "$out/source.txt"
sha256sum "$RT_INPUTS/w7.patch" | tee -a "$out/source.txt"
df -B1 /work | tee "$out/scratch-start.txt"
source .github/scripts/ci-tools.sh
source bazel/full-suite.sh
bin=$RUNNER_TEMP/w7-bin
mkdir -p "$bin"
ci_tools_fetch bazel "$bin/bazel"
chmod +x "$bin/bazel"
/work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts
limits=$(full_suite_resource_args /sys/fs/cgroup)
mapfile -t resources <<< "$limits"
code=0
env LEGION_BASE_SHA=$(git rev-parse HEAD) "$bin/bazel" --host_jvm_args=-Xmx3g test --config=ci --nocache_test_results --keep_going --test_output=all --build_event_json_file="$out/aws.json" --nobuild_event_json_file_path_conversion "${resources[@]}" --build_metadata=COMMIT_SHA=5aceb73bc8d377b0256ef7cd1bc32d6431463f4e --build_metadata=W7_TREE=cc0fecd0582a4ba57b24b1906e174040cc1779df --test_filter='^TestTheDatabaseBootstrapAsRendered$' //packages/envoy/infra/aws:aws_natslive_test || code=$?
df -B1 /work | tee "$out/scratch-end.txt"
printf '%s\n' "$code" > "$out/command-exit.txt"
exit "$code"
