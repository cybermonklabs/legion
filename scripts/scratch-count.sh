set -euo pipefail
W=$(mktemp -d "${RUNNER_TEMP:-/tmp}/count.XXXXXX"); OUT=$W/sel; mkdir -p "$OUT"
# Set these two. TESTED_SHA: the merge commit that ci tested. LEGION_BASE_SHA: its first parent.
# Both stand in the env block of each step in the log of the job ci.
export TESTED_SHA=a43a7a39bec6be166eadb917ff7d8646f2cc6324 LEGION_BASE_SHA=f4fb12ba8df5e7df2ae071e65b1669d7afedf775
git fetch -q --no-tags origin "$TESTED_SHA" "$LEGION_BASE_SHA"
[[ $(git rev-parse "$TESTED_SHA^1") == "$LEGION_BASE_SHA" ]] || { echo "BASE_IS_NOT_THE_FIRST_PARENT"; exit 9; }
git checkout -q --detach "$TESTED_SHA"
[[ $(git rev-parse HEAD) == "$TESTED_SHA" ]]
echo "WORKTREE_CHANGES $(git status --porcelain | wc -l)"
git cat-file -e "$LEGION_BASE_SHA^{commit}" 2>/dev/null || git fetch -q --no-tags --depth=1 origin "$LEGION_BASE_SHA"
git cat-file -e "$LEGION_BASE_SHA^{commit}"
echo "PIN tested=$TESTED_SHA tree=$(git rev-parse HEAD^{tree}) base=$LEGION_BASE_SHA base_tree=$(git rev-parse $LEGION_BASE_SHA^{tree})" | tee "$OUT/pins.txt"
export RUNNER_TEMP=${RUNNER_TEMP:-/work/rt}; mkdir -p "$RUNNER_TEMP/bin"
export GITHUB_WORKSPACE=$PWD
source .github/scripts/ci-tools.sh
ci_tools_fetch bazel "$RUNNER_TEMP/bin/bazel"; ci_tools_fetch bazel-diff "$RUNNER_TEMP/bin/bazel-diff"
chmod +x "$RUNNER_TEMP/bin/"*
export PATH="$RUNNER_TEMP/bin:$PATH"; bazel_bin=$RUNNER_TEMP/bin/bazel
export HOME=$W/home; mkdir -p "$HOME"
bash .github/actions/setup-bazel/home-rc.sh
sed -i "s#/tmp/legion-bazel#$W/home/legion-bazel#" "$HOME/.bazelrc"
python3 -I - "$PWD/bazel/stage-change-base.py" "$LEGION_BASE_SHA" "$RUNNER_TEMP/change-base" <<'PY'
from pathlib import Path
import runpy, sys
runpy.run_path(sys.argv[1])["stage"](Path.cwd(), sys.argv[2], Path(sys.argv[3]), True, None)
PY
export LEGION_BASE_SNAPSHOTS="$RUNNER_TEMP/change-base"
scratch=$(mktemp -d "$RUNNER_TEMP/bazel-diff.XXXXXXXX"); base_tree=$scratch/base
shared=$(python3 .github/scripts/ci-selection-inputs.py shared "$LEGION_BASE_SHA" "$TESTED_SHA")
echo "SHARED [$shared]" | tee -a "$OUT/pins.txt"
# ci takes every target, and not a selection, in these cases.
[[ -z "$shared" ]] || echo "SELECT_ALL shared input changed" | tee -a "$OUT/pins.txt"
[[ $(git show "$LEGION_BASE_SHA:.bazelversion") == "$(<.bazelversion)" ]] || echo "SELECT_ALL Bazel version changed" | tee -a "$OUT/pins.txt"
git fetch -q --no-tags origin f4fb12ba8df5e7df2ae071e65b1669d7afedf775 77b936f30136b3dde62bc2729519e20e487fa1db a43a7a39bec6be166eadb917ff7d8646f2cc6324
mkdir -p "$W/home/legion-bazel"
hashes() {
  local c=$1 out=$2; shift 2
  local w=$scratch/w-${c:0:10} o=$scratch/o-${c:0:10}
  git worktree add --quiet --detach "$w" "$c"
  bazel-diff generate-hashes --workspacePath "$w" --bazelPath "$bazel_bin" --bazelStartupOptions=--batch --bazelStartupOptions="--output_base=$o" --fineGrainedHashExternalRepos=@go_module_proxy,@go_module_proxy_served,@go_module_proxy_go_licenses,@go_module_proxy_graph --bazelCommandOptions=--config=ci --partialGraph "$@" "$out"
  git worktree remove --force "$w"; chmod -R u+w "$o"; rm -rf "$o"
}
trap 'cd "$OUT"; tar -czf "$W/g.tgz" *.txt; echo BEGIN_B64; base64 -w 200 "$W/g.tgz"; echo END_B64; echo COUNT_DONE' EXIT
base_now=
pair() {
  local n=$1 b=$2 h=$3
  if [[ $b != "$base_now" ]]; then hashes "$b" "$scratch/base.json"; base_now=$b; fi
  hashes "$h" "$scratch/$n.json" --baseHashes "$scratch/base.json" --partialGraphRebuildPattern go.mod,go.sum,go.work.sum
  bazel-diff get-impacted-targets --startingHashes "$scratch/base.json" --finalHashes "$scratch/$n.json" --targetType Rule --output "$OUT/$n.raw"
  sed -E 's/^@@?//' "$OUT/$n.raw" | LC_ALL=C sort -u > "$OUT/$n.txt"
  echo "VARIANT $n $(wc -l < "$OUT/$n.txt") $(git diff --shortstat "$b" "$h")"
}
pair part_b f4fb12ba8df5e7df2ae071e65b1669d7afedf775 77b936f30136b3dde62bc2729519e20e487fa1db
pair part_c f4fb12ba8df5e7df2ae071e65b1669d7afedf775 a43a7a39bec6be166eadb917ff7d8646f2cc6324
git checkout -q --detach "$TESTED_SHA"
bazel query --config=ci --noshow_progress --keep_going 'kind(rule, //...)' --output=streamed_jsonproto --proto:output_rule_attrs=size,tags --noproto:default_values --noproto:locations > "$OUT/graph.jsonl" 2> "$OUT/graph.err" || { echo "GRAPH_EXIT $?"; tail -3 "$OUT/graph.err"; }
bazel query --config=ci --noshow_progress 'kind("_test rule", //...)' --output=streamed_jsonproto --proto:output_rule_attrs=size,tags --noproto:locations > "$OUT/tests.jsonl"
python3 - "$OUT" <<'PY'
import json,sys
o=sys.argv[1]; n=0
with open(o+'/edges.txt','w') as w:
    for l in open(o+'/graph.jsonl'):
        r=json.loads(l).get('rule')
        if r: n+=1; w.write('\t'.join([r['name'],r['ruleClass'],' '.join(r.get('ruleInput',[])),' '.join(r.get('ruleOutput',[]))])+'\n')
with open(o+'/sizes.txt','w') as w:
    for l in open(o+'/tests.jsonl'):
        r=json.loads(l).get('rule')
        if r:
            a={x['name']:x for x in r.get('attribute',[])}
            w.write(r['name'].lstrip('@')+'\t'+a.get('size',{}).get('stringValue','')+'\t'+','.join(a.get('tags',{}).get('stringListValue',[]))+'\n')
print('GRAPH_RULES',n)
PY
