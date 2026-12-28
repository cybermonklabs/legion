set -euo pipefail
umask 077
out=/work/w7
mkdir -p "$out"
[[ $(git rev-parse HEAD) == 9b79388431f8951b42a87f7a585f4ce8e85188b9 ]]
[[ $(git rev-parse HEAD^{tree}) == b8ca4e2ff836ecffc07dcad9a81ebba27bb7e1e2 ]]
git diff --exit-code HEAD
printf 'Access parent %s\n' "$(git rev-parse HEAD)" | tee "$out/source.txt"
git apply --index --binary "$RT_INPUTS/w7.patch"
[[ $(git write-tree) == c2929d22f6beeed810ff64e51169f0a9c6a31ebf ]]
printf 'W7 tree %s\n' "$(git write-tree)" | tee -a "$out/source.txt"
sha256sum "$RT_INPUTS/w7.patch" | tee -a "$out/source.txt"
df -B1 /work | tee "$out/scratch-start.txt"
schema_exit=0
(cd packages/envoy && go run ./cmd/dispatch openapi --check) 2>&1 | tee "$out/schema-check.log" || schema_exit=$?
(cd packages/envoy && go run ./cmd/dispatch openapi)
git add -- packages/contracts/schemas
printf 'Browser generated tree %s\n' "$(git write-tree)" | tee -a "$out/source.txt"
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
env LEGION_BASE_SHA=$(git rev-parse HEAD) "$bin/bazel" --host_jvm_args=-Xmx3g test --config=ci --test_env=DISPATCH_BOARD_SCALE=after --nocache_test_results --keep_going --test_output=all --build_event_json_file="$out/bep.json" --nobuild_event_json_file_path_conversion "${resources[@]}" --build_metadata=COMMIT_SHA=9b79388431f8951b42a87f7a585f4ce8e85188b9 --build_metadata=W7_TREE=c2929d22f6beeed810ff64e51169f0a9c6a31ebf //packages/dispatch:e2e_full_shard_1037 //packages/dispatch:bun_test_web_main_features_issues-across //packages/dispatch:bun_test_web_main_components_list || code=$?
python3 - "$out" <<'PY'
import pathlib,json,sys,shutil,urllib.parse
out=pathlib.Path(sys.argv[1])
for line in (line for name in ('bep.json',) for line in (out/name).open()):
    e=json.loads(line)
    if 'testResult' not in e:continue
    label=e['id']['testResult']['label'].split(':')[-1]
    for x in e['testResult'].get('testActionOutput',[]):
        name=x.get('name','')
        if name in ('test.log','test.xml') or name.endswith(('.ran.jsonl','.selection.jsonl','playwright-report.json','-1037.zip')):
            src=pathlib.Path(urllib.parse.unquote(urllib.parse.urlparse(x['uri']).path))
            print('captured',label,src.name,src.stat().st_size)
            shutil.copyfile(src,out/(label+'-'+src.name))
PY
python3 - "$out" <<'PY' || code=$?
import json,pathlib,sys,xml.etree.ElementTree as ET
out=pathlib.Path(sys.argv[1])
boards=[line.split("BOARD_SCALE ",1)[1] for path in out.glob("*test.log")
        for line in path.read_text().splitlines() if "BOARD_SCALE {" in line]
assert len(boards)==1, f"expected one executed Board scale receipt, found {len(boards)}"
board=json.loads(boards[0]); print(json.dumps(board,indent=2))
assert board['mode']=='after' and board['records']==9608 and board['listReads']==9
node=ET.parse(out/'e2e_full_shard_1037-test.xml')
scale=[x for x in node.iter('testcase') if x.get('name','')=='an INFRA-sized Board first load']
assert len(scale)==1 and all(not list(x) or all(child.tag=='system-out' for child in x) for x in scale), 'Board scale did not pass'
(out/'board-scale.json').write_text(json.dumps(board,indent=2)+'\n')
PY
printf 'OpenAPI check exit=%s\n' "$schema_exit"
echo W7 bazel exit=$code
if ((schema_exit != 0)); then code=$schema_exit; fi
df -B1 /work | tee "$out/scratch-end.txt"
printf '%s\n' "$code" > "$out/command-exit.txt"
exit "$code"
