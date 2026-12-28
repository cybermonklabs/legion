set -euo pipefail
umask 077
out=/work/w7
mkdir -p "$out"
[[ $(git rev-parse HEAD) == 0877b5197195f111da3adfa9670a4656215b43cb ]]
[[ $(git rev-parse HEAD^{tree}) == 38e3800ed7314edf505081a0fb5c875a4954b44f ]]
git diff --exit-code HEAD
printf 'Access parent %s\n' "$(git rev-parse HEAD)" | tee "$out/source.txt"
git apply --index --binary "$RT_INPUTS/w7.patch"
[[ $(git write-tree) == 7397625d586cc7c863dcd04e6cdcd37f4b7248d7 ]]
printf 'W7 tree %s\n' "$(git write-tree)" | tee -a "$out/source.txt"
sha256sum "$RT_INPUTS/w7.patch" | tee -a "$out/source.txt"
git apply --index --binary "$RT_INPUTS/behavior.patch"
[[ $(git write-tree) == 7a3becce7725de07981239b67ab93d50286182a3 ]]
printf "W7 browser treatment tree %s\n" "$(git write-tree)" | tee -a "$out/source.txt"
sha256sum "$RT_INPUTS/behavior.patch" | tee -a "$out/source.txt"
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
env LEGION_BASE_SHA=$(git rev-parse HEAD) "$bin/bazel" --host_jvm_args=-Xmx3g test --config=ci --test_env=DISPATCH_BOARD_SCALE=after --nocache_test_results --keep_going --test_output=all --build_event_json_file="$out/bep.json" --nobuild_event_json_file_path_conversion "${resources[@]}" --build_metadata=COMMIT_SHA=0877b5197195f111da3adfa9670a4656215b43cb --build_metadata=W7_TREE=7a3becce7725de07981239b67ab93d50286182a3 //packages/dispatch:e2e_full_shard_1037 //packages/dispatch:bun_test_web_main_features_issues-across //packages/dispatch:bun_test_web_main_components_list || code=$?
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
printf 'OpenAPI check exit=%s\n' "$schema_exit"
echo W7 bazel exit=$code
if ((schema_exit != 0)); then code=$schema_exit; fi
df -B1 /work | tee "$out/scratch-end.txt"
printf '%s\n' "$code" > "$out/command-exit.txt"
exit "$code"
