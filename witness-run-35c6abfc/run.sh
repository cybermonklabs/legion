set -uo pipefail
# LINUX-3830's configuration of LINUX-3425's two-build writer witness: the current build is this
# checkout (legion/LINUX-3830), the earlier build is #8766's head, the witness file comes from the
# pinned legion/LINUX-3425 commit, and the inputs are shard SHARD of SHARDS of LINUX-3830's file.
out=/work/out; mkdir -p "$out"; T=/work/tmp; mkdir -p "$T"
say() { printf '%s %s\n' "$(date -u +%FT%TZ)" "$*" | tee -a "$out/status.txt"; }
PREVIOUS=bd820770ac4475b2a67483b2efa509722a8e97ec
WITNESS=17fa038b1437d9bb00e53545cd3ea037b6c3922c
EVIDENCE=2d591b7bd7e41b4d75f0e71a59e298550a93ac1d
INPUTS=witness-inputs-bd820770/witness-inputs.json
say "head=$(git rev-parse HEAD) previous=$PREVIOUS witness=$WITNESS evidence=$EVIDENCE shard=$SHARD/$SHARDS"
llvm=$T/legion-llvm
git fetch -q --depth 1 origin legion/LINUX-3830.switch-probe && git show FETCH_HEAD:packages/proof-editor/tests/zz-fetch-llvm.sh | sed "s#/tmp/legion-llvm#$llvm#g" > $T/fetch-llvm.sh
bash $T/fetch-llvm.sh > "$out/llvm.log" 2>&1; say "llvm exit $?"
export CGO_ENABLED=1 CC="$llvm/bin/clang" CXX="$llvm/bin/clang++" CGO_CXXFLAGS='-O2 -g -nostdinc++' CGO_LDFLAGS='-O2 -g -fuse-ld=lld -nostdlib++'
git fetch -q --depth 1 origin $WITNESS $EVIDENCE; say "fetch witness and evidence exit $?"
git show $WITNESS:packages/envoy/cmd/dispatch/twobuild_writer_transition_test.go > packages/envoy/cmd/dispatch/twobuild_writer_transition_test.go; say "witness file exit $? sha256 $(sha256sum packages/envoy/cmd/dispatch/twobuild_writer_transition_test.go | cut -c1-16)"
git show $EVIDENCE:$INPUTS > $T/all.json && python3 - "$T/all.json" "$T/shard.json" "$SHARD" "$SHARDS" <<'PY'
import json, sys
src, dst, k, n = sys.argv[1], sys.argv[2], int(sys.argv[3]), int(sys.argv[4])
d = json.load(open(src))
d["inputs"] = d["inputs"][k::n]
json.dump(d, open(dst, "w"), indent=1)
print("shard", k, "of", n, ":", len(d["inputs"]), "inputs:", " ".join(i["name"] for i in d["inputs"]))
PY
say "shard file exit $?"; cp $T/shard.json "$out/shard.json"
# build-dispatch-build.sh refuses an earlier build that does not descend from legion-envoy-v30.11.0
# (2026-11-13), so the clone needs the history from before that tag to HEAD and to PREVIOUS.
git fetch -q --shallow-since=2026-11-10 origin "$(git rev-parse HEAD)" $PREVIOUS '+refs/tags/legion-envoy-v30.11.0:refs/tags/legion-envoy-v30.11.0'; say "history fetch exit $?"
git merge-base --is-ancestor $PREVIOUS HEAD; say "previous is an ancestor exit $?"
git merge-base --is-ancestor legion-envoy-v30.11.0 $PREVIOUS; say "previous descends from legion-envoy-v30.11.0 exit $?"
bun install --frozen-lockfile --ignore-scripts > "$out/install.log" 2>&1; say "install exit $?"
bun packages/proof-editor/scripts/build-engine-bundle.ts > "$out/engine.log" 2>&1; say "engine bundle exit $?"
bash packages/envoy/scripts/build-dispatch-build.sh --commit $PREVIOUS --out $T/dispatch-previous > "$out/previous-build.log" 2>&1; rc=$?; say "previous build exit $rc commit $(cat $T/dispatch-previous/COMMIT 2>/dev/null)"
if [ "$rc" -ne 0 ]; then say "done: no earlier build, so no witness row runs"; (cd "$out" && find . -maxdepth 1 -type f ! -name SHA256SUMS | LC_ALL=C sort | xargs sha256sum > SHA256SUMS); exit 1; fi
cd packages/envoy
go vet -tags twobuild ./cmd/dispatch > "$out/vet.log" 2>&1; say "vet exit $?"
for row in TestAWriterChangeCrossesWhileBothBuildsServe TestAWriterChangeCrossesACutover; do
  DISPATCH_PREVIOUS_BUILD=$T/dispatch-previous DISPATCH_WRITER_TRANSITION_INPUTS=$T/shard.json \
    go test -json -tags twobuild -count=1 -timeout 90m -run "^$row\$" ./cmd/dispatch > "$out/$row.jsonl" 2> "$out/$row.stderr"
  say "$row exit $?"
done
cd /work/src 2>/dev/null || cd "$(git rev-parse --show-toplevel)"
python3 - "$out" <<'PY'
import json, sys, collections, os
out = sys.argv[1]
summary = {}
for row in ("TestAWriterChangeCrossesWhileBothBuildsServe", "TestAWriterChangeCrossesACutover"):
    path = os.path.join(out, row + ".jsonl")
    cells = {}
    outputs = collections.defaultdict(list)
    if not os.path.exists(path):
        continue
    for line in open(path):
        try:
            e = json.loads(line)
        except ValueError:
            continue
        name = e.get("Test")
        if not name:
            continue
        if e.get("Action") == "output":
            outputs[name].append(e.get("Output", ""))
        if e.get("Action") in ("pass", "fail", "skip"):
            cells[name] = e["Action"]
    leaves = {n: a for n, a in cells.items() if n.count("/") >= 3}
    by = collections.Counter(a for a in leaves.values())
    fails = sorted(n for n, a in leaves.items() if a == "fail")
    by_input = collections.Counter(n.rsplit("/", 1)[1] for n in fails)
    by_route = collections.Counter("/".join(n.split("/")[1:3]) for n in fails)
    summary[row] = {"cells": dict(by), "top": cells.get(row), "failing_by_input": dict(by_input), "failing_by_phase_route": dict(by_route)}
    with open(os.path.join(out, row + ".failures.txt"), "w") as f:
        for n in fails:
            text = "".join(outputs[n])
            f.write(f"== {n}\n{text}\n")
json.dump(summary, open(os.path.join(out, "summary.json"), "w"), indent=1)
print(json.dumps({r: {k: v for k, v in s.items() if k in ("cells", "top")} for r, s in summary.items()}))
PY
(cd "$out" && find . -maxdepth 1 -type f ! -name SHA256SUMS | LC_ALL=C sort | xargs sha256sum > SHA256SUMS)
say done
