#!/usr/bin/env bash
# Scratch, never merged: bazel-diff between base B and head H as ci.yaml's selection step runs it,
# keeping both hash files and each impacted target's distance, and queries that show why the
# toolchain-side targets moved.
set -uo pipefail
B=$1 H=$2
out=/work/x
mkdir -p "$out"
root=$PWD
w=${RUNNER_TEMP:?}
# shellcheck source=.github/scripts/ci-tools.sh
. .github/scripts/ci-tools.sh
bin=$w/sel-bin
mkdir -p "$bin"
ci_tools_fetch bazelisk "$bin/bazel" || exit 3
chmod +x "$bin/bazel"
digest=$(ci_tools_digest bazel)
version=$(ci_tools_field bazel version)
home=$w/sel-bazelisk
mkdir -p "$home/downloads/sha256/$digest/bin" "$home/downloads/metadata/bazelbuild"
ci_tools_fetch bazel "$home/downloads/sha256/$digest/bin/bazel" || exit 3
chmod +x "$home/downloads/sha256/$digest/bin/bazel"
printf '%s' "$digest" > "$home/downloads/metadata/bazelbuild/bazel-$version-linux-x86_64"
ci_tools_fetch bazel-diff "$bin/bazel-diff" || exit 3
chmod +x "$bin/bazel-diff"
export BAZELISK_HOME=$home BAZELISK_VERIFY_SHA256=$digest PATH=$bin:$PATH
TESTED_SHA=$H bash .github/actions/setup-bazel/home-rc.sh || exit 3
cat "$HOME/.bazelrc"
git -C "$root" worktree add --quiet --detach $w/base "$B" || exit 3
git -C "$root" worktree add --quiet --detach $w/head "$H" || exit 3
bazel_bin=$(command -v bazel)
bazel-diff generate-hashes --help > "$out/generate-hashes-help.txt" 2>&1
bazel-diff get-impacted-targets --help > "$out/get-impacted-help.txt" 2>&1
edges=()
grep -q -- '--depEdgesFile' "$out/generate-hashes-help.txt" && edges=(--depEdgesFile "$out/head-edges.json")
echo "bazel-diff generate-hashes base: start $(date -u +%T)"
bazel-diff generate-hashes --workspacePath $w/base --bazelPath "$bazel_bin" \
  --bazelStartupOptions=--batch --bazelStartupOptions=--output_base=$w/base-output \
  --bazelCommandOptions=--config=ci --partialGraph "$out/base.json" > "$out/base.log" 2>&1
echo "base exit $? at $(date -u +%T)"
bazel-diff generate-hashes --workspacePath $w/head --bazelPath "$bazel_bin" \
  --bazelStartupOptions=--output_base=$w/head-output \
  --bazelCommandOptions=--config=ci --partialGraph --baseHashes "$out/base.json" \
  --partialGraphRebuildPattern go.mod,go.sum,go.work.sum "${edges[@]}" "$out/head.json" > "$out/head.log" 2>&1
echo "head exit $? at $(date -u +%T)"
bazel-diff get-impacted-targets --startingHashes "$out/base.json" --finalHashes "$out/head.json" \
  --targetType Rule --output "$out/impacted.txt" > "$out/impacted.log" 2>&1
echo "impacted exit $?: $(wc -l < "$out/impacted.txt") rules"
if ((${#edges[@]})); then
  bazel-diff get-impacted-targets --startingHashes "$out/base.json" --finalHashes "$out/head.json" \
    --depEdgesFile "$out/head-edges.json" --output "$out/impacted-distances.json" > "$out/impacted-distances.log" 2>&1
  echo "distances exit $?"
fi
python3 - "$out/base.json" "$out/head.json" > "$out/changed.txt" <<'PY'
import json, sys
base, head = (json.load(open(p)) for p in sys.argv[1:3])
def split(v):
    v = v if isinstance(v, str) else json.dumps(v, sort_keys=True)
    kind, _, rest = v.partition('#') if '#' in v else ('', '', v)
    overall, _, direct = rest.partition('~')
    return kind, overall, direct
changed = [k for k in head if k in base and head[k] != base[k]]
added = [k for k in head if k not in base]
removed = [k for k in base if k not in head]
direct = [k for k in changed if split(head[k])[2] and split(head[k])[2] != split(base[k])[2]]
print(f"targets base {len(base)} head {len(head)} changed {len(changed)} added {len(added)} removed {len(removed)} direct-changed {len(direct)}")
print("== direct-changed"); print("\n".join(sorted(direct)[:400]))
print("== added"); print("\n".join(sorted(added)[:200]))
print("== removed"); print("\n".join(sorted(removed)[:200]))
ext = sorted(k for k in changed if k.startswith('@') or k.startswith('//external'))
print(f"== changed external {len(ext)}"); print("\n".join(ext[:300]))
PY
head -c 2000 "$out/changed.txt"; echo
cd $w/head || exit 3
for t in //bazel/nats:server //bazel/tools:zig_lib //bazel/bun:typescript; do
  bazel --output_base=$w/head-output query --config=ci --output=build "$t" > "$out/build-${t//[\/:]/_}.txt" 2>&1
  bazel --output_base=$w/head-output query --config=ci "somepath($t, //tools/quality/internal/tools:*)" > "$out/somepath-${t//[\/:]/_}.txt" 2>&1
  echo "$t somepath to tools/quality/internal/tools: $(tr '\n' ' ' < "$out/somepath-${t//[\/:]/_}.txt" | cut -c1-600)"
done
bazel --output_base=$w/head-output shutdown
