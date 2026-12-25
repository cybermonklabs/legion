#!/usr/bin/env bash
set -uo pipefail
R=/work/res
mkdir -p "$R" /work/tmp /work/tools
export TMPDIR=/work/tmp
cd /work/src || exit 70
version=$(source .github/scripts/ci-tools.sh && ci_tools_field bazel version)
want=$(source .github/scripts/ci-tools.sh && ci_tools_digest bazel)
curl -sSfL -o /work/tools/bazel "https://github.com/bazelbuild/bazel/releases/download/$version/bazel-$version-linux-x86_64" || exit 70
printf '%s  /work/tools/bazel\n' "$want" | sha256sum -c - || exit 70
chmod +x /work/tools/bazel
{
	echo "nproc $(nproc)"
	echo "cgroup cpu.max $(cat /sys/fs/cgroup/cpu.max 2>/dev/null)"
	echo "cgroup memory.max $(cat /sys/fs/cgroup/memory.max 2>/dev/null)"
	echo "head $(git rev-parse HEAD)"
} > "$R/machine.txt"
/work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts > "$R/bun.log" 2>&1
labels=()
for n in 10 11 12 13 14 15 16 17 18 19 20 21 22 23 24 25 40; do
	labels+=("//packages/daemon/internal/daemon:daemon_test_shard_$n")
done
LEGION_BASE_SHA=3f670058875b23225304324b64a540573f77a738 /work/tools/bazel --output_user_root=/work/bazel-root test \
	--config=ci --nocache_test_results \
	--jobs=4 --local_resources=cpu=4 --local_resources=memory=8192 \
	--build_event_json_file="$R/bep.json" --nobuild_event_json_file_path_conversion \
	"${labels[@]}" > "$R/bazel.log" 2>&1
rc=$?
echo "$rc" > "$R/exit"
logs=$(/work/tools/bazel --output_user_root=/work/bazel-root info --config=ci bazel-testlogs 2> "$R/info.err")
for n in 10 11 12 13 14 15 16 17 18 19 20 21 22 23 24 25 40; do
	t=packages/daemon/internal/daemon/daemon_test_shard_$n
	mkdir -p "$R/testlogs/$t"
	cp -L "$logs/$t/test.log" "$logs/$t/test.xml" "$R/testlogs/$t/" 2>> "$R/copy.err"
done
/work/tools/bazel --output_user_root=/work/bazel-root shutdown > /dev/null 2>&1
(cd "$R" && find . -type f ! -name SHA256SUMS -print0 | sort -z | xargs -0 sha256sum > SHA256SUMS)
tail -25 "$R/bazel.log"
exit "$rc"
