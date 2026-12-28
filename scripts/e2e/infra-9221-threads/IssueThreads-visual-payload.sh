set -euo pipefail
out=/work/out/w15
mkdir -p "$out"
test "$(git rev-parse HEAD)" = 7e3d551c2762eddc58fb9c02969a77d41f10ca1e
git update-index --refresh
stage() {
  git apply --index "$RT_INPUTS/$1.patch"
  actual=$(git write-tree)
  printf '%s\t%s\n' "$1" "$actual" | tee -a "$out/trees.tsv"
  test "$actual" = "$2"
}
stage threads-alone cc55e66da0412773e830f224b8b42d29e6fe21e1
stage add-plan 466f054d04c1117dc7f660db5564806ba2fd8e97
stage join 065892c180d670f6bef777f7ef76eb15e73bd700
stage fix 7f781710d3b965b7e1c44101b184faf044d7cc30
stage without-tabs 39c3e274b0452c9df530f9a0ae91ad56b8dc0af8
git diff --name-only 39c3e274b0452c9df530f9a0ae91ad56b8dc0af8 7f781710d3b965b7e1c44101b184faf044d7cc30 | tee "$out/pictures.txt"
test "$(wc -l < "$out/pictures.txt")" = 18
test "$(grep -c '^packages/dispatch/e2e/__screenshots__/.*[.]png$' "$out/pictures.txt")" = 18
curl --fail --silent --show-error --location https://releases.bazel.build/8.9.0/release/bazel-8.9.0-linux-x86_64 -o /work/tmp/bazel
printf '%s\n' 'bc4b5efbaf8b1d85913fb0e6873e40e4d9b33244d30cbbbbcd1b7835d940f8fa  /work/tmp/bazel' | sha256sum -c -
chmod +x /work/tmp/bazel
/work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts
run() {
  phase=$1
  shift
  status=0
  env LEGION_BASE_SHA=7e3d551c2762eddc58fb9c02969a77d41f10ca1e CI=true GITHUB_ACTIONS=true /work/tmp/bazel --host_jvm_args=-Xmx3072m test --config=ci --keep_going --nocache_test_results --jobs=8 --local_resources=cpu=8 --test_output=errors --build_event_json_file="$out/$phase.bep.json" --nobuild_event_json_file_path_conversion --nozip_undeclared_test_outputs --local_test_jobs=2 "$@" || status=$?
  printf '%s\t%d\n' "$phase" "$status" | tee -a "$out/exit.tsv"
  python3 - "$out" "$phase" <<'PY'
import json,shutil,sys
from pathlib import Path
from urllib.parse import unquote,urlsplit
out=Path(sys.argv[1]); phase=sys.argv[2]; verdicts={}
for line in (out/f'{phase}.bep.json').open():
    row=json.loads(line)
    if 'testResult' not in row:
        continue
    label=row['id']['testResult']['label']; result=row['testResult']
    dest=out/phase/label.split(':')[-1]; dest.mkdir(parents=True,exist_ok=True)
    verdicts[label]=result['status']
    for spec in result['testActionOutput']:
        file=Path(unquote(urlsplit(spec.get('uri','')).path))
        if spec['name'] in ('test.log','test.xml') and file.is_file():
            shutil.copyfile(file,dest/spec['name'])
            if spec['name']=='test.log' and (file.parent/'test.outputs').is_dir():
                shutil.copytree(file.parent/'test.outputs',dest/'test.outputs',dirs_exist_ok=True)
(out/f'{phase}.json').write_text(json.dumps(verdicts,indent=2)+'\n'); print(phase,verdicts)
PY
}
run old-pictures //packages/dispatch:e2e_visual
git apply --index -R "$RT_INPUTS/without-tabs.patch"
test "$(git write-tree)" = 7f781710d3b965b7e1c44101b184faf044d7cc30
run combined //packages/dispatch:e2e_visual //packages/dispatch:route_budget_test //packages/dispatch:typecheck_app //packages/dispatch:typecheck_e2e //packages/dispatch:typecheck_test
python3 - "$out" <<'PY'
import json,sys
from pathlib import Path
path=Path(sys.argv[1]); prefix='//packages/dispatch:'
old=json.loads((path/'old-pictures.json').read_text()); new=json.loads((path/'combined.json').read_text())
failed=path/'old-pictures/e2e_visual/test.log'
assert old.get(prefix+'e2e_visual')=='FAILED' and failed.is_file(), 'the old-picture control did not produce a test result'
log=failed.read_text()
assert 'issue-plan' in log and ('pixels' in log or 'screenshot' in log), 'the old-picture control did not show the expected picture mismatch'
expected={prefix+name for name in ('e2e_visual','route_budget_test','typecheck_app','typecheck_e2e','typecheck_test')}
assert expected <= new.keys(), f'missing targets: {expected-new.keys()}'
assert all(new[name]=='PASSED' for name in expected), new
PY
