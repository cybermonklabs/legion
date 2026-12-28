set -euo pipefail
export GITHUB_WORKSPACE=$PWD
: "${RUNNER_TEMP:?}" "${BASE:?}"
. .github/scripts/ci-tools.sh
bin=$RUNNER_TEMP/bazel-bin
mkdir -p "$bin"
ci_tools_fetch bazel "$bin/bazel"
ci_tools_fetch bazel-diff "$bin/bazel-diff"
chmod +x "$bin/bazel" "$bin/bazel-diff"
export PATH="$bin:$PATH"
head=$(git rev-parse HEAD)
TESTED_SHA=$head bash .github/actions/setup-bazel/home-rc.sh
sed -i "s#/tmp/legion-bazel#$RUNNER_TEMP/legion-bazel#" "$HOME/.bazelrc"
mkdir -p "$RUNNER_TEMP/legion-bazel/repository-cache/contents"
export LEGION_BASE_SHA=$head
repos=@go_module_proxy,@go_module_proxy_served,@go_module_proxy_go_licenses,@go_module_proxy_graph
scratch=$RUNNER_TEMP/count
mkdir -p "$scratch"
all=$RT_INPUTS/labels.txt; bound=$RT_INPUTS/bound.txt
{ echo 'set('; cat "$all"; echo ')'; } > "$scratch/all.set"
q() { { echo "$2"; cat "$scratch/all.set"; echo "$3"; } > "$scratch/$1.query"; bazel query --config=ci --noshow_progress --query_file="$scratch/$1.query" 2> "$scratch/$1.err" | LC_ALL=C sort -u > "$scratch/$1" || { tail -20 "$scratch/$1.err"; exit 1; }; sed "s/^/LIST $1 /" "$scratch/$1"; echo "TAGS $1: $(wc -l < "$scratch/$1")"; }
q every '' ''
for tag in requires-docker requires-userns exclusive local no-sandbox; do q "$tag" 'attr(tags, "\b'"$tag"'\b", ' ')'; done
{ echo 'set('; cat "$bound"; echo ')'; } > "$scratch/bound.query"
bazel cquery --config=ci --noshow_progress --keep_going --query_file="$scratch/bound.query" --output=starlark --starlark:expr='("INCOMPATIBLE " if "IncompatiblePlatformProvider" in str(providers(target)) else "compatible ") + str(target.label)' 2> "$scratch/bound.err" | LC_ALL=C sort -u | sed 's/^/LIST bound /' || tail -20 "$scratch/bound.err"
echo "TAGS DONE"
