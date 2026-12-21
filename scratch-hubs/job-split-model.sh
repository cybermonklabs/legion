set -uo pipefail
ID=20261221081213-dispatch-model-split
D=tools/moves/registry/$ID
M=packages/envoy/internal/dispatch/model
O=/work/out
mkdir -p "$O"
mapc=$(git rev-parse HEAD)
git fetch -q --filter=blob:none --unshallow origin 2>/dev/null || git fetch -q --filter=blob:none origin
base=$(git rev-parse HEAD^) || exit 1
echo "map commit $mapc, base $base"
git config user.email scratch@example.invalid
git config user.name scratch
mkdir -p "$TMPDIR/bin"
. .github/scripts/ci-tools.sh
ci_tools_fetch bazelisk "$TMPDIR/bin/bazel" || exit 1
chmod +x "$TMPDIR/bin/bazel"
export PATH="$TMPDIR/bin:$PATH"
trap 'bazel shutdown >/dev/null 2>&1' EXIT

echo "== build legion-carry"
go -C tools build -o "$TMPDIR/bin/legion-carry" ./moves/cmd/legion-carry || exit 1
echo "== apply"
legion-carry apply "$ID"; echo "apply exit $?"
git status --porcelain | head -30
kind_tree=$(git write-tree)
echo "kind tree $kind_tree"

echo "== gazelle"
bazel run //:gazelle -- "$M"; echo "gazelle exit $?"
echo "== modules write"
(cd packages/envoy && go run ./cmd/dispatch-modules write); echo "modules write exit $?"
echo "== aggregates write"
bash bazel/tree-aggregates.sh; echo "aggregates write exit $?"
git add -A -- . ":(exclude)$D"
mkdir -p "$D/diffs"
git diff --cached --full-index "$kind_tree" > "$D/diffs/build.diff"
echo "== patch"
git diff --cached --stat "$kind_tree"
git diff --cached --name-only "$kind_tree" > "$O/patched-paths.txt"
cp "$D/diffs/build.diff" "$O/build.diff"
python3 - "$D/manifest.json" "$base" "$O/patched-paths.txt" <<'PY'
import json, sys
path, base, paths = sys.argv[1:4]
m = json.load(open(path))
m["patches"] = ["diffs/build.diff"]
m["patches_base"] = base
for p in open(paths).read().split():
    if p not in m["writes"]:
        m["writes"].append(p)
open(path, "w").write(json.dumps(m, indent=2) + "\n")
PY
cp "$D/manifest.json" "$O/manifest.json"
cat "$D/manifest.json"
git add -- "$D"
git commit -q -m 'scratch: the model split applied, with its patches'
head=$(git rev-parse HEAD)
echo "applied head $head"

echo "== registry test"
REGISTRY_MODE=head REGISTRY_HEAD_SHA=$head REGISTRY_BASE_SHA=$base go -C tools test ./moves/registry -run TestRegistryMoves -count=1 -v 2>&1 | tail -25
echo "registry exit ${PIPESTATUS[0]}"
echo "== bazel test"
bazel test --test_output=errors //:gazelle_test //$M:all; echo "bazel test exit $?"
echo "== aggregates check"
bash bazel/tree-aggregates.sh --check; echo "aggregates check exit $?"
echo "== modules check"
(cd packages/envoy && go run ./cmd/dispatch-modules check; echo "modules check exit $?"; go run ./cmd/dispatch-modules check --exact; echo "modules check --exact exit $?")
echo "== model vet"
(cd packages/envoy && go vet ./internal/dispatch/model/); echo "model vet exit $?"
echo "== clean"
git status --porcelain
echo SPLIT_MODEL_SCRATCH_COMPLETE
