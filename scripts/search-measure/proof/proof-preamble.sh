set -euo pipefail
base=fa855bddcfaa3d2868b0f6045f0bfb3006a4cb44
base_tree=9b503bd7ebdb9bfd2c310401a5512bd75691b1df
restore_tree=49ac574aaa6a3feb8fb740476330b920380f16dd
reverse_tree=d9c9c57d3b23a0dc20cef0fe89f627fcf370154d
proof=$(mktemp -d)
test "$(git rev-parse HEAD)" = "$base"
git update-index --refresh
git diff-files --quiet
test "$(git write-tree)" = "$base_tree"
printf 'BASE %s %s\n' "$base" "$base_tree"
apply_proof() {
  git read-tree --reset -u "$base"
  git apply --index --whitespace=error "$RT_INPUTS/$1.patch"
  git diff-files --quiet
  test "$(git write-tree)" = "$2"
  printf 'CANDIDATE %s %s\n' "$1" "$2"
}
composition_tree=39e7c89eeec4948244b757efec7f19e04538e0f1
readonly digest=bc4b5efbaf8b1d85913fb0e6873e40e4d9b33244d30cbbbbcd1b7835d940f8fa
test "$(cat .bazelversion)" = 8.9.0
grep -q "digest: $digest" .github/ci-tools.yaml
for url in https://github.com/bazelbuild/bazel/releases/download/8.9.0/bazel-8.9.0-linux-x86_64 https://releases.bazel.build/8.9.0/release/bazel-8.9.0-linux-x86_64; do
  if curl -qfsSL --max-time 160 --output "$proof/bazel" "$url" && echo "$digest  $proof/bazel" | sha256sum --check; then break; fi
done
echo "$digest  $proof/bazel" | sha256sum --check
chmod 755 "$proof/bazel"
run_bazel() {
  env LEGION_BASE_SHA="$base" CI=true "$proof/bazel" --output_user_root="$proof/bazel-store" --host_jvm_args=-XX:ActiveProcessorCount=5 "$@"
}
run_bazel version
