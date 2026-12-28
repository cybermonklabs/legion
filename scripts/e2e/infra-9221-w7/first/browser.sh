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
(cd packages/envoy && go run ./cmd/dispatch openapi)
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
env LEGION_BASE_SHA=$(git rev-parse HEAD) "$bin/bazel" --host_jvm_args=-Xmx3g test --config=ci --nocache_test_results --keep_going --test_output=all --build_event_json_file="$out/bep.json" --nobuild_event_json_file_path_conversion "${resources[@]}" --build_metadata=COMMIT_SHA=5aceb73bc8d377b0256ef7cd1bc32d6431463f4e --build_metadata=W7_TREE=cc0fecd0582a4ba57b24b1906e174040cc1779df //packages/dispatch:e2e_full_shard_1037 //packages/dispatch:bun_test_web_main_features_issues-across //packages/dispatch:bun_test_web_main_components_list || code=$?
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
echo W7 bazel exit=$code
df -B1 /work | tee "$out/scratch-end.txt"
printf '%s\n' "$code" > "$out/command-exit.txt"
exit "$code"
