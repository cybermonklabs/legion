#!/usr/bin/env bash
set -euo pipefail
[[ $(git rev-parse HEAD) == 57b9e59688aeda5206f123bb222e81766b4794d9 ]]
[[ ${RT_SECOND_ROOT:?} == /work/second && ${RT_INPUTS:?} == /work/in ]]
cd "$RT_SECOND_ROOT"
[[ $(git rev-parse HEAD) == aa62557f101de9f42246b66d96923bda4d843016 ]]
[[ -z ${PGSERVICE:-}${PGHOSTADDR:-}${PGSERVICEFILE:-} ]]
node -e 'const u = new URL(process.env.LEGION_TEST_PG_DSN); if (!["127.0.0.1", "localhost", "[::1]"].includes(u.hostname) || u.searchParams.has("host") || u.searchParams.has("hostaddr") || !["postgres:","postgresql:"].includes(u.protocol)) throw Error("Expected the runner’s loopback PostgreSQL");'
git bundle verify "$RT_INPUTS/candidate.bundle"
git fetch "$RT_INPUTS/candidate.bundle" refs/jj/keep/cd9d633342fdb6a3d8fac60d11a8e02f0c5f8649
git checkout --detach FETCH_HEAD
[[ $(git rev-parse HEAD) == cd9d633342fdb6a3d8fac60d11a8e02f0c5f8649 && $(git rev-parse HEAD^{tree}) == f99a9cdcb353a66ef53697cee0aa0e1dd3635d2a ]]
[[ $(git rev-parse HEAD^1) == 806d7d46032c7eaaf5e3f8586ded923c7217d26f && $(git rev-parse HEAD^2) == d9a8040c67e03d302c1708da78c58fb7deea8205 ]]
printf 'PRIVATE_SOURCE head=%s tree=%s published=%s main=%s\n' cd9d633342fdb6a3d8fac60d11a8e02f0c5f8649 f99a9cdcb353a66ef53697cee0aa0e1dd3635d2a 5405ab129600a57d181b817617f355d3ae094b3e d9a8040c67e03d302c1708da78c58fb7deea8205
[[ -z $(git status --porcelain) ]]
out=/work/marks-ended
mkdir -p "$out"
printf 'PROOF worker_job=%s worker_uid=%s pod=%s pod_uid=%s\n' "$PROOF_JOB_NAME" "$PROOF_JOB_UID" "$PROOF_POD_NAME" "$PROOF_POD_UID"
work=$(mktemp -d "$TMPDIR/compare.XXXXXXXX")
base=$(git rev-parse HEAD^2)
head=$(git rev-parse HEAD)
[[ $(git rev-parse "$base^{tree}") == 0c72c2881b1eea0ddd12b5600314d910613e459f ]]
[[ $(cat .bazelversion) == 8.9.0 ]]
bin="$work/bazel"
digest=bc4b5efbaf8b1d85913fb0e6873e40e4d9b33244d30cbbbbcd1b7835d940f8fa
grep -F "digest: $digest" .github/ci-tools.yaml
for url in https://github.com/bazelbuild/bazel/releases/download/8.9.0/bazel-8.9.0-linux-x86_64 https://releases.bazel.build/8.9.0/release/bazel-8.9.0-linux-x86_64; do
  if curl -q -fsSL --retry 2 --connect-timeout 10 --max-time 300 "$url" -o "$bin" && printf '%s  %s\n' "$digest" "$bin" | sha256sum -c -; then break; fi
done
printf '%s  %s\n' "$digest" "$bin" | sha256sum -c -
chmod u+x "$bin"
"$bin" --version
/work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts

pmdoc=packages/envoy/internal/dispatch/pmdoc
gen="$pmdoc/gen"
for ref in "$head" "$base" 806d7d46032c7eaaf5e3f8586ded923c7217d26f; do
  git diff --exit-code "$ref" "$head" -- "$pmdoc/testdata/corpus" "$pmdoc/testdata/corpus-display" "$pmdoc/schema/blocks.json" "$gen/engine.ts" "$gen/args.ts" "$gen/differential.ts" packages/proof-editor ':!packages/proof-editor/BUILD.bazel'
  echo "SAME_ENGINE_AND_CORPUS $ref"
done
python3 - "$pmdoc" "$work" <<'PY'
import pathlib,json,sys
p=pathlib.Path(sys.argv[1]);w=pathlib.Path(sys.argv[2]);rows=[]
for d in ['corpus','corpus-display']:
    for f in sorted((p/'testdata'/d).glob('*.md')):rows.append(dict(id=d+':'+f.stem,md=f.read_bytes().decode()))
assert len(rows)==len({v['id'] for v in rows})==440
(w/'all.jsonl').write_text(''.join(json.dumps(r)+'\n' for r in rows))
PY
bun "$gen/differential.ts" "$work/all.jsonl" "$work/editor.jsonl" md
bun "$gen/differential.ts" "$work/all.jsonl" "$work/display.jsonl" md --read-only
python3 - "$work" "$out" <<'PY'
import pathlib,json,sys,hashlib
w=pathlib.Path(sys.argv[1]); out=pathlib.Path(sys.argv[2]); load=lambda f:[json.loads(l) for l in (w/(f+'.jsonl')).read_text().splitlines()]
raw=load('all');editor=load('editor');display=load('display');assert len(raw)==len(editor)==len(display)==440
reports=[];fail=[];control=None
for r,e,d in zip(raw,editor,display):
    assert r['id']==d['id']==e['id']
    a=e['md'];b=d['md_readonly'];assert all(isinstance(v,dict) and bool(v.get('pm'))!=bool(v.get('err')) for v in [a,b])
    obj=dict(id=r['id'],bytes=len(r['md'].encode()),sha256=hashlib.sha256(r['md'].encode()).hexdigest(),edit_error=a.get('err'),display_error=b.get('err'))
    reports.append(obj)
    if a.get('err') or b.get('err'):fail.append(r); print('READER_ERROR',json.dumps(obj,ensure_ascii=True))
    elif control is None and len(r['md'])<1000:control=r
assert control and fail
(out/'readers.json').write_text(json.dumps(reports,indent=2)); (w/'selected.jsonl').write_text(''.join(json.dumps(r)+'\n' for r in [control]+fail));print('READERS',len(raw),'editing',sum(bool(r['edit_error']) for r in reports),'display',sum(bool(r['display_error']) for r in reports),'control',control['id'])
PY
bun "$gen/differential.ts" "$work/selected.jsonl" "$work/isolated.jsonl" md
bun "$gen/differential.ts" "$work/selected.jsonl" "$work/readback.jsonl" md --read-only
python3 - "$work" "$out" <<'PY'
import pathlib,json,sys
w=pathlib.Path(sys.argv[1]);out=pathlib.Path(sys.argv[2]);report=json.loads((out/'readers.json').read_text());data={r['id']:r for r in report};selected=[json.loads(l)['id'] for l in (w/'selected.jsonl').read_text().splitlines()]
for name,key,err in [('isolated','md','edit_error'),('readback','md_readonly','display_error')]:
    rows=[json.loads(l) for l in (w/(name+'.jsonl')).read_text().splitlines()];assert [r['id'] for r in rows]==selected and rows[0][key]['pm']
    assert all(data[r['id']][err]==r[key].get('err') for r in rows)
    print('ISOLATED_READER',name,'rows',len(rows),'errors',sum(bool(r[key].get('err')) for r in rows),'control=readable')
assert sum(bool(r['edit_error']) for r in report)==6
PY

python3 bazel/stage-change-base.py --fetch-missing-blobs "$base" "$work/snapshots"
python3 - "$work/snapshots" "$base" <<'PY'
import json,sys,tarfile,hashlib,subprocess,pathlib
p=pathlib.Path(sys.argv[1]);key='packages/envoy/internal/prtext/prtext.go'
for name in ['pmdoc_base','pmdoc_base_modules']:
    with tarfile.open(p/(name+'.tar')) as a:
        meta=json.load(a.extractfile('snapshot.json'));assert meta['commit']==sys.argv[2]
        print('DECLARED',name,meta['commit'],len(meta['paths']))
        if name=='pmdoc_base':
            with tarfile.open(fileobj=a.extractfile('files.tar')) as files:
                paths={m.name.removeprefix("./"):m for m in files if m.isfile()};assert len(paths)>0
                assert key in paths, (len(paths),list(paths)[:3]);raw=files.extractfile(paths[key]).read();assert raw and raw==subprocess.check_output(['git','show',sys.argv[2]+':'+key])
                print('BASE_PROOF files',len(paths),key,hashlib.sha256(raw).hexdigest())
PY
labels=(//packages/envoy/internal/dispatch/pmdoc/gen:differential)
set +e
env -u CI_COMPARISON_KIND LEGION_BASE_SHA="$base" LEGION_BASE_SNAPSHOTS="$work/snapshots" GITHUB_WORKSPACE="$PWD" PATH="$work:$PATH" "$bin" --batch --output_base="$work/bazel-root" test --config=ci --jobs=8 --local_resources=memory=11000 --nocache_test_results --build_metadata="COMMIT_SHA=$head" --build_event_json_file="$out/bep.json" --nobuild_event_json_file_path_conversion --test_output=all "${labels[@]}" 2>&1 | tee "$out/test.log"
rc=$?
set -e
printf 'PMDOC_BAZEL exit=%s\n' "$rc"
if ((rc!=0)); then exit "$rc"; fi
python3 - "$out" <<'PY'
import json,sys,pathlib,re
root=pathlib.Path(sys.argv[1]);rows=[json.loads(s) for s in (root/'bep.json').read_text().splitlines()]; seen={}
for r in rows:
    if 'testResult' in r:
        label=r['id']['testResult']['label'];s=r['testResult'];seen[label]=s['status'];assert not s.get('cachedLocally') and s['status']=='PASSED'
        for file in s.get('testActionOutput',[]):
            if file.get('name')=='test.log' and file.get('uri','').startswith('file://'):
                path=pathlib.Path(file['uri'].removeprefix('file://')); (root/(label.split(':')[-1]+'.log')).write_bytes(path.read_bytes())
print('TEST_RESULTS',seen);assert len(seen)==1 and {k.split(':')[-1] for k in seen}=={'differential'}
data=(root/'test.log').read_text();assert 'NO-BASE ' not in data and re.search(r'(?m)^documents: 440 ',data) and re.search(r'(?m)^corpus: 440 ',data)
gates=re.findall(r'(?m)^GATE (.+?) +(\d+)$',data);assert gates and all(int(v)==0 for k,v in gates) and any('base stores correctly' in k for k,v in gates)
print('PMDOC two-sided documents=440 gates=',len(gates))
PY
git diff --exit-code
